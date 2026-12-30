import Darwin
import Foundation

public enum SnapFindClientError: LocalizedError, Equatable, Sendable {
    case invalidSocketPath(String)
    case socketUnavailable(String)
    case ioFailure(String)
    case invalidHTTPResponse
    case serverError(statusCode: Int, message: String)

    public var errorDescription: String? {
        switch self {
        case .invalidSocketPath(let msg):
            return "Invalid socket path: \(msg)"
        case .socketUnavailable(let path):
            return "SnapFind daemon is not running at \(path)"
        case .ioFailure(let msg):
            return "Local IPC error: \(msg)"
        case .invalidHTTPResponse:
            return "Received malformed HTTP response from daemon"
        case .serverError(let code, let message):
            return "Daemon error (\(code)): \(message)"
        }
    }
}

/// Strictly local POSIX AF_UNIX HTTP client speaking directly to the Go daemon socket.
/// Zero external network hosts or TCP ports are ever used.
public struct UnixSocketClient: Sendable {
    public let socketPath: String
    public let timeoutSeconds: Int

    public static var defaultSocketPath: String {
        FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent(".snapfind/snapfind.sock")
            .path
    }

    public init(socketPath: String = UnixSocketClient.defaultSocketPath, timeoutSeconds: Int = 5) {
        self.socketPath = socketPath
        self.timeoutSeconds = max(1, timeoutSeconds)
    }

    public func health() async throws -> HealthResponse {
        let data = try await send(method: "GET", path: "/v1/health")
        return try JSONDecoder().decode(HealthResponse.self, from: data)
    }

    public func search(query: String, mode: SearchMode = .hybrid, topK: Int = 8) async throws -> SearchResponse {
        let path = Self.buildSearchPath(query: query, mode: mode, topK: topK)
        let data = try await send(method: "GET", path: path)
        return try JSONDecoder().decode(SearchResponse.self, from: data)
    }

    public func reindex() async throws -> ReindexStats {
        let data = try await send(method: "POST", path: "/v1/reindex")
        return try JSONDecoder().decode(ReindexStats.self, from: data)
    }

    public static func buildSearchPath(query: String, mode: SearchMode, topK: Int) -> String {
        let allowed = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")
        let encoded = query.addingPercentEncoding(withAllowedCharacters: allowed) ?? ""
        let clampedK = max(1, min(topK, 100))
        return "/v1/search?q=\(encoded)&mode=\(mode.rawValue)&k=\(clampedK)"
    }

    public static func buildHTTPRequest(method: String, path: String) -> Data {
        // HTTP/1.0 with Connection: close avoids chunked framing overhead on local Unix sockets.
        let req = "\(method) \(path) HTTP/1.0\r\nHost: unix\r\nConnection: close\r\n\r\n"
        return Data(req.utf8)
    }

    public static func parseHTTPResponse(_ raw: Data) throws -> (statusCode: Int, body: Data) {
        let separatorCRLF = Data("\r\n\r\n".utf8)
        let separatorLF = Data("\n\n".utf8)

        let headerRange: Range<Data.Index>
        let lineSep: String
        if let r = raw.range(of: separatorCRLF) {
            headerRange = r
            lineSep = "\r\n"
        } else if let r = raw.range(of: separatorLF) {
            headerRange = r
            lineSep = "\n"
        } else {
            throw SnapFindClientError.invalidHTTPResponse
        }

        let headerData = raw[raw.startIndex..<headerRange.lowerBound]
        guard let headerString = String(data: headerData, encoding: .utf8) else {
            throw SnapFindClientError.invalidHTTPResponse
        }

        let lines = headerString.components(separatedBy: lineSep)
        guard let statusLine = lines.first else {
            throw SnapFindClientError.invalidHTTPResponse
        }
        let parts = statusLine.split(separator: " ")
        guard parts.count >= 2, let statusCode = Int(parts[1]) else {
            throw SnapFindClientError.invalidHTTPResponse
        }

        let isChunked = lines.dropFirst().contains { line in
            let lower = line.lowercased()
            return lower.hasPrefix("transfer-encoding:") && lower.contains("chunked")
        }

        let bodySlice = Data(raw[headerRange.upperBound..<raw.endIndex])
        let body = isChunked ? try decodeChunkedBody(bodySlice) : bodySlice
        return (statusCode, body)
    }

