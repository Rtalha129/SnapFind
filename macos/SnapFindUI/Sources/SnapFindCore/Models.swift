import Foundation

public enum SearchMode: String, CaseIterable, Identifiable, Sendable, Codable {
    case hybrid
    case hnsw
    case brute

    public var id: String { rawValue }

    public var label: String {
        switch self {
        case .hybrid: return "Hybrid"
        case .hnsw: return "HNSW"
        case .brute: return "Exact"
        }
    }
}

public struct HealthResponse: Codable, Equatable, Sendable {
    public let status: String
    public let documents: Int
    public let chunks: Int
    public let roots: [String]?
    public let embedder: String
    public let uptimeMS: Int64

    public var displayRoots: String {
        guard let roots, !roots.isEmpty else { return "" }
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        return roots.map { path in
            if path.hasPrefix(home) {
                return "~" + path.dropFirst(home.count)
            }
            return path
        }.joined(separator: ", ")
    }

    enum CodingKeys: String, CodingKey {
        case status
        case documents
        case chunks
        case roots
        case embedder
        case uptimeMS = "uptime_ms"
    }

    public init(status: String, documents: Int, chunks: Int, roots: [String]? = nil, embedder: String, uptimeMS: Int64) {
        self.status = status
        self.documents = documents
        self.chunks = chunks
        self.roots = roots
        self.embedder = embedder
        self.uptimeMS = uptimeMS
    }
}

public struct SearchHit: Codable, Equatable, Identifiable, Sendable {
    public let filePath: String
    public let startByte: Int
    public let endByte: Int
    public let score: Float
    public let vectorRank: Int?
    public let lexicalRank: Int?
    public let vectorScore: Float?
    public let lexicalScore: Float?
    public let snippet: String

    public var id: String { "\(filePath):\(startByte)-\(endByte)" }

    public var fileName: String {
        URL(fileURLWithPath: filePath).lastPathComponent
    }

    public var fileExtension: String {
        URL(fileURLWithPath: filePath).pathExtension.lowercased()
    }

    public var iconName: String {
        if fileName.contains("history") {
            return "terminal"
        }
        switch fileExtension {
        case "pdf": return "doc.richtext"
        case "docx": return "doc.text.fill"
        case "md": return "doc.plaintext"
        case "txt": return "doc.text"
        default: return "doc"
        }
    }

    public var parentDirectory: String {
        let parent = URL(fileURLWithPath: filePath).deletingLastPathComponent().path
        let home = FileManager.default.homeDirectoryForCurrentUser.path
        if parent.hasPrefix(home) {
            return "~" + parent.dropFirst(home.count)
        }
        return parent
    }

    enum CodingKeys: String, CodingKey {
        case filePath = "file_path"
        case startByte = "start_byte"
        case endByte = "end_byte"
        case score
        case vectorRank = "vector_rank"
        case lexicalRank = "lexical_rank"
        case vectorScore = "vector_score"
        case lexicalScore = "lexical_score"
        case snippet
    }

    public init(
        filePath: String,
        startByte: Int,
        endByte: Int,
        score: Float,
        vectorRank: Int? = nil,
        lexicalRank: Int? = nil,
        vectorScore: Float? = nil,
        lexicalScore: Float? = nil,
        snippet: String
    ) {
        self.filePath = filePath
        self.startByte = startByte
        self.endByte = endByte
        self.score = score
        self.vectorRank = vectorRank
        self.lexicalRank = lexicalRank
        self.vectorScore = vectorScore
        self.lexicalScore = lexicalScore
        self.snippet = snippet
    }
}

public struct SearchResponse: Codable, Equatable, Sendable {
    public let query: String
    public let mode: String
    public let elapsedMS: Double
    public let hits: [SearchHit]

    enum CodingKeys: String, CodingKey {
        case query
        case mode
        case elapsedMS = "elapsed_ms"
        case hits
    }

    public init(query: String, mode: String, elapsedMS: Double, hits: [SearchHit]) {
        self.query = query
        self.mode = mode
        self.elapsedMS = elapsedMS
        self.hits = hits
    }
}

public struct ReindexStats: Codable, Equatable, Sendable {
    public let added: Int
    public let updated: Int
    public let removed: Int
    public let skipped: Int
    public let errors: Int

    public init(added: Int, updated: Int, removed: Int, skipped: Int, errors: Int) {
        self.added = added
        self.updated = updated
        self.removed = removed
        self.skipped = skipped
        self.errors = errors
    }
}
