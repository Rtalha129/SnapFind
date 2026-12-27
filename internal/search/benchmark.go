package search

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"runtime"
	"sort"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/store"
)

const (
	// DefaultBenchChunks matches the portfolio benchmark target (50,000 synthetic chunks).
	DefaultBenchChunks = 50000
	// DefaultBenchQueries is the default query count for percentile latency estimation.
	DefaultBenchQueries = 100
	// DefaultBenchTopK is the default result limit used during benchmarks.
	DefaultBenchTopK = 10
)

// BenchConfig configures a synthetic indexing and query latency benchmark run.
type BenchConfig struct {
	NumChunks int
	Dim       int
	Queries   int
	TopK      int
	Seed      int64
}

// DefaultBenchConfig returns the 50,000-chunk baseline benchmark configuration.
func DefaultBenchConfig() BenchConfig {
	return BenchConfig{
		NumChunks: DefaultBenchChunks,
		Dim:       embedder.DefaultHashDim,
		Queries:   DefaultBenchQueries,
		TopK:      DefaultBenchTopK,
		Seed:      42,
	}
}

// BenchReport captures indexing throughput, query latency percentiles, and heap usage.
type BenchReport struct {
	Name              string
	NumChunks         int
	Dim               int
	Queries           int
	TopK              int
	IndexDuration     time.Duration
	IndexChunksPerSec float64
	P50Latency        time.Duration
	P95Latency        time.Duration
	P99Latency        time.Duration
	HeapAllocBytes    uint64
	AllocDeltaBytes   uint64
}

// BenchmarkHook receives a BenchReport after a benchmark run completes, allowing CLI tools,
// CI scripts, or future HNSW-vs-baseline comparisons to record or assert metrics.
type BenchmarkHook func(report BenchReport)

// GenerateSyntheticStore populates a fresh MemoryStore with deterministic unit-normalized
// synthetic vectors and returns the store along with synthetic query vectors.
func GenerateSyntheticStore(cfg BenchConfig) (*store.MemoryStore, [][]float32, error) {
	if cfg.Dim <= 0 {
		return nil, nil, embedder.ErrInvalidDimension
	}
	if cfg.NumChunks < 0 {
		cfg.NumChunks = 0
	}
	if cfg.Queries < 0 {
		cfg.Queries = 0
	}

	s, err := store.NewMemoryStoreWithCapacity(cfg.Dim, cfg.NumChunks)
	if err != nil {
		return nil, nil, err
	}

	rng := rand.New(rand.NewSource(cfg.Seed))
	vec := make([]float32, cfg.Dim)
	now := time.Unix(1700000000, 0).UTC()

	for i := 0; i < cfg.NumChunks; i++ {
		fillNormalizedRandomVector(rng, vec)
		chunk := chunker.Chunk{
			FilePath:    fmt.Sprintf("synthetic/doc_%04d.md", i/10),
			Index:       i % 10,
			StartByte:   0,
			EndByte:     64,
			ModTime:     now,
			ContentHash: fmt.Sprintf("syn-%d", i),
			Text:        "synthetic benchmark chunk payload",
		}
		if _, err := s.Upsert(chunk, vec, "synthetic-v1"); err != nil {
			return nil, nil, err
		}
	}

	queries := make([][]float32, cfg.Queries)
	for i := 0; i < cfg.Queries; i++ {
		q := make([]float32, cfg.Dim)
		fillNormalizedRandomVector(rng, q)
		queries[i] = q
	}

	return s, queries, nil
}

// RunBruteForceBenchmark executes a synthetic indexing + cosine search benchmark and invokes
// hook (if non-nil) with the resulting report.
func RunBruteForceBenchmark(ctx context.Context, cfg BenchConfig, hook BenchmarkHook) (BenchReport, error) {
	if cfg.Dim <= 0 {
		cfg.Dim = embedder.DefaultHashDim
	}
	if cfg.NumChunks <= 0 {
		cfg.NumChunks = DefaultBenchChunks
	}
	if cfg.Queries <= 0 {
		cfg.Queries = DefaultBenchQueries
	}
	if cfg.TopK <= 0 {
		cfg.TopK = DefaultBenchTopK
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	indexStart := time.Now()
	s, queries, err := GenerateSyntheticStore(cfg)
	if err != nil {
		return BenchReport{}, err
	}
	indexDur := time.Since(indexStart)

	var afterIndex runtime.MemStats
	runtime.ReadMemStats(&afterIndex)

	searcher := NewBruteForce(s)
	latencies := make([]time.Duration, 0, len(queries))
	for _, q := range queries {
		qStart := time.Now()
		if _, err := searcher.Search(ctx, q, cfg.TopK); err != nil {
			return BenchReport{}, err
		}
		latencies = append(latencies, time.Since(qStart))
	}

	sort.Slice(latencies, func(i, j int) bool {
		return latencies[i] < latencies[j]
	})

	chunksPerSec := 0.0
	if indexDur > 0 {
		chunksPerSec = float64(cfg.NumChunks) / indexDur.Seconds()
	}

	var allocDelta uint64
	if afterIndex.TotalAlloc >= before.TotalAlloc {
		allocDelta = afterIndex.TotalAlloc - before.TotalAlloc
	}

	report := BenchReport{
		Name:              "brute-force-cosine",
		NumChunks:         cfg.NumChunks,
		Dim:               cfg.Dim,
		Queries:           len(latencies),
		TopK:              cfg.TopK,
		IndexDuration:     indexDur,
		IndexChunksPerSec: chunksPerSec,
		P50Latency:        Percentile(latencies, 50),
		P95Latency:        Percentile(latencies, 95),
		P99Latency:        Percentile(latencies, 99),
		HeapAllocBytes:    afterIndex.HeapAlloc,
		AllocDeltaBytes:   allocDelta,
	}

	if hook != nil {
		hook(report)
	}
	return report, nil
}

// Percentile returns the nearest-rank percentile p in [0, 100] from a sorted slice of durations.
func Percentile(sorted []time.Duration, p float64) time.Duration {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[n-1]
	}
	idx := int(math.Ceil((p/100.0)*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}

func fillNormalizedRandomVector(rng *rand.Rand, dst []float32) {
	for i := range dst {
		dst[i] = float32(rng.NormFloat64())
	}
	embedder.NormalizeInPlace(dst)
}