    private static func decodeChunkedBody(_ data: Data) throws -> Data {
        var result = Data()
        var idx = data.startIndex
        let crlf = Data("\r\n".utf8)

        while idx < data.endIndex {
            guard let lineEnd = data.range(of: crlf, in: idx..<data.endIndex) else {
                throw SnapFindClientError.invalidHTTPResponse
            }
            let sizeLineData = data[idx..<lineEnd.lowerBound]
            guard let sizeLine = String(data: sizeLineData, encoding: .ascii)?
                .trimmingCharacters(in: .whitespaces),
                  let chunkSize = Int(sizeLine.split(separator: ";").first.map(String.init) ?? "", radix: 16)
            else {
                throw SnapFindClientError.invalidHTTPResponse
            }
            idx = lineEnd.upperBound
            if chunkSize == 0 {
                break
            }
            guard idx + chunkSize <= data.endIndex else {
                throw SnapFindClientError.invalidHTTPResponse
            }
            result.append(data[idx..<(idx + chunkSize)])
            idx += chunkSize
            if idx + 2 <= data.endIndex, data[idx..<(idx + 2)] == crlf {
                idx += 2
            }
        }
        return result
    }

    private func send(method: String, path: String) async throws -> Data {
        let sockPath = socketPath
        let timeout = timeoutSeconds
        return try await withCheckedThrowingContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                do {
                    let body = try Self.sendSync(socketPath: sockPath, method: method, path: path, timeoutSeconds: timeout)
                    continuation.resume(returning: body)
                } catch {
                    continuation.resume(throwing: error)
                }
            }
        }
    }

    private static func sendSync(socketPath: String, method: String, path: String, timeoutSeconds: Int) throws -> Data {
        let pathBytes = Array(socketPath.utf8)
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)

        let maxPathLen = MemoryLayout.size(ofValue: addr.sun_path)
        guard !pathBytes.isEmpty, pathBytes.count < maxPathLen else {
            throw SnapFindClientError.invalidSocketPath("path length must be between 1 and \(maxPathLen - 1) bytes")
        }

        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else {
            throw SnapFindClientError.ioFailure("socket() failed: errno=\(errno)")
        }
        defer { close(fd) }

        var tv = timeval(tv_sec: timeoutSeconds, tv_usec: 0)
        setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))
        setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, socklen_t(MemoryLayout<timeval>.size))

        withUnsafeMutableBytes(of: &addr.sun_path) { buf in
            buf.initializeMemory(as: UInt8.self, repeating: 0)
            for (i, b) in pathBytes.enumerated() {
                buf[i] = b
            }
        }

        let connectResult = withUnsafePointer(to: &addr) { ptr in
            ptr.withMemoryRebound(to: sockaddr.self, capacity: 1) { sockPtr in
                connect(fd, sockPtr, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard connectResult == 0 else {
            if errno == ENOENT || errno == ECONNREFUSED {
                throw SnapFindClientError.socketUnavailable(socketPath)
            }
            throw SnapFindClientError.ioFailure("connect() failed: errno=\(errno)")
        }

        let request = buildHTTPRequest(method: method, path: path)
        try request.withUnsafeBytes { rawBuf in
            guard let base = rawBuf.baseAddress else { return }
            var totalSent = 0
            while totalSent < rawBuf.count {
                let sent = write(fd, base.advanced(by: totalSent), rawBuf.count - totalSent)
                if sent <= 0 {
                    throw SnapFindClientError.ioFailure("write() failed: errno=\(errno)")
                }
                totalSent += sent
            }
        }

        var response = Data()
        var buffer = [UInt8](repeating: 0, count: 16 * 1024)
        while true {
            let n = read(fd, &buffer, buffer.count)
            if n > 0 {
                response.append(buffer, count: n)
            } else if n == 0 {
                break
            } else {
                if errno == EINTR {
                    continue
                }
                throw SnapFindClientError.ioFailure("read() failed: errno=\(errno)")
            }
        }

        let (status, body) = try parseHTTPResponse(response)
        guard (200..<300).contains(status) else {
            let msg = String(data: body, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            throw SnapFindClientError.serverError(statusCode: status, message: msg)
        }
        return body
    }
}
