# DECISIONS.md — Architecture Decision Log

Short, 2–3 sentence trade-off summaries for major architectural decisions. Update this file whenever a decision is accepted, revised, or superseded.

---

### D-001: Go for the Daemon and Search Engine
**Status:** Accepted
We chose Go for the background indexer, search engine, and CLI because it compiles to a single static-ish macOS binary with low idle memory, straightforward concurrency primitives (`context`, worker pools), and strong built-in testing and benchmarking tools (`testing.B`, `-race`). The trade-off is fewer native ML/vector libraries than Python or Rust, which we mitigate by keeping interfaces pluggable and starting with a clean, dependency-light baseline.

### D-002: Strictly Local, Offline-First Execution
**Status:** Accepted
All crawling, chunking, embedding, storage, and search execute strictly on-device with zero external cloud API calls or telemetry. This ensures privacy for sensitive local files (notes, documents, shell history) and eliminates network latency/rate limits, at the cost of requiring compact on-device embedding models with lower raw capacity than large hosted models.

### D-003: Standard Library First with Minimal Dependencies
**Status:** Accepted
Each package defaults to the Go standard library and only introduces external dependencies when the benefit clearly outweighs supply-chain, binary-size, and CGO complexity (e.g., file watching, local embedding runtime, or SQLite). This keeps builds fast, audits simple, and portfolio code focused on systems fundamentals rather than framework glue.

### D-004: Overlapping Window Chunking with Byte Offsets and SHA-256 Hashing
**Status:** Accepted (Slice 1)
Slice 1 chunks `.md` and `.txt` files into overlapping UTF-8-safe character windows (default: 1000-byte target window, 200-byte overlap, snapped to rune and nearby ASCII whitespace boundaries) carrying exact `StartByte`/`EndByte` offsets, `ModTime`, and a per-chunk SHA-256 content hash. Exact byte offsets enable snippet highlighting and future jump-to-location features without storing redundant line maps, while per-chunk hashes allow future incremental re-embedding; the trade-off is slight storage overhead from overlap (~20%) and occasional mid-paragraph splits compared to AST/heading-aware markdown chunkers (which can be added later without changing the `Chunk` contract).

### D-005: Local Storage Format (Custom Atomic Binary Store)
**Status:** Accepted (Slice 4)
We chose a custom little-endian binary snapshot format (`SNAPINDX` magic, versioned header, sequential chunk metadata + raw `float32` vectors, trailing IEEE CRC-32 checksum) persisted atomically via temp-file + `fsync` + `os.Rename` with `0600` permissions. This keeps SnapFind zero-dependency, CGO-free, corruption-detecting, and directly aligned with `MemoryStore`'s contiguous vector slab, trading ad-hoc SQL querying for minimal binary size and fast snapshot hydration.

### D-006: Search Progression — Brute-Force Cosine Baseline → Hybrid BM25 + HNSW
**Status:** Accepted (Implementation in Slices 2–3)
We will implement an exact brute-force cosine similarity scan first, then add hybrid BM25 lexical scoring plus an HNSW approximate nearest neighbor index behind a shared `search` interface. Building the exact baseline first gives us a ground-truth recall reference and quantifies real latency/RAM gains on 50,000 synthetic chunks, at the cost of deferring peak query speed by one slice.

### D-007: Daemon IPC Transport (Unix Domain Socket `0600` HTTP/JSON)
**Status:** Accepted (Slice 4)
`internal/daemon` serves a minimal HTTP/JSON API (`/v1/health`, `/v1/search`, `/v1/reindex`) over a user-only Unix domain socket (`0600`), with an optional loopback-validated TCP fallback (`127.0.0.1` / `::1` enforced at startup via `net.IP.IsLoopback`). Using HTTP/JSON over a Unix socket eliminates open TCP ports and isolates access to the local user while remaining trivial for both SwiftUI and `curl --unix-socket` to consume.

### D-008: Baseline Feature-Hashing Embedder Behind `embedder.Embedder`
**Status:** Accepted (Slice 2 Baseline)
Slice 2 ships `HashEmbedder` — a strictly offline, zero-dependency signed feature-hashing embedder (unigrams, token bigrams, character trigrams, L2-normalized `float32` vectors) behind the `embedder.Embedder` interface. It preserves offline-first speed, determinism, and meaningful lexical/subword cosine ranking for tests and benchmarks without pulling in CGO or large model files, while trading off deep semantic synonym understanding until a local dense model runtime (e.g., ONNX Runtime or CoreML) is plugged in behind the same interface.

### D-009: Contiguous Flat Vector Slab and Reusable Benchmark Hook
**Status:** Accepted (Slice 2)
`store.MemoryStore` stores embeddings in a single row-major `[]float32` slab separate from `ChunkRecord` metadata and exposes zero-copy `SearchView`, paired with a `search.BenchmarkHook` and `testing.B` suite targeting 50,000 synthetic chunks. Separating vectors from pointer-bearing structs lowers GC scan overhead and improves sequential cache locality during brute-force cosine scans (and gives a clean apples-to-apples baseline for HNSW in Slice 3), at the cost of copying vectors on `O(1)` swap-remove deletes.

