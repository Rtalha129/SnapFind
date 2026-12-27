# SPEC.md — SnapFind Technical Specification

## Overview

SnapFind is a local-first, privacy-preserving semantic OS indexer for macOS written in Go. It incrementally indexes local text files (`.md`, `.txt`, and later `.pdf` and shell history) into an on-device vector and keyword store so users can run fast, natural-language queries entirely offline. A minimal SwiftUI menu-bar app will later communicate with the Go daemon over local IPC.

### Goals
- **Offline & Private:** Zero cloud calls, zero telemetry, all processing on-device.
- **Lightweight:** Low idle RAM, clean Go concurrency, minimal dependencies.
- **Measurable Performance:** Establish a brute-force cosine similarity baseline before upgrading to hybrid BM25 + HNSW, benchmarked across 50,000 synthetic chunks (indexing throughput, p50/p95/p99 query latency, peak RAM).
- **Portfolio-Grade Engineering:** Clear package boundaries, deterministic unit tests, edge-case coverage, and GitHub Actions CI.

### Non-Goals
- Cloud sync, multi-device replication, or remote LLM/embedding APIs.
- Indexing arbitrary binary executables, media assets, or dependency caches.
- Building a heavy cross-platform GUI before the macOS daemon and search engine are solid.

## Data Flow

```mermaid
flowchart LR
    FS["Local Filesystem"] --> CW["Crawler / File Watcher\n(internal/crawler)"]
    CW --> CH["Chunker\n(internal/chunker)"]
    CH --> EM["Embedder (Offline)\n(internal/embedder)"]
    EM --> ST["Local Store\n(internal/store)"]
    CH -->|"Text & Metadata"| ST
    ST --> SR["Search Engine\nBrute-Force -> BM25 + HNSW\n(internal/search)"]
    SR --> DM["Daemon / Local IPC API\n(internal/daemon)"]
    DM --> CLI["CLI\n(cmd/snapfind)"]
    DM --> UI["SwiftUI Menu-Bar App\n(later slice)"]
```

In **Slice 1**, only the front of the pipeline runs directly through the CLI:
`Local Filesystem -> Crawler (internal/crawler) -> Chunker (internal/chunker) -> Stats Output (cmd/snapfind)`.

## Package Boundaries

| Package | Responsibility | Allowed Dependencies | Target Slice |
| :--- | :--- | :--- | :--- |
| `cmd/snapfind` | CLI flag parsing, dependency wiring, human-readable stats/query output. | stdlib, `internal/*` | Slice 1 |
| `internal/crawler` | Recursive directory traversal, ignore rules (`.git`, `node_modules`, hidden system files, binaries), size guards, file metadata collection, and later `fsnotify`/`FSEvents` watching. | stdlib (+ watcher dep in Slice 4) | Slice 1 |
| `internal/chunker` | Splitting text documents into overlapping windows with exact provenance metadata (`FilePath`, byte offsets, `ModTime`, SHA-256 content hash). Later extensible to `.pdf` and shell history extractors. | stdlib | Slice 1 |
| `internal/embedder` | Interface and offline local embedding backend (plus deterministic mock/synthetic embedder for unit tests and 50k-chunk benchmarks). | stdlib (+ chosen local model runtime in Slice 2) | Slice 2 |
| `internal/store` | On-device persistence for documents, chunks, content hashes, timestamps, and embedding vectors; supports incremental upserts and deletes. | stdlib (+ SQLite or binary store in Slice 2) | Slice 2 |
| `internal/search` | Query execution and scoring: brute-force cosine baseline first, then hybrid BM25 + HNSW with rank fusion. | stdlib, `internal/store` / interfaces | Slice 2–3 |
| `internal/daemon` | Background indexing loop, graceful shutdown, and local IPC server (Unix domain socket or `127.0.0.1` HTTP) serving search and status endpoints. | stdlib, `internal/*` | Slice 4 |
| `macos/SnapFindUI` | Minimal SwiftUI menu-bar app querying the local daemon IPC endpoint. | SwiftUI / Foundation | Slice 5 |

## Core Data Contracts

### Slice 1 Types (Logical)
- **`FileEntry`** (emitted by `internal/crawler`):
  - `Path` (`string`): path to the eligible file.
  - `Size` (`int64`): file size in bytes.
  - `ModTime` (`time.Time`): last modified timestamp (UTC).
- **`Chunk`** (emitted by `internal/chunker`):
  - `FilePath` (`string`): source file path.
  - `Index` (`int`): zero-based sequential chunk index within the file.
  - `StartByte` (`int`): inclusive byte offset into the source file content.
  - `EndByte` (`int`): exclusive byte offset into the source file content (`content[StartByte:EndByte] == Text`).
  - `ModTime` (`time.Time`): source file modified timestamp.
  - `ContentHash` (`string`): SHA-256 hex digest of chunk text bytes (enables deduplication and incremental re-embedding).
  - `Text` (`string`): UTF-8 chunk content.

### Future Slice Extensions
- **`DocumentRecord`** (`internal/store`): tracks file path, file-level hash, `ModTime`, chunk count, and deletion tombstones.
- **`Embedding`** (`internal/embedder`, `internal/store`): fixed-dimension `[]float32` vector tied to chunk ID and model identifier/version.
- **`SearchResult`** (`internal/search`, `internal/daemon`): chunk provenance, snippet, combined score, and per-signal breakdown (BM25 / cosine / HNSW distance).

## Edge Cases & Resilience

- **Empty & whitespace-only files:** Handled cleanly with zero chunks emitted and no errors.
- **Binary files:** Filtered by known extension *and* content inspection (e.g., null-byte check on leading bytes) so misnamed binaries are never indexed as text.
- **Hidden & generated directories:** Skip `.git`, `node_modules`, and hidden files/directories (e.g., `.DS_Store`) by default; future shell history ingestion uses an explicit source allowlist.
- **Huge files:** Enforced configurable maximum file size cap (default set conservatively in Slice 1) to protect peak RAM.
- **Symlinks & deleted directories:** Skip symlinks by default to prevent cycles and root escapes; treat transient missing/deleted files and permission errors gracefully without aborting the crawl.
- **Multi-byte UTF-8:** Chunk boundaries must never split a UTF-8 rune.

## Delivery Roadmap

1. **Slice 1 — CLI Crawl & Chunk:** `go.mod`, `internal/crawler`, `internal/chunker`, `cmd/snapfind` stats CLI, unit tests.
2. **Slice 2 — Store & Baseline Search:** Offline embedder interface, local persistence (`store`), brute-force cosine similarity search, incremental upsert/delete logic.
3. **Slice 3 — Hybrid Search & Benchmarks:** BM25 + HNSW implementation, rank fusion, 50k synthetic chunk benchmark suite (throughput, p50/p95/p99 latency, peak RAM), and GitHub Actions CI.
4. **Slice 4 — Incremental Daemon & IPC:** File watching (`fsnotify`/`FSEvents`), `.pdf` and shell history ingestion, `internal/daemon` local IPC server.
5. **Slice 5 — SwiftUI Menu-Bar App:** Minimal macOS menu-bar UI talking to the daemon over local IPC.
