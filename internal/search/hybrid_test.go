package search

import (
	"context"
	"math"
	"testing"

	"github.com/Rtalha129/SnapFind/internal/embedder"
	"github.com/Rtalha129/SnapFind/internal/store"
)

func TestHybridFusionCombinesSignals(t *testing.T) {
	emb, err := embedder.NewHashEmbedder(embedder.DefaultHashDim)
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.NewMemoryStore(emb.Dim())
	if err != nil {
		t.Fatal(err)
	}
	bm := NewBM25(DefaultBM25Config())

	docs := []struct {
		path string
		text string
	}{
		{"exact_hybrid.md", "macOS HNSW BM25 hybrid semantic search engine written in Go"},
		{"vec_heavy.md", "offline local macOS search notes indexing documents"},
		{"unrelated.md", "chocolate chip cookie baking instructions oven 350F"},
	}

	ctx := context.Background()
	for _, d := range docs {
		vec, err := emb.Embed(ctx, d.text)
		if err != nil {
			t.Fatal(err)
		}
		chunk := testChunk(d.path, 0, d.text)
		id, err := s.Upsert(chunk, vec, emb.Name())
		if err != nil {
			t.Fatal(err)
		}
		bm.Upsert(id, chunk, emb.Name())
	}

	hybrid := NewHybrid(emb, NewBruteForce(s), bm, DefaultHybridConfig())
	results, err := hybrid.Search(ctx, "HNSW hybrid search macOS", 3)
	if err != nil {
		t.Fatalf("Hybrid.Search failed: %v", err)
	}
	if len(results) == 0 {
		t.Fatalf("expected non-empty hybrid results")
	}

	top := results[0]
	if top.Chunk.FilePath != "exact_hybrid.md" {
		t.Errorf("expected exact_hybrid.md first, got %s (%+v)", top.Chunk.FilePath, top)
	}
	if top.VectorRank != 1 || top.LexicalRank != 1 {
		t.Errorf("expected top hit rank (1,1), got (%d,%d)", top.VectorRank, top.LexicalRank)
	}

	// Verify exact RRF score formula: 1/(60+1) + 1/(60+1).
	wantScore := float32(2.0 / 61.0)
	if math.Abs(float64(top.Score-wantScore)) > 1e-6 {
		t.Errorf("expected RRF score %f, got %f", wantScore, top.Score)
	}
}

func TestHybridWithHNSWAndEdgeCases(t *testing.T) {
	emb, err := embedder.NewHashEmbedder(128)
	if err != nil {
		t.Fatal(err)
	}
	hnsw, err := NewHNSW(DefaultHNSWConfig(emb.Dim()))
	if err != nil {
		t.Fatal(err)
	}
	bm := NewBM25(DefaultBM25Config())

	ctx := context.Background()
	chunk := testChunk("daemon.md", 0, "Unix domain socket IPC for macOS daemon")
	vec, err := emb.Embed(ctx, chunk.Text)
	if err != nil {
		t.Fatal(err)
	}
	if err := hnsw.Upsert(1, chunk, emb.Name(), vec); err != nil {
		t.Fatal(err)
	}
	bm.Upsert(1, chunk, emb.Name())

	hybrid := NewHybrid(emb, hnsw, bm, DefaultHybridConfig())

	// Non-positive topK.
	if res, err := hybrid.Search(ctx, "socket", 0); err != nil || len(res) != 0 {
		t.Errorf("expected empty result for topK=0, got len=%d err=%v", len(res), err)
	}

	// Normal hit via HNSW + BM25.
	res, err := hybrid.Search(ctx, "Unix socket daemon", 5)
	if err != nil || len(res) != 1 || res[0].ID != 1 {
		t.Fatalf("expected hit id=1, got %+v err=%v", res, err)
	}

	// Context cancellation.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hybrid.Search(cctx, "socket", 5); err == nil {
		t.Errorf("expected context cancellation error")
	}

	// Missing retrievers.
	emptyHybrid := NewHybrid(nil, nil, nil, HybridConfig{})
	if res, err := emptyHybrid.Search(ctx, "socket", 5); err != nil || len(res) != 0 {
		t.Errorf("expected empty result when no retrievers wired, got len=%d err=%v", len(res), err)
	}
}
