package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
)

func TestBinarySnapshotRoundTrip(t *testing.T) {
	s, err := NewMemoryStore(4)
	if err != nil {
		t.Fatal(err)
	}

	ts := time.Date(2026, 12, 29, 1, 0, 0, 123456000, time.UTC)
	c1 := chunker.Chunk{
		FilePath:    "notes/hello.md",
		Index:       0,
		StartByte:   0,
		EndByte:     21,
		ModTime:     ts,
		ContentHash: "abc123",
		Text:        "hello offline world!",
	}
	c2 := chunker.Chunk{
		FilePath:    "notes/utf8.txt",
		Index:       1,
		StartByte:   10,
		EndByte:     35,
		ModTime:     ts.Add(time.Minute),
		ContentHash: "def456",
		Text:        "日本語と🔍テスト",
	}

	id1, err := s.Upsert(c1, []float32{0.5, -0.5, 0.25, 0.75}, "hash-v1")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := s.Upsert(c2, []float32{0, 1, 0, -1}, "hash-v1")
	if err != nil {
		t.Fatal(err)
	}

	snapPath := filepath.Join(t.TempDir(), "sub", "index.bin")
	if err := s.SaveBinary(snapPath); err != nil {
		t.Fatalf("SaveBinary failed: %v", err)
	}

	info, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("expected 0600 permissions for privacy, got %o", perm)
	}

	loaded, err := LoadBinary(snapPath)
	if err != nil {
		t.Fatalf("LoadBinary failed: %v", err)
	}
	if loaded.Dim() != 4 || loaded.Len() != 2 {
		t.Fatalf("unexpected loaded dimensions/len: dim=%d len=%d", loaded.Dim(), loaded.Len())
	}

	rec1, vec1, ok := loaded.Get(id1)
	if !ok || rec1.Chunk.Text != c1.Text || rec1.Model != "hash-v1" || !rec1.Chunk.ModTime.Equal(ts) {
		t.Errorf("record 1 mismatch: ok=%v rec=%+v", ok, rec1)
	}
	if vec1[0] != 0.5 || vec1[1] != -0.5 || vec1[2] != 0.25 || vec1[3] != 0.75 {
		t.Errorf("vector 1 mismatch: %v", vec1)
	}

	rec2, vec2, ok := loaded.Get(id2)
	if !ok || rec2.Chunk.Text != c2.Text || rec2.Chunk.Index != 1 || rec2.Chunk.StartByte != 10 {
		t.Errorf("record 2 mismatch: ok=%v rec=%+v", ok, rec2)
	}
	if vec2[1] != 1 || vec2[3] != -1 {
		t.Errorf("vector 2 mismatch: %v", vec2)
	}

	// Next inserted ID must strictly exceed previously loaded IDs.
	id3, err := loaded.Upsert(makeChunk("new.md", 0, "new"), []float32{1, 0, 0, 0}, "hash-v1")
	if err != nil {
		t.Fatal(err)
	}
	if id3 <= id2 {
		t.Errorf("expected id3 (%d) > id2 (%d)", id3, id2)
	}
}

func TestBinarySnapshotEmptyRoundTrip(t *testing.T) {
	s, err := NewMemoryStore(8)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "empty.bin")
	if err := s.SaveBinary(path); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadBinary(path)
	if err != nil {
		t.Fatalf("LoadBinary empty failed: %v", err)
	}
	if loaded.Dim() != 8 || loaded.Len() != 0 {
		t.Fatalf("unexpected empty store: dim=%d len=%d", loaded.Dim(), loaded.Len())
	}
}

func TestBinarySnapshotDetectsCorruption(t *testing.T) {
	s, err := NewMemoryStore(2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upsert(makeChunk("a.md", 0, "integrity"), []float32{1, 0}, "m"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "corrupt.bin")
	if err := s.SaveBinary(path); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Flip a byte inside payload.
	data[len(data)/2] ^= 0xFF
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBinary(path); !errors.Is(err, ErrInvalidSnapshot) {
		t.Errorf("expected ErrInvalidSnapshot for bit-flipped payload, got %v", err)
	}

	// Truncated file.
	if err := os.WriteFile(path, data[:10], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBinary(path); !errors.Is(err, ErrInvalidSnapshot) {
		t.Errorf("expected ErrInvalidSnapshot for truncated file, got %v", err)
	}

	// Bad magic.
	badMagic := make([]byte, binaryHeaderSize+4)
	copy(badMagic[:8], "BADMAGIC")
	if err := os.WriteFile(path, badMagic, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBinary(path); !errors.Is(err, ErrInvalidSnapshot) {
		t.Errorf("expected ErrInvalidSnapshot for bad magic, got %v", err)
	}
}
