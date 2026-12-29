package search

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"testing"

	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/store"
)

func TestHNSWConfigValidationAndEmptyInputs(t *testing.T) {
	if _, err := NewHNSW(HNSWConfig{Dim: 0}); !errors.Is(err, ErrInvalidHNSWConfig) {
		t.Errorf("expected ErrInvalidHNSWConfig for Dim=0, got %v", err)
	}
	if _, err := NewHNSW(HNSWConfig{Dim: 8, M: 1}); !errors.Is(err, ErrInvalidHNSWConfig) {
		t.Errorf("expected ErrInvalidHNSWConfig for M=1, got %v", err)
	}

	h, err := NewHNSW(DefaultHNSWConfig(3))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if res, err := h.Search(ctx, []float32{1, 0, 0}, 5); err != nil || len(res) != 0 {
		t.Fatalf("expected empty result on empty HNSW, got len=%d err=%v", len(res), err)
	}
	if _, err := h.Search(ctx, []float32{1, 0}, 5); !errors.Is(err, ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch on Search, got %v", err)
	}
	if err := h.Upsert(1, testChunk("a.md", 0, "a"), "m", []float32{1, 0}); !errors.Is(err, ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch on Upsert, got %v", err)
	}
	if res, err := h.Search(ctx, []float32{1, 0, 0}, 0); err != nil || len(res) != 0 {
		t.Errorf("expected empty result for topK=0, got len=%d err=%v", len(res), err)
	}

	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := h.Search(cctx, []float32{1, 0, 0}, 5); err == nil {
		t.Errorf("expected context cancellation error")
	}
}

func TestHNSWUpsertDeleteAndZeroVector(t *testing.T) {
	h, err := NewHNSW(DefaultHNSWConfig(3))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	_ = h.Upsert(1, testChunk("a.md", 0, "a"), "m", []float32{1, 0, 0})
	_ = h.Upsert(2, testChunk("b.md", 0, "b"), "m", []float32{0, 1, 0})
	_ = h.Upsert(3, testChunk("z.md", 0, "z"), "m", []float32{0, 0, 0})

	if h.Len() != 3 {
		t.Fatalf("expected Len=3, got %d", h.Len())
	}

	// Replace id=1 to point along +Z.
	_ = h.Upsert(1, testChunk("a.md", 0, "a-updated"), "m", []float32{0, 0, 1})
	if h.Len() != 3 {
		t.Fatalf("expected Len=3 after replace, got %d", h.Len())
	}
	res, err := h.Search(ctx, []float32{0, 0, 1}, 1)
	if err != nil || len(res) != 1 || res[0].ID != 1 || res[0].Chunk.Text != "a-updated" {
		t.Fatalf("expected updated id=1, got %+v err=%v", res, err)
	}

	// Zero query yields zero scores without NaN.
	zRes, err := h.Search(ctx, []float32{0, 0, 0}, 3)
	if err != nil || len(zRes) != 3 {
		t.Fatalf("zero query failed: len=%d err=%v", len(zRes), err)
	}
	for _, r := range zRes {
		if r.Score != 0 || math.IsNaN(float64(r.Score)) {
			t.Errorf("expected score=0 for zero query, got %v", r.Score)
		}
	}

	// Delete id=1 and verify it never appears again.
	if !h.Delete(1) {
		t.Errorf("expected Delete(1)=true")
	}
	if h.Delete(1) {
		t.Errorf("expected second Delete(1)=false")
	}
	if h.Len() != 2 {
		t.Fatalf("expected Len=2 after delete, got %d", h.Len())
	}
	after, err := h.Search(ctx, []float32{0, 0, 1}, 5)
	if err != nil {
		t.Fatalf("Search after delete: %v", err)
	}
	for _, r := range after {
		if r.ID == 1 {
			t.Errorf("deleted id=1 appeared in results: %+v", after)
		}
	}
}

func TestHNSWHighRecallOnClusteredVectors(t *testing.T) {
	const (
		dim      = 64
		clusters = 20
		perClust = 60 // 1,200 total vectors
		topK     = 10
		queries  = 40
	)

	rng := rand.New(rand.NewSource(123))
	centroids := make([][]float32, clusters)
	for c := 0; c < clusters; c++ {
		v := make([]float32, dim)
		fillNormalizedRandomVector(rng, v)
		centroids[c] = v
	}

	s, err := store.NewMemoryStore(dim)
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultHNSWConfig(dim)
	cfg.M = 16
	cfg.EfConstruction = 128
	cfg.EfSearch = 64
	hnsw, err := NewHNSW(cfg)
	if err != nil {
		t.Fatal(err)
	}

	for c := 0; c < clusters; c++ {
		for j := 0; j < perClust; j++ {
			v := make([]float32, dim)
			for d := 0; d < dim; d++ {
				v[d] = centroids[c][d] + float32(rng.NormFloat64()*0.15)
			}
			embedder.NormalizeInPlace(v)
			chunk := testChunk(fmt.Sprintf("c%d/d%d.md", c, j), 0, "clustered")
			id, err := s.Upsert(chunk, v, "m")
			if err != nil {
				t.Fatal(err)
			}
			if err := hnsw.Upsert(id, chunk, "m", v); err != nil {
				t.Fatal(err)
			}
		}
	}

	exactSearcher := NewBruteForce(s)
	ctx := context.Background()

	var recallSum float64
	for q := 0; q < queries; q++ {
		c := q % clusters
		qv := make([]float32, dim)
		for d := 0; d < dim; d++ {
			qv[d] = centroids[c][d] + float32(rng.NormFloat64()*0.15)
		}
		embedder.NormalizeInPlace(qv)

		exact, err := exactSearcher.Search(ctx, qv, topK)
		if err != nil {
			t.Fatal(err)
		}
		approx, err := hnsw.Search(ctx, qv, topK)
		if err != nil {
			t.Fatal(err)
		}
		recallSum += ComputeRecallAtK(approx, exact, topK)
	}

	avgRecall := recallSum / float64(queries)
	if avgRecall < 0.95 {
		t.Errorf("expected Recall@%d >= 0.95 on clustered vectors, got %.3f", topK, avgRecall)
	}
	t.Logf("Clustered 1200x%d Recall@%d = %.3f", dim, topK, avgRecall)
}
