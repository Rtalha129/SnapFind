package search

import (
	"context"
	"sort"

	"github.com/Rtalha129/SnapFind/internal/embedder"
)

const (
	// DefaultRRFK is the standard Reciprocal Rank Fusion smoothing constant
	// (Cormack, Clarke, & Büttcher, 2009).
	DefaultRRFK = 60.0
	// DefaultHybridCandidateMultiplier widens per-retriever top-K before fusion.
	DefaultHybridCandidateMultiplier = 3
)

// HybridConfig configures Reciprocal Rank Fusion across vector and BM25 retrievers.
type HybridConfig struct {
	RRFK                float64
	VectorWeight        float64
	LexicalWeight       float64
	CandidateMultiplier int
}

// DefaultHybridConfig returns balanced RRF fusion defaults.
func DefaultHybridConfig() HybridConfig {
	return HybridConfig{
		RRFK:                DefaultRRFK,
		VectorWeight:        1.0,
		LexicalWeight:       1.0,
		CandidateMultiplier: DefaultHybridCandidateMultiplier,
	}
}

// HybridResult extends Result with per-signal rank and raw score provenance for observability.
type HybridResult struct {
	Result
	VectorRank   int     // 1-indexed rank from vector search (0 if absent)
	LexicalRank  int     // 1-indexed rank from BM25 search (0 if absent)
	VectorScore  float32 // raw cosine similarity from vector search
	LexicalScore float32 // raw BM25 score from lexical search
}

// Hybrid fuses vector similarity (HNSW or BruteForce) and BM25 lexical search using RRF.
type Hybrid struct {
	embedder embedder.Embedder
	vector   Searcher
	lexical  *BM25
	cfg      HybridConfig
}

// NewHybrid constructs a hybrid RRF retriever over emb/vec and lex.
func NewHybrid(emb embedder.Embedder, vec Searcher, lex *BM25, cfg HybridConfig) *Hybrid {
	if cfg.RRFK <= 0 {
		cfg.RRFK = DefaultRRFK
	}
	if cfg.VectorWeight < 0 {
		cfg.VectorWeight = 0
	}
	if cfg.LexicalWeight < 0 {
		cfg.LexicalWeight = 0
	}
	if cfg.VectorWeight == 0 && cfg.LexicalWeight == 0 {
		cfg.VectorWeight = 1.0
		cfg.LexicalWeight = 1.0
	}
	if cfg.CandidateMultiplier <= 0 {
		cfg.CandidateMultiplier = DefaultHybridCandidateMultiplier
	}
	return &Hybrid{
		embedder: emb,
		vector:   vec,
		lexical:  lex,
		cfg:      cfg,
	}
}

// Search executes vector and BM25 retrieval for query and returns up to topK fused results
// ordered by descending RRF score (ties broken deterministically by ascending ID).
func (h *Hybrid) Search(ctx context.Context, query string, topK int) ([]HybridResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if topK <= 0 {
		return nil, nil
	}

	candidateK := topK * h.cfg.CandidateMultiplier
	if candidateK < 30 {
		candidateK = 30
	}

	var (
		vecHits []Result
		lexHits []Result
		err     error
	)

	if h.vector != nil && h.embedder != nil && h.cfg.VectorWeight > 0 {
		vecHits, err = SearchText(ctx, h.embedder, h.vector, query, candidateK)
		if err != nil {
			return nil, err
		}
	}

	if h.lexical != nil && h.cfg.LexicalWeight > 0 {
		lexHits, err = h.lexical.Search(ctx, query, candidateK)
		if err != nil {
			return nil, err
		}
	}

	if len(vecHits) == 0 && len(lexHits) == 0 {
		return nil, nil
	}

	fused := make(map[uint64]*HybridResult, len(vecHits)+len(lexHits))
	k := h.cfg.RRFK

	for i, hit := range vecHits {
		rank := i + 1
		rec := fused[hit.ID]
		if rec == nil {
			rec = &HybridResult{
				Result: Result{
					ID:    hit.ID,
					Chunk: hit.Chunk,
					Model: hit.Model,
				},
			}
			fused[hit.ID] = rec
		}
		rec.VectorRank = rank
		rec.VectorScore = hit.Score
		rec.Score += float32(h.cfg.VectorWeight / (k + float64(rank)))
	}

	for i, hit := range lexHits {
		rank := i + 1
		rec := fused[hit.ID]
		if rec == nil {
			rec = &HybridResult{
				Result: Result{
					ID:    hit.ID,
					Chunk: hit.Chunk,
					Model: hit.Model,
				},
			}
			fused[hit.ID] = rec
		}
		rec.LexicalRank = rank
		rec.LexicalScore = hit.Score
		rec.Score += float32(h.cfg.LexicalWeight / (k + float64(rank)))
	}

	out := make([]HybridResult, 0, len(fused))
	for _, rec := range fused {
		out = append(out, *rec)
	}

	sort.Slice(out, func(i, j int) bool {
		return isBetter(out[i].Score, out[i].ID, out[j].Score, out[j].ID)
	})

	if topK < len(out) {
		out = out[:topK]
	}
	return out, nil
}
