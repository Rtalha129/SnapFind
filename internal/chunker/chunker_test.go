package chunker

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestChunkBytesEmptyAndWhitespace(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	cfg := DefaultConfig()

	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"zero_len", []byte{}},
		{"spaces_and_newlines", []byte("   \t\n\r\n  ")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chunks, err := ChunkBytes("empty.txt", ts, tc.data, cfg)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(chunks) != 0 {
				t.Fatalf("expected 0 chunks, got %d", len(chunks))
			}
		})
	}
}

func TestChunkBytesSingleWindow(t *testing.T) {
	ts := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	content := []byte("SnapFind keeps every indexed file on your Mac.")
	chunks, err := ChunkBytes("notes.md", ts, content, DefaultConfig())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(chunks) != 1 {
		t.Fatalf("expected 1 chunk, got %d", len(chunks))
	}

	c := chunks[0]
	if c.FilePath != "notes.md" || c.Index != 0 {
		t.Errorf("unexpected provenance: %+v", c)
	}
	if c.StartByte != 0 || c.EndByte != len(content) {
		t.Errorf("expected offsets [0,%d], got [%d,%d]", len(content), c.StartByte, c.EndByte)
	}
	if c.Text != string(content) {
		t.Errorf("unexpected text: %q", c.Text)
	}
	if !c.ModTime.Equal(ts) {
		t.Errorf("expected ModTime %v, got %v", ts, c.ModTime)
	}

	want := sha256.Sum256(content)
	if c.ContentHash != hex.EncodeToString(want[:]) {
		t.Errorf("unexpected ContentHash: got %s", c.ContentHash)
	}
}

func TestChunkBytesOverlapAndOffsetInvariant(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	content := []byte(strings.Repeat("alpha ", 120))
	cfg := Config{ChunkSize: 100, Overlap: 20}

	chunks, err := ChunkBytes("alpha.txt", ts, content, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(chunks) < 2 {
		t.Fatalf("expected multiple overlapping chunks, got %d", len(chunks))
	}

	for i, c := range chunks {
		if c.Index != i {
			t.Errorf("chunk %d has Index=%d", i, c.Index)
		}
		if got := string(content[c.StartByte:c.EndByte]); got != c.Text {
			t.Errorf("chunk %d offset mismatch: slice=%q text=%q", i, got, c.Text)
		}
		if i > 0 && c.StartByte >= chunks[i-1].EndByte {
			t.Errorf("expected overlap between chunk %d (end=%d) and %d (start=%d)",
				i-1, chunks[i-1].EndByte, i, c.StartByte)
		}
		sum := sha256.Sum256(content[c.StartByte:c.EndByte])
		if c.ContentHash != hex.EncodeToString(sum[:]) {
			t.Errorf("chunk %d hash mismatch", i)
		}
	}

	if chunks[len(chunks)-1].EndByte != len(content) {
		t.Errorf("expected last chunk to reach end %d, got %d", len(content), chunks[len(chunks)-1].EndByte)
	}
}

func TestChunkBytesMultiByteUTF8Safety(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	// Mix 4-byte emoji, 3-byte CJK, and 2-byte accented characters.
	content := []byte(strings.Repeat("🔍日本語café ", 40))

	for _, cfg := range []Config{
		{ChunkSize: 17, Overlap: 5},
		{ChunkSize: 5, Overlap: 4}, // smaller/tight window with 4-byte emoji
		{ChunkSize: 3, Overlap: 0}, // smaller than a single 4-byte rune
	} {
		chunks, err := ChunkBytes("utf8.md", ts, content, cfg)
		if err != nil {
			t.Fatalf("cfg %+v failed: %v", cfg, err)
		}
		if len(chunks) == 0 {
			t.Fatalf("cfg %+v produced 0 chunks", cfg)
		}
		for i, c := range chunks {
			if !utf8.ValidString(c.Text) {
				t.Errorf("cfg %+v chunk %d split UTF-8 rune: %q", cfg, i, c.Text)
			}
			if string(content[c.StartByte:c.EndByte]) != c.Text {
				t.Errorf("cfg %+v chunk %d offset mismatch", cfg, i)
			}
			if i > 0 && c.StartByte <= chunks[i-1].StartByte {
				t.Errorf("cfg %+v did not advance forward: prev=%d cur=%d", cfg, chunks[i-1].StartByte, c.StartByte)
			}
		}
	}
}

func TestChunkBytesInvalidConfig(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	data := []byte("hello world")

	for _, cfg := range []Config{
		{ChunkSize: 0, Overlap: 0},
		{ChunkSize: -10, Overlap: 0},
		{ChunkSize: 10, Overlap: -1},
		{ChunkSize: 10, Overlap: 10},
		{ChunkSize: 10, Overlap: 12},
	} {
		if _, err := ChunkBytes("bad.txt", ts, data, cfg); err == nil {
			t.Errorf("expected error for invalid cfg %+v", cfg)
		}
	}
}
