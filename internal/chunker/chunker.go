package chunker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"
	"unicode/utf8"
)

const (
	// DefaultChunkSize is the default target window size in bytes.
	DefaultChunkSize = 1000
	// DefaultOverlap is the default overlap between consecutive chunks in bytes.
	DefaultOverlap = 200
)

// Config controls overlapping text windowing parameters.
type Config struct {
	ChunkSize int
	Overlap   int
}

// DefaultConfig returns the Slice 1 chunking defaults.
func DefaultConfig() Config {
	return Config{
		ChunkSize: DefaultChunkSize,
		Overlap:   DefaultOverlap,
	}
}

// Validate checks that chunking parameters are well-formed and guarantee forward progress.
func (c Config) Validate() error {
	if c.ChunkSize <= 0 {
		return errors.New("chunker: chunk size must be greater than zero")
	}
	if c.Overlap < 0 {
		return errors.New("chunker: overlap must be non-negative")
	}
	if c.Overlap >= c.ChunkSize {
		return errors.New("chunker: overlap must be smaller than chunk size")
	}
	return nil
}

// Chunk represents a single overlapping window extracted from a source file.
// StartByte and EndByte are exact byte offsets into the original source content.
type Chunk struct {
	FilePath    string
	Index       int
	StartByte   int
	EndByte     int
	ModTime     time.Time
	ContentHash string
	Text        string
}

// ChunkBytes splits data into overlapping UTF-8-safe chunks with exact byte offsets
// and deterministic SHA-256 content hashes. Empty and whitespace-only inputs yield nil, nil.
func ChunkBytes(filePath string, modTime time.Time, data []byte, cfg Config) ([]Chunk, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	if len(data) == 0 || len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}

	n := len(data)
	modUTC := modTime.UTC()
	var chunks []Chunk

	start := 0
	idx := 0

	for start < n {
		end := start + cfg.ChunkSize
		if end >= n {
			end = n
		} else {
			end = snapBackToRuneStart(data, start, end)
			end = snapBackToWhitespace(data, start, end)
			// Guarantee at least one rune per window when ChunkSize is smaller than a multi-byte rune.
			if end <= start {
				_, size := utf8.DecodeRune(data[start:])
				end = start + size
			}
		}

		slice := data[start:end]
		if len(bytes.TrimSpace(slice)) > 0 {
			sum := sha256.Sum256(slice)
			chunks = append(chunks, Chunk{
				FilePath:    filePath,
				Index:       idx,
				StartByte:   start,
				EndByte:     end,
				ModTime:     modUTC,
				ContentHash: hex.EncodeToString(sum[:]),
				Text:        string(slice),
			})
			idx++
		}

		if end >= n {
			break
		}

		nextStart := end - cfg.Overlap
		if nextStart <= start {
			nextStart = start + 1
		}
		nextStart = snapForwardToRuneStart(data, nextStart, end)
		if nextStart <= start {
			_, size := utf8.DecodeRune(data[start:])
			nextStart = start + size
		}
		start = nextStart
	}

	return chunks, nil
}

// snapBackToRuneStart moves pos backward (at most utf8.UTFMax-1 bytes) so it never splits a UTF-8 rune.
func snapBackToRuneStart(data []byte, minPos, pos int) int {
	if pos <= minPos || pos >= len(data) {
		return pos
	}
	limit := utf8.UTFMax - 1
	if pos-minPos < limit {
		limit = pos - minPos
	}
	for i := 0; i <= limit; i++ {
		if utf8.RuneStart(data[pos-i]) {
			return pos - i
		}
	}
	return pos
}

// snapForwardToRuneStart moves pos forward (at most utf8.UTFMax-1 bytes) to the next UTF-8 rune start.
func snapForwardToRuneStart(data []byte, pos, maxPos int) int {
	if pos >= maxPos || pos >= len(data) {
		return maxPos
	}
	limit := utf8.UTFMax - 1
	if maxPos-pos < limit {
		limit = maxPos - pos
	}
	for i := 0; i <= limit; i++ {
		if utf8.RuneStart(data[pos+i]) {
			return pos + i
		}
	}
	return maxPos
}

// snapBackToWhitespace trims end back to an ASCII whitespace boundary within the final 15%
// of the window to avoid cutting words in half when a natural break is nearby.
func snapBackToWhitespace(data []byte, start, end int) int {
	windowLen := end - start
	if windowLen < 20 {
		return end
	}
	floor := start + (windowLen*85)/100
	for i := end - 1; i >= floor; i-- {
		switch data[i] {
		case ' ', '\n', '\r', '\t':
			if i > start {
				return i
			}
		}
	}
	return end
}
