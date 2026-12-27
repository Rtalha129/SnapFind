package embedder

import (
	"context"
	"errors"
	"math"
	"testing"
)

func vectorNorm(v []float32) float64 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum)
}

func TestHashEmbedderInvalidDim(t *testing.T) {
	for _, dim := range []int{0, -1, -384} {
		if _, err := NewHashEmbedder(dim); !errors.Is(err, ErrInvalidDimension) {
			t.Errorf("dim=%d: expected ErrInvalidDimension, got %v", dim, err)
		}
	}
}

func TestHashEmbedderDeterminismAndNormalization(t *testing.T) {
	emb, err := NewHashEmbedder(DefaultHashDim)
	if err != nil {
		t.Fatalf("NewHashEmbedder: %v", err)
	}
	if emb.Dim() != DefaultHashDim {
		t.Fatalf("expected Dim=%d, got %d", DefaultHashDim, emb.Dim())
	}
	if emb.Name() == "" {
		t.Fatalf("expected non-empty Name")
	}

	ctx := context.Background()
	v1, err := emb.Embed(ctx, "Local-first semantic search on macOS")
	if err != nil {
		t.Fatalf("Embed v1: %v", err)
	}
	v2, err := emb.Embed(ctx, "Local-first semantic search on macOS")
	if err != nil {
		t.Fatalf("Embed v2: %v", err)
	}
	if len(v1) != DefaultHashDim {
		t.Fatalf("expected len %d, got %d", DefaultHashDim, len(v1))
	}
	for i := range v1 {
		if v1[i] != v2[i] {
			t.Fatalf("non-deterministic output at index %d: %v != %v", i, v1[i], v2[i])
		}
	}

	norm := vectorNorm(v1)
	if math.Abs(norm-1.0) > 1e-5 {
		t.Errorf("expected unit norm, got %f", norm)
	}
}

func TestHashEmbedderEmptyAndPunctuation(t *testing.T) {
	emb, err := NewHashEmbedder(64)
	if err != nil {
		t.Fatalf("NewHashEmbedder: %v", err)
	}
	for _, input := range []string{"", "   \n\t", "... --- !!!"} {
		v, err := emb.Embed(context.Background(), input)
		if err != nil {
			t.Fatalf("Embed(%q): %v", input, err)
		}
		if len(v) != 64 {
			t.Fatalf("expected len 64, got %d", len(v))
		}
		if norm := vectorNorm(v); norm != 0 {
			t.Errorf("expected zero vector for %q, got norm %f", input, norm)
		}
	}
}

func TestHashEmbedderSimilarityOrdering(t *testing.T) {
	emb, err := NewHashEmbedder(DefaultHashDim)
	if err != nil {
		t.Fatalf("NewHashEmbedder: %v", err)
	}
	ctx := context.Background()

	query, err := emb.Embed(ctx, "offline semantic search indexer for macOS")
	if err != nil {
		t.Fatalf("query embed: %v", err)
	}
	related, err := emb.Embed(ctx, "privacy-preserving offline macOS file indexing and semantic search")
	if err != nil {
		t.Fatalf("related embed: %v", err)
	}
	unrelated, err := emb.Embed(ctx, "sourdough bread fermentation temperature schedule")
	if err != nil {
		t.Fatalf("unrelated embed: %v", err)
	}

	simRelated, err := CosineSimilarity(query, related)
	if err != nil {
		t.Fatalf("CosineSimilarity related: %v", err)
	}
	simUnrelated, err := CosineSimilarity(query, unrelated)
	if err != nil {
		t.Fatalf("CosineSimilarity unrelated: %v", err)
	}

	if simRelated <= simUnrelated {
		t.Errorf("expected related similarity (%f) > unrelated similarity (%f)", simRelated, simUnrelated)
	}
}

func TestHashEmbedderBatchAndCancel(t *testing.T) {
	emb, err := NewHashEmbedder(128)
	if err != nil {
		t.Fatalf("NewHashEmbedder: %v", err)
	}

	vecs, err := emb.EmbedBatch(context.Background(), []string{"one", "two", "three"})
	if err != nil {
		t.Fatalf("EmbedBatch: %v", err)
	}
	if len(vecs) != 3 {
		t.Fatalf("expected 3 vectors, got %d", len(vecs))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := emb.Embed(ctx, "hello"); err == nil {
		t.Errorf("expected context cancellation error on Embed")
	}
	if _, err := emb.EmbedBatch(ctx, []string{"hello"}); err == nil {
		t.Errorf("expected context cancellation error on EmbedBatch")
	}
}

func TestCosineSimilarityEdgeCases(t *testing.T) {
	if _, err := CosineSimilarity(nil, nil); !errors.Is(err, ErrEmptyVector) {
		t.Errorf("expected ErrEmptyVector, got %v", err)
	}
	if _, err := CosineSimilarity([]float32{1, 2}, []float32{1}); !errors.Is(err, ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch, got %v", err)
	}
	if _, err := DotProduct([]float32{1, 2}, []float32{1}); !errors.Is(err, ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch from DotProduct, got %v", err)
	}

	sim, err := CosineSimilarity([]float32{0, 0}, []float32{1, 0})
	if err != nil || sim != 0 {
		t.Errorf("zero vector: want (0, nil), got (%f, %v)", sim, err)
	}
	sim, err = CosineSimilarity([]float32{1, 0}, []float32{0, 1})
	if err != nil || math.Abs(float64(sim)) > 1e-6 {
		t.Errorf("orthogonal: want 0, got (%f, %v)", sim, err)
	}
	sim, err = CosineSimilarity([]float32{3, 4}, []float32{6, 8})
	if err != nil || math.Abs(float64(sim-1)) > 1e-6 {
		t.Errorf("parallel: want 1, got (%f, %v)", sim, err)
	}
	sim, err = CosineSimilarity([]float32{1, -2}, []float32{-1, 2})
	if err != nil || math.Abs(float64(sim+1)) > 1e-6 {
		t.Errorf("opposite: want -1, got (%f, %v)", sim, err)
	}
}
