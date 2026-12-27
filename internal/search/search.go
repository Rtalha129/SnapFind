package search

import (
	"container/heap"
	"context"
	"errors"
	"math"
	"sort"

	"github.com/Rtalha129/SnapFind/internal/chunker"
	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/store"
)

// ErrDimensionMismatch is returned when a query vector length does not match the store dimension.
var ErrDimensionMismatch = errors.New("search: query vector dimension does not match store")

// Result represents a single ranked retrieval hit.
type Result struct {
	ID    uint64
	Chunk chunker.Chunk
	Model string
	Score float32
}

// Searcher is the shared vector retrieval contract implemented by BruteForce
// and (in Slice 3) hybrid BM25 + HNSW search engines.
type Searcher interface {
	Search(ctx context.Context, queryVec []float32, topK int) ([]Result, error)
}

// BruteForce performs an exact linear cosine similarity scan over a RecordStore.
// It serves as the ground-truth baseline for recall and latency benchmarking.
type BruteForce struct {
	store store.RecordStore
}

// NewBruteForce constructs an exact cosine similarity Searcher backed by s.
func NewBruteForce(s store.RecordStore) *BruteForce {
	return &BruteForce{store: s}
}

// Search returns up to topK results ordered by descending cosine similarity
// (ties broken deterministically by ascending record ID).
func (b *BruteForce) Search(ctx context.Context, queryVec []float32, topK int) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.store == nil || topK <= 0 {
		return nil, nil
	}
	if len(queryVec) != b.store.Dim() {
		return nil, ErrDimensionMismatch
	}

	var queryNormSq float64
	for _, x := range queryVec {
		xf := float64(x)
		queryNormSq += xf * xf
	}
	queryNorm := math.Sqrt(queryNormSq)

	var results []Result

	err := b.store.SearchView(func(records []store.ChunkRecord, vectors []float32, dim int) error {
		if len(records) == 0 {
			return nil
		}

		k := topK
		if k > len(records) {
			k = len(records)
		}

		h := make(minResultHeap, 0, k)

		for i, rec := range records {
			// Check cancellation periodically without adding overhead on every single vector.
			if i&1023 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}

			var score float32
			if queryNorm > 0 {
				vec := vectors[i*dim : (i+1)*dim]
				var dot, vecNormSq float64
				for j := 0; j < dim; j++ {
					vf := float64(vec[j])
					qf := float64(queryVec[j])
					dot += vf * qf
					vecNormSq += vf * vf
				}
				if vecNormSq > 0 {
					score = float32(dot / (queryNorm * math.Sqrt(vecNormSq)))
				}
			}

			if len(h) < k {
				heap.Push(&h, Result{
					ID:    rec.ID,
					Chunk: rec.Chunk,
					Model: rec.Model,
					Score: score,
				})
				continue
			}

			if isBetter(score, rec.ID, h[0].Score, h[0].ID) {
				h[0] = Result{
					ID:    rec.ID,
					Chunk: rec.Chunk,
					Model: rec.Model,
					Score: score,
				}
				heap.Fix(&h, 0)
			}
		}

		results = make([]Result, len(h))
		copy(results, h)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(results, func(i, j int) bool {
		return isBetter(results[i].Score, results[i].ID, results[j].Score, results[j].ID)
	})
	return results, nil
}

// SearchText embeds query with e and executes a vector search against s.
func SearchText(ctx context.Context, e embedder.Embedder, s Searcher, query string, topK int) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	vec, err := e.Embed(ctx, query)
	if err != nil {
		return nil, err
	}
	return s.Search(ctx, vec, topK)
}

func isBetter(scoreA float32, idA uint64, scoreB float32, idB uint64) bool {
	if scoreA != scoreB {
		return scoreA > scoreB
	}
	return idA < idB
}

// minResultHeap orders the worst candidate (lowest Score, highest ID) at index 0.
type minResultHeap []Result

func (h minResultHeap) Len() int { return len(h) }

func (h minResultHeap) Less(i, j int) bool {
	if h[i].Score != h[j].Score {
		return h[i].Score < h[j].Score
	}
	return h[i].ID > h[j].ID
}

func (h minResultHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }

func (h *minResultHeap) Push(x any) {
	*h = append(*h, x.(Result))
}

func (h *minResultHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	old[n-1] = Result{}
	*h = old[:n-1]
	return item
}
