# SnapFind

**A private search bar for your Mac's menu bar that finds what you wrote — even when you don't remember the exact filename or wording.**

Everything runs **100% on your Mac**. Your files, notes, PDFs, and search history never leave your computer, never touch the internet, and don't require an account or subscription.

---

## What Does SnapFind Do?

Think of it like a smarter, private Spotlight focused on the *words inside* your documents:

- **Search by meaning, not just exact filenames.** Remember writing something about "budget numbers" or "apartment lease" but forgot which file it's in? Just type what you remember, and SnapFind finds the closest matching passages across your `.md`, `.txt`, and `.pdf` files (and optionally your terminal command history).
- **See the exact spot before opening.** Results show a short snippet and the matching filename right in the menu bar — click once to open the file, or click the folder icon to jump straight to it in Finder.
- **Stay completely private.** Most AI search tools upload your documents to a cloud server. SnapFind does all its reading and searching directly on your laptop, so it works on airplanes, offline, and with sensitive files.
- **Keep up automatically.** When you save, edit, or delete a file in a watched folder, SnapFind updates itself quietly in the background without making you rebuild anything.

### Quick Example
1. You save notes and PDFs in `~/Documents`.
2. You click the magnifying glass icon in your Mac's top menu bar.
3. You type `"grocery list sourdough"` or `"wifi password"` and get instant matching snippets in less than a millisecond — completely offline.

---

## Speed at a Glance

Even with **50,000 indexed passages**, searching takes about **0.23 milliseconds** on an Apple M5 Pro (`62×` faster than scanning every passage one by one) while finding **98.7%** of the exact top-10 matches.

*(Full benchmark methodology and trade-offs live in [DECISIONS.md](DECISIONS.md) and [SPEC.md](SPEC.md).)*

---

## Add SnapFind to Your Mac

### Prerequisites
- **macOS 14+** (Sonoma or newer; Apple Silicon or Intel)
- **Go 1.22+** — `brew install go`
- **Xcode Command Line Tools** (for the SwiftUI menu-bar app) — `xcode-select --install`

### 1. Clone the Repository
```bash
git clone https://github.com/Rtalha129/SnapFind.git
cd SnapFind
```

### 2. Build & Install the Go CLI / Daemon
```bash
go build -o snapfind ./cmd/snapfind
```
Optional — install globally so you can run `snapfind` from any directory:
```bash
mkdir -p ~/.local/bin
mv snapfind ~/.local/bin/snapfind
# Ensure ~/.local/bin is on your PATH (add to ~/.zshrc if needed)
```

### 3. Build the SwiftUI Menu-Bar App
```bash
swift build -c release --package-path macos/SnapFindUI
```
You can also run it directly in debug mode with `swift run --package-path macos/SnapFindUI SnapFindUI`, or open `macos/SnapFindUI/Package.swift` in Xcode if you want to package/sign a `.app` bundle.

> **macOS Privacy Permission Note:** If you index `~/Documents` or `~/Desktop`, macOS may prompt you to allow your Terminal app access to those folders under **System Settings → Privacy & Security → Files and Folders**.

---

## How to Use SnapFind

### Option A: Background Daemon + Menu-Bar UI (Recommended)

**Terminal 1 — Start the local daemon** (runs in the foreground; press `Ctrl+C` to shut down cleanly and save `~/.snapfind/index.bin`):
```bash
# Index ~/Documents (including PDFs) plus your zsh history:
snapfind -serve -dir ~/Documents -pdf -history ~/.zsh_history
```
*(Quick demo without touching personal files: run `snapfind -serve -dir .` inside the `SnapFind` repo.)*

**Terminal 2 — Launch the menu-bar app:**
```bash
macos/SnapFindUI/.build/release/SnapFindUI
```
*(Or: `swift run --package-path macos/SnapFindUI SnapFindUI`)*

Click the **magnifying glass icon** in your macOS menu bar to:
- Search live with debounced queries (no Dock icon, stays out of your way).
- Switch between **Hybrid** (`HNSW + BM25+`), **HNSW**, and **Exact** (brute-force cosine).
- Inspect `vec #R` / `bm25 #R` rank badges, byte offsets (`[start:end]`), and query latency in milliseconds.
- Click a result to open the file, or click the folder icon to **Reveal in Finder**.
- Click the refresh icon to trigger an immediate incremental reindex.

*(Override the default socket path with `SNAPFIND_SOCKET=/path/to/snapfind.sock`.)*

