package embedder

import (
	"context"
	"fmt"
	"strings"
	"unicode"
)

const (
	// DefaultHashDim is the default vector dimensionality for HashEmbedder.
	DefaultHashDim = 384

	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211

	unigramWeight  float32 = 1.0
	bigramWeight   float32 = 0.5
	charGramWeight float32 = 0.25

	saltUnigram  uint64 = 0x9e3779b97f4a7c15
	saltBigram   uint64 = 0xc2b2ae3d27d4eb4f
	saltCharGram uint64 = 0x165667b19e3779f9
)

// HashEmbedder is a strictly offline, zero-dependency baseline Embedder using signed
// feature hashing (Weinberger et al.) over lowercased unigrams, token bigrams, and
// character trigrams. It produces deterministic L2-normalized float32 vectors and is
// intended as a fast baseline behind the Embedder interface until a local dense model
// runtime (e.g., ONNX/CoreML) is plugged in.
type HashEmbedder struct {
	dim  int
	name string
}

// NewHashEmbedder creates a HashEmbedder with the given output dimension.
func NewHashEmbedder(dim int) (*HashEmbedder, error) {
	if dim <= 0 {
		return nil, ErrInvalidDimension
	}
	return &HashEmbedder{
		dim:  dim,
		name: fmt.Sprintf("hash-bow-v1-%d", dim),
	}, nil
}

// Name returns the stable identifier for this embedder configuration.
func (h *HashEmbedder) Name() string {
	return h.name
}

// Dim returns the output vector dimensionality.
func (h *HashEmbedder) Dim() int {
	return h.dim
}

// Embed computes a single L2-normalized feature-hashed vector for text.
// Empty or punctuation-only text returns a zero vector of length Dim().
func (h *HashEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	vec := make([]float32, h.dim)
	tokens := tokenize(text)
	if len(tokens) == 0 {
		return vec, nil
	}

	for i, tok := range tokens {
		addFeature(vec, hashString(tok, saltUnigram), unigramWeight)

		if i > 0 {
			addFeature(vec, hashPair(tokens[i-1], tok, saltBigram), bigramWeight)
		}

		// Character trigrams provide partial robustness to morphological variants (e.g. index/indexing).
		if len(tok) >= 4 {
			for j := 0; j+3 <= len(tok); j++ {
				addFeature(vec, hashString(tok[j:j+3], saltCharGram), charGramWeight)
			}
		}
	}

	NormalizeInPlace(vec)
	return vec, nil
}

// EmbedBatch computes embeddings for all texts in input order, honoring context cancellation.
func (h *HashEmbedder) EmbedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		vec, err := h.Embed(ctx, text)
		if err != nil {
			return nil, err
		}
		out[i] = vec
	}
	return out, nil
}

func tokenize(text string) []string {
	var tokens []string
	var buf strings.Builder

	flush := func() {
		if buf.Len() > 0 {
			tokens = append(tokens, buf.String())
			buf.Reset()
		}
	}

	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			buf.WriteRune(unicode.ToLower(r))
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func addFeature(vec []float32, hash uint64, weight float32) {
	bucket := int(hash % uint64(len(vec)))
	// Top bit chooses sign (+1/-1) to keep inner-product estimation unbiased under collisions.
	if (hash>>63)&1 == 0 {
		vec[bucket] += weight
	} else {
		vec[bucket] -= weight
	}
}

func hashString(s string, salt uint64) uint64 {
	h := fnvOffset64 ^ salt
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= fnvPrime64
	}
	return h
}

func hashPair(a, b string, salt uint64) uint64 {
	h := fnvOffset64 ^ salt
	for i := 0; i < len(a); i++ {
		h ^= uint64(a[i])
		h *= fnvPrime64
	}
	h ^= 0x00 // separator prevents "ab"+"c" colliding with "a"+"bc"
	h *= fnvPrime64
	for i := 0; i < len(b); i++ {
		h ^= uint64(b[i])
		h *= fnvPrime64
	}
	return h
}
