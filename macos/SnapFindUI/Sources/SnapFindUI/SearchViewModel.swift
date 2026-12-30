import AppKit
import Foundation
import SnapFindCore

@MainActor
final class SearchViewModel: ObservableObject {
    @Published var query: String = "" {
        didSet { scheduleSearch() }
    }
    @Published var mode: SearchMode = .hybrid {
        didSet { scheduleSearch(immediate: true) }
    }
    @Published private(set) var hits: [SearchHit] = []
    @Published var selectedIndex: Int?
    @Published var hoveredHitID: String?
    @Published private(set) var health: HealthResponse?
    @Published private(set) var lastElapsedMS: Double?
    @Published private(set) var isSearching: Bool = false
    @Published private(set) var isReindexing: Bool = false
    @Published private(set) var errorMessage: String?
    @Published private(set) var statusMessage: String?

    let client: UnixSocketClient
    private var searchTask: Task<Void, Never>?

    init(socketPath: String? = nil) {
        let envPath = ProcessInfo.processInfo.environment["SNAPFIND_SOCKET"]
        let resolved = socketPath ?? envPath ?? UnixSocketClient.defaultSocketPath
        self.client = UnixSocketClient(socketPath: resolved)
    }

    func refreshHealth() async {
        do {
            let h = try await client.health()
            health = h
            if case .some = errorMessage, h.status == "ok" {
                errorMessage = nil
            }
        } catch {
            health = nil
            errorMessage = error.localizedDescription
        }
    }

    func triggerReindex() async {
        guard !isReindexing else { return }
        isReindexing = true
        statusMessage = nil
        defer { isReindexing = false }

        do {
            let stats = try await client.reindex()
            statusMessage = "+\(stats.added) ~\(stats.updated) -\(stats.removed)"
            await refreshHealth()
            if !query.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                await executeSearch(for: query)
            }
        } catch {
            errorMessage = error.localizedDescription
        }
    }

    func openFile(_ hit: SearchHit) {
        NSWorkspace.shared.open(URL(fileURLWithPath: hit.filePath))
    }

    func revealInFinder(_ hit: SearchHit) {
        let url = URL(fileURLWithPath: hit.filePath)
        NSWorkspace.shared.activateFileViewerSelecting([url])
    }

    func copyDaemonCommand() {
        let cmd = "go run ./cmd/snapfind -serve -dir ~/Documents,~/Downloads -pdf"
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(cmd, forType: .string)
        statusMessage = "Copied start command"
    }

    func moveSelection(by delta: Int) {
        guard !hits.isEmpty else {
            selectedIndex = nil
            return
        }
        let current = selectedIndex ?? (delta > 0 ? -1 : 0)
        let next = max(0, min(hits.count - 1, current + delta))
        selectedIndex = next
    }

    func openSelectedHit() {
        guard !hits.isEmpty else { return }
        let idx = min(max(selectedIndex ?? 0, 0), hits.count - 1)
        openFile(hits[idx])
    }

    func clearQuery() {
        query = ""
        hits = []
        selectedIndex = nil
        lastElapsedMS = nil
        errorMessage = nil
    }

    private func scheduleSearch(immediate: Bool = false) {
        searchTask?.cancel()
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            hits = []
            selectedIndex = nil
            lastElapsedMS = nil
            isSearching = false
            return
        }

        searchTask = Task { [weak self] in
            if !immediate {
                try? await Task.sleep(nanoseconds: 160_000_000)
            }
            guard !Task.isCancelled, let self else { return }
            await self.executeSearch(for: trimmed)
        }
    }

    private func executeSearch(for text: String) async {
        isSearching = true
        defer { isSearching = false }

        do {
            let response = try await client.search(query: text, mode: mode, topK: 8)
            guard !Task.isCancelled else { return }
            hits = response.hits
            selectedIndex = response.hits.isEmpty ? nil : 0
            lastElapsedMS = response.elapsedMS
            errorMessage = nil
            if health == nil {
                await refreshHealth()
            }
        } catch is CancellationError {
            return
        } catch {
            hits = []
            lastElapsedMS = nil
            health = nil
            errorMessage = error.localizedDescription
        }
    }
}
