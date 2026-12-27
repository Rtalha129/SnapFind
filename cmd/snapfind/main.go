package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
	"github.com/Rtalha129/SnapFind/internal/crawler"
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

	dir := fs.String("dir", ".", "target directory to crawl and index")
	chunkSize := fs.Int("chunk-size", chunker.DefaultChunkSize, "target chunk window size in bytes")
	overlap := fs.Int("overlap", chunker.DefaultOverlap, "overlap between consecutive chunks in bytes")
	maxFileSize := fs.Int64("max-file-size", crawler.DefaultMaxFileSize, "maximum file size in bytes to read")
	dim := fs.Int("dim", embedder.DefaultHashDim, "embedding vector dimensionality")
	query := fs.String("query", "", "optional natural-language query to run against indexed chunks")
	topK := fs.Int("top-k", 5, "number of search results to display when -query is set")
	runBench := fs.Bool("bench", false, "run synthetic brute-force cosine similarity benchmark")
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
		_, err := search.RunBruteForceBenchmark(ctx, cfg, func(r search.BenchReport) {
			fmt.Fprintf(out, "Benchmark: %s\n", r.Name)
			fmt.Fprintf(out, "Dataset:   %d chunks x %d dims (%d queries, top-%d)\n", r.NumChunks, r.Dim, r.Queries, r.TopK)
			fmt.Fprintf(out, "Indexing:  %s (%.0f chunks/sec)\n", r.IndexDuration.Round(time.Millisecond), r.IndexChunksPerSec)
			fmt.Fprintf(out, "Latency:   p50=%s  p95=%s  p99=%s\n", r.P50Latency, r.P95Latency, r.P99Latency)
			fmt.Fprintf(out, "Memory:    heap_alloc=%.2f MiB  alloc_delta=%.2f MiB\n",
				float64(r.HeapAllocBytes)/(1024*1024),
				float64(r.AllocDeltaBytes)/(1024*1024),
			)
		})
		return err
	}

	chunkCfg := chunker.Config{
		ChunkSize: *chunkSize,
		Overlap:   *overlap,
	}
	if err := chunkCfg.Validate(); err != nil {
		return err
	}

	crawlOpts := crawler.DefaultOptions()
	crawlOpts.MaxFileSize = *maxFileSize

	needSearch := strings.TrimSpace(*query) != ""
	var (
		emb embedder.Embedder
		st  *store.MemoryStore
		err error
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
		if crawler.IsBinary(data) {
			binarySkipped++
			return nil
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
				if _, upErr := st.Upsert(c, vec, emb.Name()); upErr != nil {
					return upErr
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
		results, err := search.SearchText(ctx, emb, search.NewBruteForce(st), *query, *topK)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Query: %q (embedder=%s, %d hits, %s)\n", *query, emb.Name(), len(results), time.Since(searchStart))
		for i, r := range results {
			snippet := formatSnippet(r.Chunk.Text, 120)
			fmt.Fprintf(out, "%d. [%.4f] %s [%d:%d] %q\n", i+1, r.Score, r.Chunk.FilePath, r.Chunk.StartByte, r.Chunk.EndByte, snippet)
		}
	}

	return nil
}

func formatSnippet(text string, maxRunes int) string {
	collapsed := strings.Join(strings.Fields(text), " ")
	runes := []rune(collapsed)
	if len(runes) <= maxRunes {
		return collapsed
	}
	return string(runes[:maxRunes]) + "..."
}
