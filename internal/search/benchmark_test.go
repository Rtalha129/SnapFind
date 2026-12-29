package search

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/store"
)

func BenchmarkBruteForceCosine50k(b *testing.B) {
	cfg := DefaultBenchConfig()
	cfg.NumChunks = DefaultBenchChunks
	cfg.Dim = embedder.DefaultHashDim
	cfg.Queries = 64
	cfg.TopK = DefaultBenchTopK

	s, queries, err := GenerateSyntheticStore(cfg)
	if err != nil {
		b.Fatalf("GenerateSyntheticStore: %v", err)
	}

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	heapMB := float64(mem.HeapAlloc) / (1024 * 1024)

	searcher := NewBruteForce(s)
	ctx := context.Background()
	latencies := make([]time.Duration, 0, b.N)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q := queries[i%len(queries)]
		start := time.Now()
		res, err := searcher.Search(ctx, q, cfg.TopK)
		if err != nil {
			b.Fatalf("Search: %v", err)
		}
		if len(res) != cfg.TopK {
			b.Fatalf("expected %d results, got %d", cfg.TopK, len(res))
		}
		latencies = append(latencies, time.Since(start))
	}
	b.StopTimer()

	sort.Slice(latencies, func(i, j int) bool {
		return latencies[i] < latencies[j]
	})

	b.ReportMetric(float64(Percentile(latencies, 50).Microseconds())/1000.0, "p50_ms")
	b.ReportMetric(float64(Percentile(latencies, 95).Microseconds())/1000.0, "p95_ms")
	b.ReportMetric(float64(Percentile(latencies, 99).Microseconds())/1000.0, "p99_ms")
	b.ReportMetric(heapMB, "heap_mb")
}

func BenchmarkHNSW50kClustered(b *testing.B) {
	cfg := DefaultBenchConfig()
	cfg.NumChunks = DefaultBenchChunks
	cfg.Dim = embedder.DefaultHashDim
	cfg.Queries = 64
	cfg.TopK = DefaultBenchTopK

	s, queries, err := GenerateClusteredStore(cfg, 64, 0.25)
	if err != nil {
		b.Fatalf("GenerateClusteredStore: %v", err)
	}

	hnswCfg := DefaultHNSWConfig(cfg.Dim)
	hnsw, err := NewHNSW(hnswCfg)
	if err != nil {
		b.Fatalf("NewHNSW: %v", err)
	}

	if err := s.SearchView(func(records []store.ChunkRecord, vectors []float32, dim int) error {
		for i, rec := range records {
			if err := hnsw.Upsert(rec.ID, rec.Chunk, rec.Model, vectors[i*dim:(i+1)*dim]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		b.Fatalf("HNSW build: %v", err)
	}

	ctx := context.Background()
	bf := NewBruteForce(s)
	var recallSum float64
	for _, q := range queries {
		exact, err := bf.Search(ctx, q, cfg.TopK)
		if err != nil {
			b.Fatalf("exact Search: %v", err)
		}
		approx, err := hnsw.Search(ctx, q, cfg.TopK)
		if err != nil {
			b.Fatalf("hnsw Search: %v", err)
		}
		recallSum += ComputeRecallAtK(approx, exact, cfg.TopK)
	}
	avgRecall := recallSum / float64(len(queries))

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	heapMB := float64(mem.HeapAlloc) / (1024 * 1024)

	latencies := make([]time.Duration, 0, b.N)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		q := queries[i%len(queries)]
		start := time.Now()
		res, err := hnsw.Search(ctx, q, cfg.TopK)
		if err != nil {
			b.Fatalf("Search: %v", err)
		}
		if len(res) != cfg.TopK {
			b.Fatalf("expected %d results, got %d", cfg.TopK, len(res))
		}
		latencies = append(latencies, time.Since(start))
	}
	b.StopTimer()

	sort.Slice(latencies, func(i, j int) bool {
		return latencies[i] < latencies[j]
	})

	b.ReportMetric(avgRecall, "recall@10")
	b.ReportMetric(float64(Percentile(latencies, 50).Microseconds())/1000.0, "p50_ms")
	b.ReportMetric(float64(Percentile(latencies, 95).Microseconds())/1000.0, "p95_ms")
	b.ReportMetric(float64(Percentile(latencies, 99).Microseconds())/1000.0, "p99_ms")
	b.ReportMetric(heapMB, "heap_mb")
}

func BenchmarkBM25Search(b *testing.B) {
	bm := NewBM25(DefaultBM25Config())
	corpus := []string{
		"macOS local-first semantic search engine written in Go with HNSW vectors",
		"hybrid BM25 lexical scoring combined using reciprocal rank fusion",
		"incremental file watching with fsnotify and FSEvents on Apple Silicon",
		"sourdough hydration ratios and fermentation schedules for artisan bread",
	}
	for i := 0; i < 10000; i++ {
		bm.Upsert(uint64(i+1), testChunk(fmt.Sprintf("doc_%d.md", i), 0, corpus[i%len(corpus)]), "bm25")
	}

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := bm.Search(ctx, "hybrid HNSW search macOS", DefaultBenchTopK)
		if err != nil {
			b.Fatalf("BM25 Search: %v", err)
		}
		if len(res) == 0 {
			b.Fatalf("expected non-empty results")
		}
	}
}

func BenchmarkHashEmbedder(b *testing.B) {
	emb, err := embedder.NewHashEmbedder(embedder.DefaultHashDim)
	if err != nil {
		b.Fatalf("NewHashEmbedder: %v", err)
	}
	ctx := context.Background()
	sample := "SnapFind indexes local markdown notes and plain text files offline for fast hybrid BM25 and HNSW semantic search on macOS."

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := emb.Embed(ctx, sample); err != nil {
			b.Fatalf("Embed: %v", err)
		}
	}
}

func BenchmarkGenerateSyntheticStore(b *testing.B) {
	for _, n := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("%d_chunks", n), func(b *testing.B) {
			cfg := BenchConfig{
				NumChunks: n,
				Dim:       embedder.DefaultHashDim,
				Queries:   0,
				TopK:      DefaultBenchTopK,
				Seed:      42,
			}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, _, err := GenerateSyntheticStore(cfg); err != nil {
					b.Fatalf("GenerateSyntheticStore: %v", err)
				}
			}
		})
	}
}
