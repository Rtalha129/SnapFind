package search

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/store"
)

func testChunk(path string, idx int, text string) chunker.Chunk {
	return chunker.Chunk{
		FilePath:    path,
		Index:       idx,
		StartByte:   0,
		EndByte:     len(text),
		ModTime:     time.Unix(1700000000, 0).UTC(),
		ContentHash: path,
		Text:        text,
	}
}

func TestBruteForceEmptyAndInvalidInputs(t *testing.T) {
	s, err := store.NewMemoryStore(3)
	if err != nil {
		t.Fatal(err)
	}
	bf := NewBruteForce(s)
	ctx := context.Background()

	// Empty store.
	res, err := bf.Search(ctx, []float32{1, 0, 0}, 5)
	if err != nil || len(res) != 0 {
		t.Fatalf("expected empty result on empty store, got len=%d err=%v", len(res), err)
	}

	// Non-positive topK.
	res, err = bf.Search(ctx, []float32{1, 0, 0}, 0)
	if err != nil || len(res) != 0 {
		t.Fatalf("expected empty result for topK=0, got len=%d err=%v", len(res), err)
	}

	// Dimension mismatch.
	if _, err := bf.Search(ctx, []float32{1, 0}, 5); !errors.Is(err, ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch, got %v", err)
	}

	// Nil store.
	if res, err := NewBruteForce(nil).Search(ctx, []float32{1, 0, 0}, 5); err != nil || len(res) != 0 {
		t.Errorf("expected nil, nil for nil store, got %+v %v", res, err)
	}

	// Cancelled context.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := bf.Search(cctx, []float32{1, 0, 0}, 5); err == nil {
		t.Errorf("expected context cancellation error")
	}
}

func TestBruteForceRankingAndTieBreaking(t *testing.T) {
	s, err := store.NewMemoryStore(2)
	if err != nil {
		t.Fatal(err)
	}

	id1, _ := s.Upsert(testChunk("exact.md", 0, "exact"), []float32{1, 0}, "m")
	id2, _ := s.Upsert(testChunk("tie_a.md", 0, "tie a"), []float32{0.6, 0.8}, "m")
	id3, _ := s.Upsert(testChunk("tie_b.md", 0, "tie b"), []float32{0.6, 0.8}, "m")
	_, _ = s.Upsert(testChunk("opp.md", 0, "opposite"), []float32{-1, 0}, "m")

	bf := NewBruteForce(s)
	results, err := bf.Search(context.Background(), []float32{1, 0}, 3)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}

	if results[0].ID != id1 || math.Abs(float64(results[0].Score-1.0)) > 1e-6 {
		t.Errorf("expected exact match first, got %+v", results[0])
	}
	if results[1].ID != id2 || results[2].ID != id3 {
		t.Errorf("expected deterministic ascending ID tie-break (%d before %d), got %d then %d",
			id2, id3, results[1].ID, results[2].ID)
	}

	// topK > Len() should clamp cleanly to Len().
	all, err := bf.Search(context.Background(), []float32{1, 0}, 50)
	if err != nil || len(all) != 4 {
		t.Errorf("expected all 4 results when topK>Len, got len=%d err=%v", len(all), err)
	}

	// Zero query vector should return 0 scores without NaN.
	zeros, err := bf.Search(context.Background(), []float32{0, 0}, 2)
	if err != nil || len(zeros) != 2 {
		t.Fatalf("zero query search failed: len=%d err=%v", len(zeros), err)
	}
	for _, r := range zeros {
		if r.Score != 0 || math.IsNaN(float64(r.Score)) {
			t.Errorf("expected zero score for zero query, got %v", r.Score)
		}
	}
}

func TestSearchTextEndToEndWithHashEmbedder(t *testing.T) {
	emb, err := embedder.NewHashEmbedder(embedder.DefaultHashDim)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.NewMemoryStore(emb.Dim())
	if err != nil {
		t.Fatal(err)
	}

	docs := []struct {
		path string
		text string
	}{
		{"cooking.md", "Sourdough starter hydration ratio and Dutch oven baking temperature"},
		{"snapfind.md", "Offline semantic search indexer for macOS using Go and HNSW vectors"},
		{"travel.md", "Train timetable from Kyoto to Osaka with Shinkansen pass notes"},
	}

	ctx := context.Background()
	for _, d := range docs {
		vec, err := emb.Embed(ctx, d.text)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Upsert(testChunk(d.path, 0, d.text), vec, emb.Name()); err != nil {
			t.Fatal(err)
		}
	}

	results, err := SearchText(ctx, emb, NewBruteForce(s), "macOS offline semantic indexer", 2)
	if err != nil {
		t.Fatalf("SearchText failed: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}
	if results[0].Chunk.FilePath != "snapfind.md" {
		t.Errorf("expected snapfind.md as top result, got %s (score=%f)", results[0].Chunk.FilePath, results[0].Score)
	}
}

func TestPercentileAndBenchmarkHook(t *testing.T) {
	if got := Percentile(nil, 50); got != 0 {
		t.Errorf("expected 0 for empty slice, got %v", got)
	}
	samples := []time.Duration{
		1 * time.Millisecond,
		2 * time.Millisecond,
		3 * time.Millisecond,
		4 * time.Millisecond,
		5 * time.Millisecond,
	}
	if got := Percentile(samples, 50); got != 3*time.Millisecond {
		t.Errorf("p50: want 3ms, got %v", got)
	}
	if got := Percentile(samples, 95); got != 5*time.Millisecond {
		t.Errorf("p95: want 5ms, got %v", got)
	}
	if got := Percentile(samples, 0); got != 1*time.Millisecond {
		t.Errorf("p0: want 1ms, got %v", got)
	}
	if got := Percentile(samples, 100); got != 5*time.Millisecond {
		t.Errorf("p100: want 5ms, got %v", got)
	}

	var hookCalled bool
	report, err := RunBruteForceBenchmark(context.Background(), BenchConfig{
		NumChunks: 100,
		Dim:       32,
		Queries:   10,
		TopK:      5,
		Seed:      7,
	}, func(r BenchReport) {
		hookCalled = true
		if r.NumChunks != 100 || r.Queries != 10 {
			t.Errorf("unexpected hook report: %+v", r)
		}
	})
	if err != nil {
		t.Fatalf("RunBruteForceBenchmark failed: %v", err)
	}
	if !hookCalled {
		t.Errorf("expected benchmark hook to be invoked")
	}
	if report.IndexChunksPerSec <= 0 {
		t.Errorf("expected positive indexing throughput, got %f", report.IndexChunksPerSec)
	}
	if report.P99Latency < report.P50Latency {
		t.Errorf("expected p99 (%v) >= p50 (%v)", report.P99Latency, report.P50Latency)
	}
}
