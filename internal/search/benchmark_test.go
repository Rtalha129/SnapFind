package search

import (
	"context"
	"fmt"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/Rtalha129/SnapFind/internal/embedder"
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
