package store

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
)

func makeChunk(path string, index int, text string) chunker.Chunk {
	return chunker.Chunk{
		FilePath:    path,
		Index:       index,
		StartByte:   0,
		EndByte:     len(text),
		ModTime:     time.Unix(1700000000, 0).UTC(),
		ContentHash: fmt.Sprintf("hash-%s-%d", path, index),
		Text:        text,
	}
}

func TestMemoryStoreInvalidDim(t *testing.T) {
	if _, err := NewMemoryStore(0); !errors.Is(err, ErrInvalidDimension) {
		t.Errorf("expected ErrInvalidDimension, got %v", err)
	}
	if _, err := NewMemoryStoreWithCapacity(-4, 10); !errors.Is(err, ErrInvalidDimension) {
		t.Errorf("expected ErrInvalidDimension, got %v", err)
	}
}

func TestMemoryStoreUpsertUpdateAndCopyIsolation(t *testing.T) {
	s, err := NewMemoryStore(3)
	if err != nil {
		t.Fatalf("NewMemoryStore: %v", err)
	}

	vec := []float32{1, 2, 3}
	id1, err := s.Upsert(makeChunk("a.md", 0, "hello"), vec, "m1")
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	// Mutating caller slice must not mutate store state.
	vec[0] = 999
	rec, got, ok := s.Get(id1)
	if !ok {
		t.Fatalf("expected id %d to exist", id1)
	}
	if got[0] != 1 {
		t.Errorf("store vector mutated externally: got %v", got)
	}
	if rec.Model != "m1" {
		t.Errorf("unexpected model: %q", rec.Model)
	}

	// Upserting same (FilePath, Index) updates in place and keeps ID.
	id2, err := s.Upsert(makeChunk("a.md", 0, "updated"), []float32{4, 5, 6}, "m2")
	if err != nil {
		t.Fatalf("Upsert update: %v", err)
	}
	if id2 != id1 {
		t.Errorf("expected ID to remain %d on update, got %d", id1, id2)
	}
	if s.Len() != 1 {
		t.Errorf("expected Len=1, got %d", s.Len())
	}
	rec, got, ok = s.Get(id1)
	if !ok || rec.Chunk.Text != "updated" || rec.Model != "m2" || got[2] != 6 {
		t.Errorf("unexpected updated state: ok=%v rec=%+v vec=%v", ok, rec, got)
	}

	// Dimension mismatch rejected.
	if _, err := s.Upsert(makeChunk("b.md", 0, "bad"), []float32{1, 2}, "m1"); !errors.Is(err, ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch, got %v", err)
	}
}

func TestMemoryStoreDeleteByFileSwapRemoveIntegrity(t *testing.T) {
	s, err := NewMemoryStore(2)
	if err != nil {
		t.Fatalf("NewMemoryStore: %v", err)
	}

	if _, err := s.Upsert(makeChunk("a.md", 0, "a0"), []float32{1, 0}, "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert(makeChunk("b.md", 0, "b0"), []float32{0, 1}, "m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert(makeChunk("a.md", 1, "a1"), []float32{1, 1}, "m1"); err != nil {
		t.Fatal(err)
	}
	idC, err := s.Upsert(makeChunk("c.md", 0, "c0"), []float32{-1, 2}, "m1")
	if err != nil {
		t.Fatal(err)
	}

	if deleted := s.DeleteByFile("missing.md"); deleted != 0 {
		t.Errorf("expected 0 deleted for missing file, got %d", deleted)
	}
	if deleted := s.DeleteByFile("a.md"); deleted != 2 {
		t.Errorf("expected 2 deleted for a.md, got %d", deleted)
	}
	if s.Len() != 2 {
		t.Fatalf("expected Len=2 after delete, got %d", s.Len())
	}

	// Verify surviving records and vectors remain aligned after swap-remove.
	err = s.SearchView(func(records []ChunkRecord, vectors []float32, dim int) error {
		if len(records) != 2 || len(vectors) != 4 || dim != 2 {
			t.Fatalf("misaligned slab: records=%d vectors=%d dim=%d", len(records), len(vectors), dim)
		}
		for i, rec := range records {
			v := vectors[i*dim : (i+1)*dim]
			switch rec.Chunk.FilePath {
			case "b.md":
				if v[0] != 0 || v[1] != 1 {
					t.Errorf("b.md vector corrupted: %v", v)
				}
			case "c.md":
				if rec.ID != idC || v[0] != -1 || v[1] != 2 {
					t.Errorf("c.md record/vector corrupted: rec=%+v vec=%v", rec, v)
				}
			default:
				t.Errorf("unexpected surviving file: %s", rec.Chunk.FilePath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("SearchView error: %v", err)
	}

	// Re-inserting deleted key should work cleanly with a fresh ID.
	newID, err := s.Upsert(makeChunk("a.md", 0, "reborn"), []float32{3, 4}, "m1")
	if err != nil {
		t.Fatalf("re-insert failed: %v", err)
	}
	if newID == 0 || s.Len() != 3 {
		t.Errorf("unexpected state after re-insert: id=%d len=%d", newID, s.Len())
	}
}

func TestMemoryStoreConcurrentAccess(t *testing.T) {
	s, err := NewMemoryStore(4)
	if err != nil {
		t.Fatalf("NewMemoryStore: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				path := fmt.Sprintf("file-%d.md", worker)
				_, err := s.Upsert(makeChunk(path, i, "content"), []float32{float32(worker), float32(i), 1, 0}, "m1")
				if err != nil {
					t.Errorf("Upsert error: %v", err)
				}
				_ = s.SearchView(func(records []ChunkRecord, vectors []float32, dim int) error {
					if len(vectors) != len(records)*dim {
						t.Errorf("slab invariant broken: %d != %d*%d", len(vectors), len(records), dim)
					}
					return nil
				})
			}
		}(g)
	}
	wg.Wait()

	if s.Len() != 200 {
		t.Errorf("expected 200 records, got %d", s.Len())
	}
}