### Option B: Query the Daemon via `curl`
```bash
# Daemon status & indexed counts
curl --unix-socket ~/.snapfind/snapfind.sock "http://unix/v1/health"

# Hybrid search (returns JSON hits, rank breakdown, and elapsed_ms)
curl --unix-socket ~/.snapfind/snapfind.sock "http://unix/v1/search?q=HNSW+cosine+latency&mode=hybrid&k=5"

# Trigger an immediate incremental reindex
curl -X POST --unix-socket ~/.snapfind/snapfind.sock "http://unix/v1/reindex"
```

### Option C: One-Shot CLI (No Daemon)
```bash
# Crawl and chunk stats only
go run ./cmd/snapfind -dir ~/Documents -pdf

# Crawl + embed + query in one command
go run ./cmd/snapfind -dir . -query "offline semantic search" -mode hybrid -top-k 5

# Run the 50,000-chunk brute-force vs. HNSW benchmark
go run ./cmd/snapfind -bench -bench-chunks 50000 -bench-queries 100 -top-k 10
```

### Key CLI Flags
| Flag | Default | Description |
| :--- | :--- | :--- |
| `-dir` | `.` | Root directory to crawl and index |
| `-pdf` | `false` | Include `.pdf` files via offline text extraction |
| `-history` | `""` | Comma-separated shell history files to opt in (e.g. `~/.zsh_history`) |
| `-serve` | `false` | Run background daemon with incremental watcher and local IPC |
| `-socket` | `~/.snapfind/snapfind.sock` | Unix domain socket path for `-serve` (`0600`) |
| `-http` | `""` | Optional loopback-only TCP fallback (`127.0.0.1:PORT`) |
| `-index-path` | `~/.snapfind/index.bin` | Atomic binary snapshot path for `-serve` |
| `-watch-interval` | `5s` | Incremental watcher poll interval |
| `-query` / `-mode` / `-top-k` | `""` / `hybrid` / `5` | One-shot query, retriever (`brute`, `hnsw`, `hybrid`), and result limit |
| `-bench` | `false` | Run synthetic brute-force vs. HNSW comparison benchmark |

---

## Development & Verification

```bash
# Go static checks, race-enabled tests, and microbenchmarks
go vet ./...
go test -race -count=1 ./...
go test -bench=. -benchmem ./internal/search

# Swift package build & unit tests
swift build --package-path macos/SnapFindUI
swift test --package-path macos/SnapFindUI
```

> **Note for macOS Command Line Tools (without full Xcode):** If `swift test` reports `plugin for module 'TestingMacros' not found`, pass `-Xswiftc -plugin-path -Xswiftc /Library/Developer/CommandLineTools/usr/lib/swift/host/plugins/testing`.

### Repository Layout
```text
SnapFind/
├── cmd/snapfind/          # Thin CLI & daemon entrypoint
├── internal/
│   ├── crawler/           # WalkDir traversal, ignore rules, binary sniffing, PollWatcher
│   ├── chunker/           # UTF-8-safe overlapping chunker, PDF & shell-history extractors
│   ├── embedder/          # Offline Embedder interface & HashEmbedder baseline
│   ├── store/             # Contiguous float32 MemoryStore & atomic CRC-32 binary snapshot
│   ├── search/            # BruteForce cosine, BM25+, HNSW, Hybrid RRF, 50k benchmark hook
│   └── daemon/            # Incremental indexing loop & Unix socket HTTP/JSON IPC
├── macos/SnapFindUI/      # Zero-dependency SwiftPM menu-bar app & AF_UNIX client
├── .github/workflows/     # CI matrix (ubuntu-latest & macos-latest)
├── AGENTS.md              # Architecture invariants & engineering rules
├── SPEC.md                # Data flow, package boundaries, and data contracts
└── DECISIONS.md           # Trade-off log (D-001 through D-016)
```

---

## Current Limitations & Future Work
- **Baseline Embedder:** Ships with `HashEmbedder` (signed feature hashing over unigrams, bigrams, and character trigrams) for instant, zero-dependency offline indexing. The `embedder.Embedder` interface is ready for a local dense neural model (e.g., CoreML or ONNX Runtime).
- **File Watching:** Uses a pure-Go `PollWatcher` behind `crawler.Watcher` for zero deps and reliable nested/deleted directory tracking; can be swapped for native macOS `FSEvents` for event-driven idle power savings.
- **PDF Extraction:** Best-effort stdlib extractor for uncompressed and `FlateDecode` streams; encrypted or scanned/image-only PDFs are safely skipped.
- **Packaging:** Running `SnapFindUI` via a signed `.app` bundle or `launchd` `LaunchAgent` plist for login auto-start is left as a future packaging step.
