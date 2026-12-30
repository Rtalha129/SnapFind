import Foundation
import Testing
@testable import SnapFindCore

@Test func buildSearchPathPercentEncodesSpecialCharacters() {
    let path = UnixSocketClient.buildSearchPath(query: "c++ memory & HNSW", mode: .hybrid, topK: 5)
    #expect(path == "/v1/search?q=c%2B%2B%20memory%20%26%20HNSW&mode=hybrid&k=5")

    let clamped = UnixSocketClient.buildSearchPath(query: "test", mode: .hnsw, topK: 500)
    #expect(clamped == "/v1/search?q=test&mode=hnsw&k=100")

    let minClamped = UnixSocketClient.buildSearchPath(query: "test", mode: .brute, topK: 0)
    #expect(minClamped == "/v1/search?q=test&mode=brute&k=1")
}

@Test func buildHTTPRequestUsesConnectionClose() {
    let reqData = UnixSocketClient.buildHTTPRequest(method: "GET", path: "/v1/health")
    let req = String(data: reqData, encoding: .utf8)
    #expect(req == "GET /v1/health HTTP/1.0\r\nHost: unix\r\nConnection: close\r\n\r\n")
}

@Test func parseHTTPResponsePlainAndChunked() throws {
    let plain = Data("HTTP/1.0 200 OK\r\nContent-Type: application/json\r\n\r\n{\"status\":\"ok\"}".utf8)
    let parsedPlain = try UnixSocketClient.parseHTTPResponse(plain)
    #expect(parsedPlain.statusCode == 200)
    #expect(String(data: parsedPlain.body, encoding: .utf8) == "{\"status\":\"ok\"}")

    let chunked = Data(
        "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n9\r\n{\"status\"\r\n6\r\n:\"ok\"}\r\n0\r\n\r\n".utf8
    )
    let parsedChunked = try UnixSocketClient.parseHTTPResponse(chunked)
    #expect(parsedChunked.statusCode == 200)
    #expect(String(data: parsedChunked.body, encoding: .utf8) == "{\"status\":\"ok\"}")

    #expect(throws: SnapFindClientError.invalidHTTPResponse) {
        _ = try UnixSocketClient.parseHTTPResponse(Data("garbage".utf8))
    }
}

@Test func decodeDaemonJSONPayloads() throws {
    let healthJSON = Data(#"{"status":"ok","documents":3,"chunks":42,"roots":["/Users/test/Downloads"],"embedder":"hash-bow-v1-384","uptime_ms":1250}"#.utf8)
    let health = try JSONDecoder().decode(HealthResponse.self, from: healthJSON)
    #expect(health.status == "ok")
    #expect(health.documents == 3)
    #expect(health.chunks == 42)
    #expect(health.roots == ["/Users/test/Downloads"])
    #expect(health.uptimeMS == 1250)

    let searchJSON = Data(
        #"{"query":"HNSW","mode":"hybrid","elapsed_ms":0.23,"hits":[{"file_path":"/Users/test/notes/arch.md","start_byte":10,"end_byte":120,"score":0.0327,"vector_rank":1,"lexical_rank":1,"vector_score":0.85,"lexical_score":4.2,"snippet":"HNSW cosine search"}]}"#.utf8
    )
    let response = try JSONDecoder().decode(SearchResponse.self, from: searchJSON)
    #expect(response.hits.count == 1)
    let hit = response.hits[0]
    #expect(hit.fileName == "arch.md")
    #expect(hit.vectorRank == 1)
    #expect(hit.lexicalRank == 1)
    #expect(hit.startByte == 10)
    #expect(hit.endByte == 120)
}

@Test func unavailableSocketReportsCleanError() async {
    let client = UnixSocketClient(socketPath: "/tmp/snapfind-nonexistent-\(UUID().uuidString).sock")
    await #expect(throws: SnapFindClientError.socketUnavailable(client.socketPath)) {
        _ = try await client.health()
    }
}
