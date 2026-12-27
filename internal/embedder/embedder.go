package embedder

import (
	"context"
	"errors"
	"math"
)

var (
	// ErrInvalidDimension is returned when an embedder or vector has a non-positive dimension.
	ErrInvalidDimension = errors.New("embedder: dimension must be greater than zero")
	// ErrDimensionMismatch is returned when comparing vectors of unequal lengths.
	ErrDimensionMismatch = errors.New("embedder: vector dimensions do not match")
	// ErrEmptyVector is returned when a vector operation receives zero-length inputs.
	ErrEmptyVector = errors.New("embedder: vector must not be empty")
)

// Embedder converts text into fixed-dimension dense float32 vectors completely offline.
// Implementations must be safe for concurrent use by multiple goroutines.
type Embedder interface {
	// Name returns a stable identifier for the model/implementation and version.
	Name() string
	// Dim returns the fixed output vector dimensionality.
	Dim() int
	// Embed computes a single vector embedding for text.
	Embed(ctx context.Context, text string) ([]float32, error)
	// EmbedBatch computes vector embeddings for texts in input order.
	EmbedBatch(ctx context.Context, texts []string) ([][]float32, error)
}

// NormalizeInPlace scales v to unit L2 length. Zero vectors are left unchanged.
func NormalizeInPlace(v []float32) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return
	}
	invNorm := 1.0 / math.Sqrt(sum)
	for i := range v {
		v[i] = float32(float64(v[i]) * invNorm)
	}
}

// DotProduct computes the inner product of two equal-length vectors using float64 accumulation.
func DotProduct(a, b []float32) (float32, error) {
	if len(a) == 0 && len(b) == 0 {
		return 0, ErrEmptyVector
	}
	if len(a) != len(b) {
		return 0, ErrDimensionMismatch
	}
	var sum float64
	for i := range a {
		sum += float64(a[i]) * float64(b[i])
	}
	return float32(sum), nil
}

// CosineSimilarity computes the cosine similarity in [-1, 1] between two equal-length vectors.
// If either vector has zero magnitude, it returns 0 with a nil error.
func CosineSimilarity(a, b []float32) (float32, error) {
	if len(a) == 0 && len(b) == 0 {
		return 0, ErrEmptyVector
	}
	if len(a) != len(b) {
		return 0, ErrDimensionMismatch
	}

	var dot, normA, normB float64
	for i := range a {
		af := float64(a[i])
		bf := float64(b[i])
		dot += af * bf
		normA += af * af
		normB += bf * bf
	}
	if normA == 0 || normB == 0 {
		return 0, nil
	}
	return float32(dot / (math.Sqrt(normA) * math.Sqrt(normB))), nil
}