### D-010: Okapi BM25+ Lexical Index (Pure Go)
**Status:** Accepted (Slice 3)
We implemented a concurrency-safe inverted index using Okapi BM25+ (`k1=1.2`, `b=0.75`) with non-negative IDF `log(1 + (N - df + 0.5) / (df + 0.5))` and deduplicated query terms. Pure-Go maps keep the codebase dependency-free and support clean incremental upserts/deletes, trading slightly higher RAM than compressed posting lists (e.g., varint/roaring bitmaps) for clarity and fast exact keyword matching on local corpora.

### D-011: Pure-Go HNSW Index with Typed Heaps and Generation-Stamped Visited Sets
**Status:** Accepted (Slice 3)
We implemented Malkov & Yashunin's HNSW (`M=16`, `efConstruction=100`, `efSearch=64`, Algorithm 4 heuristic pruning, tombstone deletes) over a flat L2-normalized `[]float32` slab behind the shared `search.Searcher` interface, replacing `container/heap` boxing with typed binary heaps and using a pooled generation-stamped `visitedSet` to cut allocations and more than halve build time (`2m25s` → `1m3s`). On 50,000 clustered 384-D vectors (`Apple M5 Pro`, `top-10`, noise scaled by `1/√dim`), HNSW cuts query latency from `p50=14.29ms / p99=16.63ms` to `p50=230µs / p99=263µs` (**62.1× speedup**) at **`Recall@10 = 0.987`**, while trading build time (`798 chunks/sec` single-threaded) and RAM (`350 MiB` live heap with both stores resident vs. `86 MiB` brute-force only; unclustered uniform 384-D noise drops to `Recall@10 = 0.219` at `efSearch=64` due to distance concentration).

### D-012: Reciprocal Rank Fusion (RRF) for Hybrid Search
**Status:** Accepted (Slice 3)
`search.Hybrid` combines BM25 lexical hits and vector hits (HNSW or BruteForce) via Reciprocal Rank Fusion (`k=60`, default equal weights `1.0`), exposing per-signal ranks and raw scores in `HybridResult`. RRF avoids fragile score calibration between unbounded BM25 scores and bounded cosine similarities, at the cost of ignoring exact score margins when one retriever has a dominant match.

### D-013: GitHub Actions CI Matrix (`ubuntu-latest` & `macos-latest`)
**Status:** Accepted (Slice 3)
`.github/workflows/ci.yml` runs `go vet ./...`, `go test -race -count=1 ./...`, and `go build ./cmd/snapfind` on both `ubuntu-latest` and `macos-latest` pinned to `go-version-file: go.mod`. Testing both OSes catches macOS-specific filesystem/symlink assumptions early while keeping `go.mod` minimum version compatibility honest.

### D-014: Incremental Polling Watcher Behind `crawler.Watcher` Contract
**Status:** Accepted (Slice 4)
Slice 4 ships a pure-Go `PollWatcher` (`filepath.WalkDir` + size/`ModTime` fingerprint diffing) behind the `crawler.Watcher` event-channel interface (`OpCreate`, `OpModify`, `OpRemove`). It requires zero external dependencies, handles newly created nested directories and deleted directory subtrees accurately on both macOS and Linux, and keeps a clean swap-in seam for native `FSEvents` or `fsnotify` later when event-driven idle power savings justify adding a dependency.

### D-015: Pure-Go Bounded PDF and Shell History Extractors
**Status:** Accepted (Slice 4)
`internal/chunker` extracts zsh extended (including multiline backslash-continued) and bash shell history plus best-effort uncompressed/`FlateDecode` PDF text (`Tj`, `TJ`, `'`, `"`, literal escapes, hex strings) using only the standard library, capping zlib decompression at 16 MiB per stream to prevent zip bombs. This keeps the pipeline offline and dependency-free while safely skipping encrypted or image-only PDFs, trading full PDF layout/font-encoding fidelity for small footprint and zero CGO.

### D-016: SwiftPM Menu-Bar Client with Direct POSIX `AF_UNIX` HTTP IPC
**Status:** Accepted (Slice 5)
We packaged the macOS menu-bar search UI as a zero-dependency Swift Package (`macos/SnapFindUI`) split into `SnapFindCore` (DTOs + direct `Darwin` `AF_UNIX` HTTP/1.0 client) and `SnapFindUI` (`MenuBarExtra` `.window` popover), instead of a heavy `.xcodeproj` or `URLSession` `URLProtocol` workaround. This builds and tests directly with Command Line Tools (`swift build` / `swift test`), avoids external hosts and third-party packages, and keeps socket framing deterministic (with chunked-encoding fallback for safety).
