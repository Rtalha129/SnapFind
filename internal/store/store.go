package store

import (
	"errors"
	"sync"

	"github.com/Rtalha129/SnapFind/internal/chunker"
)

var (
	// ErrInvalidDimension is returned when constructing a store with a non-positive vector dimension.
	ErrInvalidDimension = errors.New("store: dimension must be greater than zero")
	// ErrDimensionMismatch is returned when upserting a vector whose length does not match the store dimension.
	ErrDimensionMismatch = errors.New("store: embedding dimension does not match store")
)

// ChunkRecord holds chunk provenance metadata and model identifier.
// Embedding vectors live separately in a contiguous flat float32 slab to reduce GC pointer pressure
// and improve cache locality during brute-force scans.
type ChunkRecord struct {
	ID    uint64
	Chunk chunker.Chunk
	Model string
}

type chunkKey struct {
	filePath string
	index    int
}

// RecordStore defines the minimal Slice 2 persistence/lookup contract shared by search implementations.
// On-disk persistence (SQLite vs. custom binary store) will be added behind this boundary per D-005.
type RecordStore interface {
	Dim() int
	Len() int
	Upsert(chunk chunker.Chunk, embedding []float32, model string) (uint64, error)
	DeleteByFile(filePath string) int
	SearchView(fn func(records []ChunkRecord, vectors []float32, dim int) error) error
}

// MemoryStore is a concurrency-safe in-memory store backed by a contiguous flat float32 vector matrix.
type MemoryStore struct {
	mu      sync.RWMutex
	dim     int
	nextID  uint64
	records []ChunkRecord
	vectors []float32 // flat row-major matrix: len == len(records)*dim
	byKey   map[chunkKey]int
}

// NewMemoryStore creates an empty MemoryStore for fixed-dimension float32 embeddings.
func NewMemoryStore(dim int) (*MemoryStore, error) {
	if dim <= 0 {
		return nil, ErrInvalidDimension
	}
	return &MemoryStore{
		dim:    dim,
		nextID: 1,
		byKey:  make(map[chunkKey]int),
	}, nil
}

// NewMemoryStoreWithCapacity preallocates record and vector slabs to reduce reallocations during bulk indexing.
func NewMemoryStoreWithCapacity(dim, capacity int) (*MemoryStore, error) {
	if dim <= 0 {
		return nil, ErrInvalidDimension
	}
	if capacity < 0 {
		capacity = 0
	}
	return &MemoryStore{
		dim:     dim,
		nextID:  1,
		records: make([]ChunkRecord, 0, capacity),
		vectors: make([]float32, 0, capacity*dim),
		byKey:   make(map[chunkKey]int, capacity),
	}, nil
}

// Dim returns the fixed embedding vector dimensionality.
func (s *MemoryStore) Dim() int {
	return s.dim
}

// Len returns the number of stored chunks.
func (s *MemoryStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.records)
}

// Upsert inserts or replaces a chunk keyed by (FilePath, Index) and copies its embedding vector.
func (s *MemoryStore) Upsert(chunk chunker.Chunk, embedding []float32, model string) (uint64, error) {
	if len(embedding) != s.dim {
		return 0, ErrDimensionMismatch
	}

	key := chunkKey{filePath: chunk.FilePath, index: chunk.Index}

	s.mu.Lock()
	defer s.mu.Unlock()

	if idx, exists := s.byKey[key]; exists {
		s.records[idx].Chunk = chunk
		s.records[idx].Model = model
		copy(s.vectors[idx*s.dim:(idx+1)*s.dim], embedding)
		return s.records[idx].ID, nil
	}

	id := s.nextID
	s.nextID++

	idx := len(s.records)
	s.records = append(s.records, ChunkRecord{
		ID:    id,
		Chunk: chunk,
		Model: model,
	})
	s.vectors = append(s.vectors, embedding...)
	s.byKey[key] = idx
	return id, nil
}

// Get returns a copy of the record and embedding for id, or false if not found.
func (s *MemoryStore) Get(id uint64) (ChunkRecord, []float32, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	for i, rec := range s.records {
		if rec.ID == id {
			vec := make([]float32, s.dim)
			copy(vec, s.vectors[i*s.dim:(i+1)*s.dim])
			return rec, vec, true
		}
	}
	return ChunkRecord{}, nil, false
}

// DeleteByFile removes all chunks belonging to filePath using O(1) swap-remove
// and returns the number of deleted records.
func (s *MemoryStore) DeleteByFile(filePath string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	deleted := 0
	// Iterate backward so swap-remove only moves already-visited elements into i.
	for i := len(s.records) - 1; i >= 0; i-- {
		if s.records[i].Chunk.FilePath != filePath {
			continue
		}
		s.removeAtLocked(i)
		deleted++
	}
	return deleted
}

func (s *MemoryStore) removeAtLocked(idx int) {
	last := len(s.records) - 1
	removedKey := chunkKey{
		filePath: s.records[idx].Chunk.FilePath,
		index:    s.records[idx].Chunk.Index,
	}
	delete(s.byKey, removedKey)

	if idx != last {
		s.records[idx] = s.records[last]
		copy(s.vectors[idx*s.dim:(idx+1)*s.dim], s.vectors[last*s.dim:(last+1)*s.dim])
		movedKey := chunkKey{
			filePath: s.records[idx].Chunk.FilePath,
			index:    s.records[idx].Chunk.Index,
		}
		s.byKey[movedKey] = idx
	}

	// Clear reference-bearing struct slot so GC can reclaim deleted chunk text/paths.
	s.records[last] = ChunkRecord{}
	s.records = s.records[:last]
	s.vectors = s.vectors[:last*s.dim]
}

// SearchView grants zero-copy read-locked access to the contiguous record slice and vector slab.
// Callers must not retain or mutate the provided slices after fn returns.
func (s *MemoryStore) SearchView(fn func(records []ChunkRecord, vectors []float32, dim int) error) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fn(s.records, s.vectors, s.dim)
}
