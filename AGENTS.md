# AGENTS.md — SnapFind Architecture & Engineering Invariants

SnapFind is a local-first, privacy-preserving semantic OS indexer for macOS written in Go, designed to later pair with a minimal SwiftUI menu-bar search UI.

## Non-Negotiable Architecture Invariants

1. **Strictly Local / Offline**
   - Zero external network calls, cloud APIs, remote embedding services, or telemetry at index time or query time.
   - Any daemon HTTP endpoint (if used instead of a Unix domain socket) must bind exclusively to `127.0.0.1`.
   - All user data, indexes, and caches remain on the local device.

2. **Strict Package Boundaries**
   - Keep core logic inside dedicated packages under `internal/`:
     - `internal/crawler` — recursive directory traversal, ignore rules, file filtering, and (later) incremental watch events.
     - `internal/chunker` — format-aware extraction/windowing of documents into overlapping chunks with provenance metadata.
     - `internal/embedder` — local, offline vector embedding interface and implementation(s).
     - `internal/store` — local persistence for document/chunk metadata, hashes, and embeddings.
     - `internal/search` — ranking and retrieval (brute-force cosine baseline, then hybrid BM25 + HNSW).
     - `internal/daemon` — background lifecycle, indexing pipeline orchestration, and local IPC API.
   - `cmd/snapfind` stays a thin entrypoint that parses flags/config, wires packages together, and formats output.
   - Do not collapse unrelated responsibilities into a single package or introduce circular dependencies.

3. **Tests Required for Every Package**
   - Every new package/module must include unit tests runnable via `go test ./...`.
   - Cover meaningful edge cases alongside happy paths: empty files, whitespace-only files, binary files (including misnamed binary payloads), nested/deleted directories, oversized files, invalid inputs, and context cancellation.
   - Tests must be deterministic, self-contained (`t.TempDir()`), and free of host-specific paths or network access.

4. **Standard Library First & Minimal Dependencies**
   - Prefer the Go standard library before adding third-party packages.
   - Any new external dependency must be small, well-vetted, offline-safe, and justified in `DECISIONS.md` before being added to `go.mod`.

## Engineering Conventions

- **Concurrency & Resource Discipline:** Propagate `context.Context` across traversal, indexing, and daemon loops; bound worker pools and file reads to preserve low idle RAM and predictable peak memory.
- **Safety:** Do not follow symlinks outside the configured root directory by default (prevents cycles and unintended traversal). Enforce maximum file size limits before reading files into memory.
- **Offsets & Provenance:** Chunk byte offsets (`StartByte`, `EndByte`) must remain valid byte slices of the source file content and must not split multi-byte UTF-8 sequences.
- **Verification:** Before concluding any implementation slice, run:
  - `go vet ./...`
  - `go test -race ./...`
  - Benchmarks for search/indexing slices (once introduced).

## Workflow Discipline

- Log every major architectural decision (storage format, chunking strategy, embedding runtime, HNSW vs. brute force, IPC transport) as a concise 2–3 sentence trade-off entry in `DECISIONS.md`.
- Keep work scoped to the approved slice; do not speculatively scaffold future slices (e.g., daemon, SwiftUI, embeddings) before they are requested.
