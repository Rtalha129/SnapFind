package search

import (
	"context"
	"testing"
)

func TestBM25RankingAndIDF(t *testing.T) {
	idx := NewBM25(DefaultBM25Config())

	idx.Upsert(1, testChunk("a.md", 0, "macOS search search notes"), "m")
	idx.Upsert(2, testChunk("b.md", 0, "macOS HNSW approximate nearest neighbor search"), "m")
	idx.Upsert(3, testChunk("c.md", 0, "macOS pasta cooking recipe"), "m")

	if idx.Len() != 3 {
		t.Fatalf("expected Len=3, got %d", idx.Len())
	}

	// Doc 2 matches all 3 terms (including rare "HNSW"), doc 1 matches 2 terms, doc 3 matches only "macOS".
	res, err := idx.Search(context.Background(), "macOS search HNSW", 3)
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if len(res) != 3 {
		t.Fatalf("expected 3 results, got %d", len(res))
	}
	if res[0].ID != 2 || res[1].ID != 1 || res[2].ID != 3 {
		t.Errorf("expected ranking [2, 1, 3], got [%d, %d, %d] (%+v)", res[0].ID, res[1].ID, res[2].ID, res)
	}
	if res[0].Score <= res[1].Score || res[1].Score <= res[2].Score {
		t.Errorf("expected strictly descending scores, got %+v", res)
	}
}

func TestBM25UpsertDeleteAndEdgeCases(t *testing.T) {
	idx := NewBM25(DefaultBM25Config())
	ctx := context.Background()

	// Empty index & empty queries.
	if res, err := idx.Search(ctx, "hello", 5); err != nil || len(res) != 0 {
		t.Fatalf("expected empty result on empty index, got len=%d err=%v", len(res), err)
	}

	idx.Upsert(1, testChunk("a.md", 0, "alpha beta"), "m")
	idx.Upsert(2, testChunk("b.md", 0, "beta gamma"), "m")

	// Empty / punctuation / non-positive topK.
	for _, q := range []string{"", "   ", "!!!"} {
		if res, err := idx.Search(ctx, q, 5); err != nil || len(res) != 0 {
			t.Errorf("query %q: expected empty result, got len=%d err=%v", q, len(res), err)
		}
	}
	if res, err := idx.Search(ctx, "beta", 0); err != nil || len(res) != 0 {
		t.Errorf("topK=0: expected empty result, got len=%d err=%v", len(res), err)
	}

	// Replace doc 1 removing "alpha".
	idx.Upsert(1, testChunk("a.md", 0, "delta epsilon"), "m")
	if res, err := idx.Search(ctx, "alpha", 5); err != nil || len(res) != 0 {
		t.Errorf("expected stale term 'alpha' removed on upsert, got %+v err=%v", res, err)
	}

	// Delete doc 2.
	if !idx.Delete(2) {
		t.Errorf("expected Delete(2)=true")
	}
	if idx.Delete(2) {
		t.Errorf("expected second Delete(2)=false")
	}
	if idx.Len() != 1 {
		t.Errorf("expected Len=1, got %d", idx.Len())
	}
	if res, err := idx.Search(ctx, "gamma", 5); err != nil || len(res) != 0 {
		t.Errorf("expected deleted doc 2 excluded, got %+v err=%v", res, err)
	}

	// Deterministic tie-breaking (ascending ID).
	idx.Upsert(10, testChunk("t10.md", 0, "unique keyword"), "m")
	idx.Upsert(5, testChunk("t5.md", 0, "unique keyword"), "m")
	ties, err := idx.Search(ctx, "unique", 2)
	if err != nil || len(ties) != 2 {
		t.Fatalf("expected 2 tie results, got len=%d err=%v", len(ties), err)
	}
	if ties[0].ID != 5 || ties[1].ID != 10 {
		t.Errorf("expected ascending ID tie-break [5, 10], got [%d, %d]", ties[0].ID, ties[1].ID)
	}

	// Context cancellation.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := idx.Search(cctx, "unique", 2); err == nil {
		t.Errorf("expected context cancellation error")
	}
}

func TestBM25RepeatedQueryTermDoesNotDoubleCount(t *testing.T) {
	idx := NewBM25(DefaultBM25Config())
	idx.Upsert(1, testChunk("a.md", 0, "snapfind local indexer"), "m")

	single, err := idx.Search(context.Background(), "snapfind", 1)
	if err != nil || len(single) != 1 {
		t.Fatalf("single query failed: %+v %v", single, err)
	}
	repeated, err := idx.Search(context.Background(), "snapfind snapfind snapfind", 1)
	if err != nil || len(repeated) != 1 {
		t.Fatalf("repeated query failed: %+v %v", repeated, err)
	}
	if single[0].Score != repeated[0].Score {
		t.Errorf("expected repeated query terms deduplicated: %f != %f", single[0].Score, repeated[0].Score)
	}
}
