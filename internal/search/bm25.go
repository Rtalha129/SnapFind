package search

import (
	"context"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/Rtalha129/SnapFind/internal/chunker"
)

const (
	// DefaultBM25K1 controls term-frequency saturation (Okapi BM25 standard default).
	DefaultBM25K1 = 1.2
	// DefaultBM25B controls document-length normalization (0 = none, 1 = full).
	DefaultBM25B = 0.75
)

// BM25Config tunes Okapi BM25+ scoring parameters.
type BM25Config struct {
	K1 float64
	B  float64
}

// DefaultBM25Config returns standard Okapi BM25 defaults.
func DefaultBM25Config() BM25Config {
	return BM25Config{
		K1: DefaultBM25K1,
		B:  DefaultBM25B,
	}
}

type bm25Doc struct {
	id     uint64
	chunk  chunker.Chunk
	model  string
	length int
	terms  map[string]int
}

// BM25 is a concurrency-safe, pure-Go Okapi BM25+ inverted index.
// It uses the non-negative IDF variant log(1 + (N - df + 0.5) / (df + 0.5)).
type BM25 struct {
	mu       sync.RWMutex
	cfg      BM25Config
	docs     map[uint64]*bm25Doc
	postings map[string]map[uint64]int // term -> docID -> term frequency
	totalLen int
}

// NewBM25 constructs an empty BM25 lexical index.
func NewBM25(cfg BM25Config) *BM25 {
	if cfg.K1 <= 0 {
		cfg.K1 = DefaultBM25K1
	}
	if cfg.B < 0 || cfg.B > 1 {
		cfg.B = DefaultBM25B
	}
	return &BM25{
		cfg:      cfg,
		docs:     make(map[uint64]*bm25Doc),
		postings: make(map[string]map[uint64]int),
	}
}

// Len returns the number of indexed documents.
func (b *BM25) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.docs)
}

// Upsert indexes or replaces the document identified by id.
func (b *BM25) Upsert(id uint64, chunk chunker.Chunk, model string) {
	tokens := tokenizeLexical(chunk.Text)
	tf := make(map[string]int, len(tokens))
	for _, tok := range tokens {
		tf[tok]++
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if _, exists := b.docs[id]; exists {
		b.deleteLocked(id)
	}

	doc := &bm25Doc{
		id:     id,
		chunk:  chunk,
		model:  model,
		length: len(tokens),
		terms:  tf,
	}
	b.docs[id] = doc
	b.totalLen += doc.length

	for term, freq := range tf {
		p := b.postings[term]
		if p == nil {
			p = make(map[uint64]int)
			b.postings[term] = p
		}
		p[id] = freq
	}
}

// Delete removes the document with the given id. It returns true if the document existed.
func (b *BM25) Delete(id uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deleteLocked(id)
}

func (b *BM25) deleteLocked(id uint64) bool {
	doc, exists := b.docs[id]
	if !exists {
		return false
	}
	b.totalLen -= doc.length
	delete(b.docs, id)
	for term := range doc.terms {
		if p, ok := b.postings[term]; ok {
			delete(p, id)
			if len(p) == 0 {
				delete(b.postings, term)
			}
		}
	}
	return true
}

// Search ranks indexed chunks by BM25 score for query, returning up to topK matches
// ordered by descending score (ties broken deterministically by ascending ID).
func (b *BM25) Search(ctx context.Context, query string, topK int) ([]Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if topK <= 0 {
		return nil, nil
	}

	qTokens := tokenizeLexical(query)
	if len(qTokens) == 0 {
		return nil, nil
	}

	// Deduplicate query terms so repeated words do not double-count BM25 contributions.
	seen := make(map[string]struct{}, len(qTokens))
	uniqueTerms := make([]string, 0, len(qTokens))
	for _, tok := range qTokens {
		if _, ok := seen[tok]; !ok {
			seen[tok] = struct{}{}
			uniqueTerms = append(uniqueTerms, tok)
		}
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	numDocs := len(b.docs)
	if numDocs == 0 {
		return nil, nil
	}

	avgLen := float64(b.totalLen) / float64(numDocs)
	if avgLen == 0 {
		avgLen = 1
	}

	scores := make(map[uint64]float64)
	nF := float64(numDocs)
	k1 := b.cfg.K1
	bv := b.cfg.B

	for _, term := range uniqueTerms {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := b.postings[term]
		if len(p) == 0 {
			continue
		}
		df := float64(len(p))
		idf := math.Log(1.0 + (nF-df+0.5)/(df+0.5))

		for docID, freq := range p {
			doc := b.docs[docID]
			tf := float64(freq)
			norm := 1.0 - bv + bv*(float64(doc.length)/avgLen)
			contrib := idf * ((tf * (k1 + 1.0)) / (tf + k1*norm))
			scores[docID] += contrib
		}
	}

	if len(scores) == 0 {
		return nil, nil
	}

	results := make([]Result, 0, len(scores))
	for docID, score := range scores {
		doc := b.docs[docID]
		results = append(results, Result{
			ID:    doc.id,
			Chunk: doc.chunk,
			Model: doc.model,
			Score: float32(score),
		})
	}

	sort.Slice(results, func(i, j int) bool {
		return isBetter(results[i].Score, results[i].ID, results[j].Score, results[j].ID)
	})

	if topK < len(results) {
		results = results[:topK]
	}
	return results, nil
}

func tokenizeLexical(text string) []string {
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
