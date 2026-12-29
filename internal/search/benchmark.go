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

// BenchReport captures indexing throughput, query latency percentiles, recall, and heap usage.
type BenchReport struct {
	Name              string
	NumChunks         int
	Dim               int
	Queries           int
	TopK              int
	RecallAtK         float64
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
		RecallAtK:         1.0,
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

// ComputeRecallAtK returns the fraction of exact top-k result IDs recovered by approx top-k.
func ComputeRecallAtK(approx, exact []Result, k int) float64 {
	if k <= 0 {
		return 0
	}
	if len(exact) == 0 {
		if len(approx) == 0 {
			return 1.0
		}
		return 0
	}

	limit := k
	if len(exact) < limit {
		limit = len(exact)
	}
	exactIDs := make(map[uint64]struct{}, limit)
	for i := 0; i < limit; i++ {
		exactIDs[exact[i].ID] = struct{}{}
	}

	approxLimit := k
	if len(approx) < approxLimit {
		approxLimit = len(approx)
	}
	seen := make(map[uint64]struct{}, approxLimit)
	hits := 0
	for i := 0; i < approxLimit; i++ {
		id := approx[i].ID
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if _, ok := exactIDs[id]; ok {
			hits++
		}
	}
	return float64(hits) / float64(limit)
}

// GenerateClusteredStore populates a MemoryStore with realistic multi-cluster unit-normalized
// vectors (modeling topical locality of real document embeddings) and matching query vectors.
func GenerateClusteredStore(cfg BenchConfig, numClusters int, noiseStdDev float64) (*store.MemoryStore, [][]float32, error) {
	if cfg.Dim <= 0 {
		return nil, nil, embedder.ErrInvalidDimension
	}
	if numClusters <= 0 {
		numClusters = 64
	}
	if noiseStdDev <= 0 {
		noiseStdDev = 0.25
	}

	s, err := store.NewMemoryStoreWithCapacity(cfg.Dim, cfg.NumChunks)
	if err != nil {
		return nil, nil, err
	}

	rng := rand.New(rand.NewSource(cfg.Seed))
	centroids := make([][]float32, numClusters)
	for c := 0; c < numClusters; c++ {
		v := make([]float32, cfg.Dim)
		fillNormalizedRandomVector(rng, v)
		centroids[c] = v
	}

	vec := make([]float32, cfg.Dim)
	now := time.Unix(1700000000, 0).UTC()
	// Scale per-coordinate noise by 1/sqrt(dim) so ||noise|| ≈ noiseStdDev regardless of dimension,
	// avoiding signal washout in 384-D space (matches realistic embedding cluster tightness).
	coordStd := noiseStdDev / math.Sqrt(float64(cfg.Dim))

	for i := 0; i < cfg.NumChunks; i++ {
		center := centroids[i%numClusters]
		for d := 0; d < cfg.Dim; d++ {
			vec[d] = center[d] + float32(rng.NormFloat64()*coordStd)
		}
		embedder.NormalizeInPlace(vec)
		chunk := chunker.Chunk{
			FilePath:    fmt.Sprintf("synthetic/cluster_%03d/doc_%04d.md", i%numClusters, i/numClusters),
			Index:       i % 10,
			StartByte:   0,
			EndByte:     64,
			ModTime:     now,
			ContentHash: fmt.Sprintf("clu-%d", i),
			Text:        "synthetic clustered benchmark chunk payload",
		}
		if _, err := s.Upsert(chunk, vec, "clustered-v1"); err != nil {
			return nil, nil, err
		}
	}

	queries := make([][]float32, cfg.Queries)
	for i := 0; i < cfg.Queries; i++ {
		center := centroids[i%numClusters]
		q := make([]float32, cfg.Dim)
		for d := 0; d < cfg.Dim; d++ {
			q[d] = center[d] + float32(rng.NormFloat64()*coordStd)
		}
		embedder.NormalizeInPlace(q)
		queries[i] = q
	}

	return s, queries, nil
}

// RunComparisonBenchmark benchmarks both exact BruteForce cosine search and HNSW over the
// exact same dataset and queries, reporting throughput, p50/p95/p99 latency, heap usage,
// and Recall@K of HNSW against BruteForce.
func RunComparisonBenchmark(ctx context.Context, cfg BenchConfig, hnswCfg HNSWConfig, hook BenchmarkHook) (BenchReport, BenchReport, error) {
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
	hnswCfg.Dim = cfg.Dim

	s, queries, err := GenerateClusteredStore(cfg, 64, 0.25)
	if err != nil {
		return BenchReport{}, BenchReport{}, err
	}

	bf := NewBruteForce(s)
	exactResults := make([][]Result, len(queries))
	bfLatencies := make([]time.Duration, 0, len(queries))
	for i, q := range queries {
		start := time.Now()
		res, err := bf.Search(ctx, q, cfg.TopK)
		if err != nil {
			return BenchReport{}, BenchReport{}, err
		}
		bfLatencies = append(bfLatencies, time.Since(start))
		exactResults[i] = res
	}
	sort.Slice(bfLatencies, func(i, j int) bool { return bfLatencies[i] < bfLatencies[j] })

	var bfMem runtime.MemStats
	runtime.ReadMemStats(&bfMem)
	bfReport := BenchReport{
		Name:       "brute-force-cosine",
		NumChunks:  cfg.NumChunks,
		Dim:        cfg.Dim,
		Queries:    len(queries),
		TopK:       cfg.TopK,
		RecallAtK:  1.0,
		P50Latency: Percentile(bfLatencies, 50),
		P95Latency: Percentile(bfLatencies, 95),
		P99Latency: Percentile(bfLatencies, 99),
		HeapAllocBytes: bfMem.HeapAlloc,
	}
	if hook != nil {
		hook(bfReport)
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	hnsw, err := NewHNSW(hnswCfg)
	if err != nil {
		return BenchReport{}, BenchReport{}, err
	}

	buildStart := time.Now()
	if err := s.SearchView(func(records []store.ChunkRecord, vectors []float32, dim int) error {
		for i, rec := range records {
			if err := hnsw.Upsert(rec.ID, rec.Chunk, rec.Model, vectors[i*dim:(i+1)*dim]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return BenchReport{}, BenchReport{}, err
	}
	buildDur := time.Since(buildStart)

	var afterBuild runtime.MemStats
	runtime.ReadMemStats(&afterBuild)

	hnswLatencies := make([]time.Duration, 0, len(queries))
	var recallSum float64
	for i, q := range queries {
		start := time.Now()
		res, err := hnsw.Search(ctx, q, cfg.TopK)
		if err != nil {
			return BenchReport{}, BenchReport{}, err
		}
		hnswLatencies = append(hnswLatencies, time.Since(start))
		recallSum += ComputeRecallAtK(res, exactResults[i], cfg.TopK)
	}
	sort.Slice(hnswLatencies, func(i, j int) bool { return hnswLatencies[i] < hnswLatencies[j] })

	var chunksPerSec float64
	if buildDur > 0 {
		chunksPerSec = float64(cfg.NumChunks) / buildDur.Seconds()
	}
	var allocDelta uint64
	if afterBuild.TotalAlloc >= before.TotalAlloc {
		allocDelta = afterBuild.TotalAlloc - before.TotalAlloc
	}

	hnswReport := BenchReport{
		Name:              "hnsw-cosine",
		NumChunks:         cfg.NumChunks,
		Dim:               cfg.Dim,
		Queries:           len(queries),
		TopK:              cfg.TopK,
		RecallAtK:         recallSum / float64(len(queries)),
		IndexDuration:     buildDur,
		IndexChunksPerSec: chunksPerSec,
		P50Latency:        Percentile(hnswLatencies, 50),
		P95Latency:        Percentile(hnswLatencies, 95),
		P99Latency:        Percentile(hnswLatencies, 99),
		HeapAllocBytes:    afterBuild.HeapAlloc,
		AllocDeltaBytes:   allocDelta,
	}
	if hook != nil {
		hook(hnswReport)
	}

	return bfReport, hnswReport, nil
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
