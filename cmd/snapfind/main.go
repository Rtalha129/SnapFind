package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
	"github.com/Rtalha129/SnapFind/internal/crawler"
	"github.com/Rtalha129/SnapFind/internal/daemon"
	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/search"
	"github.com/Rtalha129/SnapFind/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "snapfind: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("snapfind", flag.ContinueOnError)
	fs.SetOutput(out)

	dir := fs.String("dir", ".", "target directory (or comma-separated directories) to crawl and index")
	chunkSize := fs.Int("chunk-size", chunker.DefaultChunkSize, "target chunk window size in bytes")
	overlap := fs.Int("overlap", chunker.DefaultOverlap, "overlap between consecutive chunks in bytes")
	maxFileSize := fs.Int64("max-file-size", crawler.DefaultMaxFileSize, "maximum file size in bytes to read")
	dim := fs.Int("dim", embedder.DefaultHashDim, "embedding vector dimensionality")
	query := fs.String("query", "", "optional natural-language query to run against indexed chunks")
	mode := fs.String("mode", "hybrid", "search mode when -query is set: brute, hnsw, or hybrid")
	topK := fs.Int("top-k", 5, "number of search results to display when -query is set")
	allowPDF := fs.Bool("pdf", false, "include .pdf and .docx files using offline text extraction")
	historyCSV := fs.String("history", "", "optional comma-separated shell history files to index")
	serve := fs.Bool("serve", false, "run background indexing daemon with local IPC")
	socketPath := fs.String("socket", "", "Unix domain socket path for -serve (default ~/.snapfind/snapfind.sock)")
	httpAddr := fs.String("http", "", "optional loopback HTTP address (127.0.0.1:PORT) instead of Unix socket")
	indexPath := fs.String("index-path", "", "binary snapshot path for -serve (default ~/.snapfind/index.bin)")
	watchInterval := fs.Duration("watch-interval", daemon.DefaultWatchInterval, "incremental watcher poll interval for -serve")
	runBench := fs.Bool("bench", false, "run synthetic brute-force vs HNSW benchmark comparison")
	benchChunks := fs.Int("bench-chunks", search.DefaultBenchChunks, "number of synthetic chunks for -bench")
	benchQueries := fs.Int("bench-queries", search.DefaultBenchQueries, "number of synthetic queries for -bench")

	if err := fs.Parse(args); err != nil {
		return err
	}

	if *runBench {
		cfg := search.BenchConfig{
			NumChunks: *benchChunks,
			Dim:       *dim,
			Queries:   *benchQueries,
			TopK:      *topK,
			Seed:      42,
		}
		bfRep, hnswRep, err := search.RunComparisonBenchmark(ctx, cfg, search.DefaultHNSWConfig(*dim), func(r search.BenchReport) {
			fmt.Fprintf(out, "Benchmark: %s\n", r.Name)
			fmt.Fprintf(out, "Dataset:   %d chunks x %d dims (%d queries, top-%d, recall@%d=%.3f)\n",
				r.NumChunks, r.Dim, r.Queries, r.TopK, r.TopK, r.RecallAtK)
			if r.IndexDuration > 0 {
				fmt.Fprintf(out, "Indexing:  %s (%.0f chunks/sec)\n", r.IndexDuration.Round(time.Millisecond), r.IndexChunksPerSec)
			}
			fmt.Fprintf(out, "Latency:   p50=%s  p95=%s  p99=%s\n", r.P50Latency, r.P95Latency, r.P99Latency)
			fmt.Fprintf(out, "Memory:    heap_alloc=%.2f MiB\n", float64(r.HeapAllocBytes)/(1024*1024))
		})
		if err == nil && hnswRep.P50Latency > 0 {
			fmt.Fprintf(out, "Speedup:   %.1fx p50 latency (HNSW vs BruteForce)\n",
				float64(bfRep.P50Latency)/float64(hnswRep.P50Latency))
		}
		return err
	}

	chunkCfg := chunker.Config{
		ChunkSize: *chunkSize,
		Overlap:   *overlap,
	}
	if err := chunkCfg.Validate(); err != nil {
		return err
	}

	var historyFiles []string
	if strings.TrimSpace(*historyCSV) != "" {
		for _, part := range strings.Split(*historyCSV, ",") {
			if p := strings.TrimSpace(part); p != "" {
				historyFiles = append(historyFiles, p)
			}
		}
	}

	if *serve {
		roots := splitPaths(*dir)
		sock := strings.TrimSpace(*socketPath)
		idx := strings.TrimSpace(*indexPath)
		if sock == "" && strings.TrimSpace(*httpAddr) == "" {
			if home, err := os.UserHomeDir(); err == nil {
				sock = filepath.Join(home, ".snapfind", "snapfind.sock")
			}
		}
		if idx == "" {
			if home, err := os.UserHomeDir(); err == nil {
				idx = filepath.Join(home, ".snapfind", "index.bin")
			}
		}
		d, err := daemon.New(daemon.Config{
			RootDirs:      roots,
			IndexPath:     idx,
			SocketPath:    sock,
			HTTPAddr:      strings.TrimSpace(*httpAddr),
			AllowPDF:      *allowPDF,
			HistoryFiles:  historyFiles,
			WatchInterval: *watchInterval,
			ChunkConfig:   chunkCfg,
			EmbedDim:      *dim,
			MaxFileSize:   *maxFileSize,
		})
		if err != nil {
			return err
		}
		if sock != "" {
			fmt.Fprintf(out, "SnapFind daemon listening on unix:%s (roots=%s, index=%s)\n", sock, strings.Join(roots, ", "), idx)
		} else {
			fmt.Fprintf(out, "SnapFind daemon listening on http://%s (roots=%s, index=%s)\n", *httpAddr, strings.Join(roots, ", "), idx)
		}
		return d.Serve(ctx)
	}

	crawlOpts := crawler.DefaultOptions()
	if *allowPDF {
		crawlOpts = crawler.DefaultOptionsWithDocs()
	}
	crawlOpts.MaxFileSize = *maxFileSize

	searchMode := strings.ToLower(strings.TrimSpace(*mode))
	switch searchMode {
	case "brute", "hnsw", "hybrid":
	default:
		return fmt.Errorf("invalid -mode %q (want brute, hnsw, or hybrid)", *mode)
	}

	needSearch := strings.TrimSpace(*query) != ""
	var (
		emb  embedder.Embedder
		st   *store.MemoryStore
		hnsw *search.HNSW
		bm25 *search.BM25
		err  error
	)
	if needSearch {
		emb, err = embedder.NewHashEmbedder(*dim)
		if err != nil {
			return err
		}
		st, err = store.NewMemoryStore(emb.Dim())
		if err != nil {
			return err
		}
		if searchMode == "hnsw" || searchMode == "hybrid" {
			hnsw, err = search.NewHNSW(search.DefaultHNSWConfig(emb.Dim()))
			if err != nil {
				return err
			}
		}
		if searchMode == "hybrid" {
			bm25 = search.NewBM25(search.DefaultBM25Config())
		}
	}

	start := time.Now()
	var (
		filesIndexed  int
		chunksCreated int
		bytesRead     int64
		readErrors    int
		binarySkipped int
	)

	stats, err := crawler.Walk(ctx, *dir, crawlOpts, func(entry crawler.FileEntry) error {
		data, readErr := os.ReadFile(entry.Path)
		if readErr != nil {
			readErrors++
			return nil
		}
		switch strings.ToLower(filepath.Ext(entry.Path)) {
		case ".pdf":
			extracted, pdfErr := chunker.ExtractPDFText(data)
			if pdfErr != nil {
				readErrors++
				return nil
			}
			data = extracted
		case ".docx":
			extracted, docxErr := chunker.ExtractDOCXText(data)
			if docxErr != nil {
				readErrors++
				return nil
			}
			data = extracted
		default:
			if crawler.IsBinary(data) {
				binarySkipped++
				return nil
			}
		}

		chunks, chunkErr := chunker.ChunkBytes(entry.Path, entry.ModTime, data, chunkCfg)
		if chunkErr != nil {
			return chunkErr
		}
		if len(chunks) == 0 {
			return nil
		}

		if needSearch {
			for _, c := range chunks {
				vec, embErr := emb.Embed(ctx, c.Text)
				if embErr != nil {
					return embErr
				}
				id, upErr := st.Upsert(c, vec, emb.Name())
				if upErr != nil {
					return upErr
				}
				if hnsw != nil {
					if hErr := hnsw.Upsert(id, c, emb.Name(), vec); hErr != nil {
						return hErr
					}
				}
				if bm25 != nil {
					bm25.Upsert(id, c, emb.Name())
				}
			}
		}

		filesIndexed++
		chunksCreated += len(chunks)
		bytesRead += int64(len(data))
		return nil
	})
	if err != nil {
		return err
	}

	elapsed := time.Since(start)
	fmt.Fprintf(out, "Directory: %s\n", *dir)
	fmt.Fprintf(out, "Files scanned: %d | indexed: %d | skipped: ignored=%d binary=%d empty=%d oversized=%d dirs=%d | errors: %d\n",
		stats.FilesScanned,
		filesIndexed,
		stats.FilesSkippedIgnored,
		stats.FilesSkippedBinary+binarySkipped,
		stats.FilesSkippedEmpty,
		stats.FilesSkippedOversized,
		stats.DirsSkipped,
		stats.FilesErrored+readErrors,
	)
	fmt.Fprintf(out, "Chunks created: %d | bytes read: %d | elapsed: %s\n", chunksCreated, bytesRead, elapsed)

	if needSearch {
		searchStart := time.Now()
		switch searchMode {
		case "brute":
			results, err := search.SearchText(ctx, emb, search.NewBruteForce(st), *query, *topK)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Query: %q (mode=brute, embedder=%s, %d hits, %s)\n", *query, emb.Name(), len(results), time.Since(searchStart))
			for i, r := range results {
				fmt.Fprintf(out, "%d. [%.4f] %s [%d:%d] %q\n", i+1, r.Score, r.Chunk.FilePath, r.Chunk.StartByte, r.Chunk.EndByte, formatSnippet(r.Chunk.Text, 120))
			}
		case "hnsw":
			results, err := search.SearchText(ctx, emb, hnsw, *query, *topK)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Query: %q (mode=hnsw, embedder=%s, %d hits, %s)\n", *query, emb.Name(), len(results), time.Since(searchStart))
			for i, r := range results {
				fmt.Fprintf(out, "%d. [%.4f] %s [%d:%d] %q\n", i+1, r.Score, r.Chunk.FilePath, r.Chunk.StartByte, r.Chunk.EndByte, formatSnippet(r.Chunk.Text, 120))
			}
		case "hybrid":
			hyb := search.NewHybrid(emb, hnsw, bm25, search.DefaultHybridConfig())
			results, err := hyb.Search(ctx, *query, *topK)
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "Query: %q (mode=hybrid, embedder=%s, %d hits, %s)\n", *query, emb.Name(), len(results), time.Since(searchStart))
			for i, r := range results {
				fmt.Fprintf(out, "%d. [rrf=%.4f vec=#%d:%.3f bm25=#%d:%.2f] %s [%d:%d] %q\n",
					i+1, r.Score, r.VectorRank, r.VectorScore, r.LexicalRank, r.LexicalScore,
					r.Chunk.FilePath, r.Chunk.StartByte, r.Chunk.EndByte, formatSnippet(r.Chunk.Text, 120))
			}
		}
	}

	return nil
}

func splitPaths(csv string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, part := range strings.Split(csv, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if home != "" && strings.HasPrefix(p, "~/") {
			p = filepath.Join(home, p[2:])
		} else if home != "" && p == "~" {
			p = home
		}
		out = append(out, p)
	}
	return out
}

func formatSnippet(text string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(text), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return string(runes[:maxRunes]) + "..."
}
