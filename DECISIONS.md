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

### D-005: Local Storage Format (SQLite vs. Custom Binary Store)
**Status:** Proposed / Deferred (Slice 2 uses in-memory slab)
Slice 2 uses a concurrency-safe `MemoryStore` backed by a contiguous flat `float32` vector slab behind `store.RecordStore` so search and benchmarks stay decoupled from disk format choices. For persistent storage, we will still evaluate SQLite (WAL mode) against a lightweight append-only/custom binary store based on pure-Go driver trade-offs, peak RAM, and write throughput.

### D-006: Search Progression — Brute-Force Cosine Baseline → Hybrid BM25 + HNSW
**Status:** Accepted (Implementation in Slices 2–3)
We will implement an exact brute-force cosine similarity scan first, then add hybrid BM25 lexical scoring plus an HNSW approximate nearest neighbor index behind a shared `search` interface. Building the exact baseline first gives us a ground-truth recall reference and quantifies real latency/RAM gains on 50,000 synthetic chunks, at the cost of deferring peak query speed by one slice.

### D-007: Daemon IPC Transport (Unix Domain Socket vs. Localhost HTTP)
**Status:** Proposed / Deferred to Slice 4
The SwiftUI menu-bar app will communicate with the Go daemon over either a Unix domain socket (file-permission gated, e.g. `0600`) or a `127.0.0.1`-only HTTP endpoint. A Unix socket gives stronger local multi-user isolation and slightly lower overhead with zero open TCP ports, while localhost HTTP is marginally easier to inspect with `curl` during debugging; we will finalize before building `internal/daemon`.

### D-008: Baseline Feature-Hashing Embedder Behind `embedder.Embedder`
**Status:** Accepted (Slice 2 Baseline)
Slice 2 ships `HashEmbedder` — a strictly offline, zero-dependency signed feature-hashing embedder (unigrams, token bigrams, character trigrams, L2-normalized `float32` vectors) behind the `embedder.Embedder` interface. It preserves offline-first speed, determinism, and meaningful lexical/subword cosine ranking for tests and benchmarks without pulling in CGO or large model files, while trading off deep semantic synonym understanding until a local dense model runtime (e.g., ONNX Runtime or CoreML) is plugged in behind the same interface.

### D-009: Contiguous Flat Vector Slab and Reusable Benchmark Hook
**Status:** Accepted (Slice 2)
`store.MemoryStore` stores embeddings in a single row-major `[]float32` slab separate from `ChunkRecord` metadata and exposes zero-copy `SearchView`, paired with a `search.BenchmarkHook` and `testing.B` suite targeting 50,000 synthetic chunks. Separating vectors from pointer-bearing structs lowers GC scan overhead and improves sequential cache locality during brute-force cosine scans (and gives a clean apples-to-apples baseline for HNSW in Slice 3), at the cost of copying vectors on `O(1)` swap-remove deletes.
