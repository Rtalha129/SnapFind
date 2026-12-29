package store

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/Rtalha129/SnapFind/internal/chunker"
)

var (
	binaryMagic = [8]byte{'S', 'N', 'A', 'P', 'I', 'N', 'D', 'X'}

	// binaryFormatVersion is incremented whenever the on-disk record layout changes.
	binaryFormatVersion uint32 = 1

	// maxSnapshotStringBytes guards LoadBinary against corrupted length prefixes causing OOM.
	maxSnapshotStringBytes uint32 = 64 << 20 // 64 MiB

	// ErrInvalidSnapshot is returned when a binary snapshot fails magic, version, or checksum checks.
	ErrInvalidSnapshot = errors.New("store: invalid or corrupted binary snapshot")
)

const binaryHeaderSize = 8 + 4 + 4 + 8 + 8 // magic + version + dim + count + nextID

// SaveBinary persists the store contents atomically to path with 0600 permissions.
// Format: 32-byte little-endian header, sequential chunk records + float32 vectors,
// and a trailing CRC-32 (IEEE) checksum over all preceding bytes.
func (s *MemoryStore) SaveBinary(path string) error {
	cleanPath := filepath.Clean(path)
	dir := filepath.Dir(cleanPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".snapfind-index-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}

	crc := crc32.NewIEEE()
	bw := bufio.NewWriterSize(tmp, 64<<10)
	mw := io.MultiWriter(bw, crc)

	s.mu.RLock()
	header := make([]byte, binaryHeaderSize)
	copy(header[0:8], binaryMagic[:])
	binary.LittleEndian.PutUint32(header[8:12], binaryFormatVersion)
	binary.LittleEndian.PutUint32(header[12:16], uint32(s.dim))
	binary.LittleEndian.PutUint64(header[16:24], uint64(len(s.records)))
	binary.LittleEndian.PutUint64(header[24:32], s.nextID)

	if _, err := mw.Write(header); err != nil {
		s.mu.RUnlock()
		_ = tmp.Close()
		return err
	}

	var buf [8]byte
	for i, rec := range s.records {
		binary.LittleEndian.PutUint64(buf[0:8], rec.ID)
		if _, err := mw.Write(buf[0:8]); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		if err := writeLPString(mw, rec.Chunk.FilePath); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		binary.LittleEndian.PutUint64(buf[0:8], uint64(rec.Chunk.Index))
		if _, err := mw.Write(buf[0:8]); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		binary.LittleEndian.PutUint64(buf[0:8], uint64(rec.Chunk.StartByte))
		if _, err := mw.Write(buf[0:8]); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		binary.LittleEndian.PutUint64(buf[0:8], uint64(rec.Chunk.EndByte))
		if _, err := mw.Write(buf[0:8]); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		binary.LittleEndian.PutUint64(buf[0:8], uint64(rec.Chunk.ModTime.UTC().UnixNano()))
		if _, err := mw.Write(buf[0:8]); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		if err := writeLPString(mw, rec.Chunk.ContentHash); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		if err := writeLPString(mw, rec.Chunk.Text); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}
		if err := writeLPString(mw, rec.Model); err != nil {
			s.mu.RUnlock()
			_ = tmp.Close()
			return err
		}

		vec := s.vectors[i*s.dim : (i+1)*s.dim]
		for _, v := range vec {
			binary.LittleEndian.PutUint32(buf[0:4], math.Float32bits(v))
			if _, err := mw.Write(buf[0:4]); err != nil {
				s.mu.RUnlock()
				_ = tmp.Close()
				return err
			}
		}
	}
	s.mu.RUnlock()

	binary.LittleEndian.PutUint32(buf[0:4], crc.Sum32())
	if _, err := bw.Write(buf[0:4]); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	if err := os.Rename(tmpName, cleanPath); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

// LoadBinary reads and verifies a snapshot written by SaveBinary into a new MemoryStore.
func LoadBinary(path string) (*MemoryStore, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() < binaryHeaderSize+4 {
		return nil, fmt.Errorf("%w: file too small (%d bytes)", ErrInvalidSnapshot, info.Size())
	}

	payloadLen := info.Size() - 4
	crc := crc32.NewIEEE()
	tr := io.TeeReader(io.LimitReader(bufio.NewReaderSize(f, 64<<10), payloadLen), crc)

	var header [binaryHeaderSize]byte
	if _, err := io.ReadFull(tr, header[:]); err != nil {
		return nil, fmt.Errorf("%w: header: %v", ErrInvalidSnapshot, err)
	}
	var magic [8]byte
	copy(magic[:], header[0:8])
	if magic != binaryMagic {
		return nil, fmt.Errorf("%w: bad magic", ErrInvalidSnapshot)
	}
	version := binary.LittleEndian.Uint32(header[8:12])
	if version != binaryFormatVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", ErrInvalidSnapshot, version)
	}
	dim := int(binary.LittleEndian.Uint32(header[12:16]))
	count := binary.LittleEndian.Uint64(header[16:24])
	nextID := binary.LittleEndian.Uint64(header[24:32])

	if dim <= 0 {
		return nil, fmt.Errorf("%w: invalid dim %d", ErrInvalidSnapshot, dim)
	}
	if nextID == 0 {
		nextID = 1
	}

	// Cap preallocation based on remaining payload size so corrupt headers cannot OOM.
	capHint := int(count)
	maxReasonable := int(payloadLen / int64(dim*4+16))
	if maxReasonable < 0 {
		maxReasonable = 0
	}
	if capHint > maxReasonable {
		return nil, fmt.Errorf("%w: record count %d exceeds payload bounds", ErrInvalidSnapshot, count)
	}

	s, err := NewMemoryStoreWithCapacity(dim, capHint)
	if err != nil {
		return nil, err
	}

	var buf [8]byte
	vecBuf := make([]byte, dim*4)
	var maxSeenID uint64

	for i := uint64(0); i < count; i++ {
		if _, err := io.ReadFull(tr, buf[0:8]); err != nil {
			return nil, fmt.Errorf("%w: record id: %v", ErrInvalidSnapshot, err)
		}
		id := binary.LittleEndian.Uint64(buf[0:8])
		if id > maxSeenID {
			maxSeenID = id
		}

		filePath, err := readLPString(tr)
		if err != nil {
			return nil, fmt.Errorf("%w: file path: %v", ErrInvalidSnapshot, err)
		}
		if _, err := io.ReadFull(tr, buf[0:8]); err != nil {
			return nil, fmt.Errorf("%w: chunk index: %v", ErrInvalidSnapshot, err)
		}
		chunkIdx := int(binary.LittleEndian.Uint64(buf[0:8]))
		if _, err := io.ReadFull(tr, buf[0:8]); err != nil {
			return nil, fmt.Errorf("%w: start byte: %v", ErrInvalidSnapshot, err)
		}
		startByte := int(binary.LittleEndian.Uint64(buf[0:8]))
		if _, err := io.ReadFull(tr, buf[0:8]); err != nil {
			return nil, fmt.Errorf("%w: end byte: %v", ErrInvalidSnapshot, err)
		}
		endByte := int(binary.LittleEndian.Uint64(buf[0:8]))
		if _, err := io.ReadFull(tr, buf[0:8]); err != nil {
			return nil, fmt.Errorf("%w: mod time: %v", ErrInvalidSnapshot, err)
		}
		modNano := int64(binary.LittleEndian.Uint64(buf[0:8]))
		contentHash, err := readLPString(tr)
		if err != nil {
			return nil, fmt.Errorf("%w: content hash: %v", ErrInvalidSnapshot, err)
		}
		text, err := readLPString(tr)
		if err != nil {
			return nil, fmt.Errorf("%w: chunk text: %v", ErrInvalidSnapshot, err)
		}
		model, err := readLPString(tr)
		if err != nil {
			return nil, fmt.Errorf("%w: model: %v", ErrInvalidSnapshot, err)
		}
		if _, err := io.ReadFull(tr, vecBuf); err != nil {
			return nil, fmt.Errorf("%w: vector: %v", ErrInvalidSnapshot, err)
		}

		idx := len(s.records)
		s.records = append(s.records, ChunkRecord{
			ID: id,
			Chunk: chunker.Chunk{
				FilePath:    filePath,
				Index:       chunkIdx,
				StartByte:   startByte,
				EndByte:     endByte,
				ModTime:     time.Unix(0, modNano).UTC(),
				ContentHash: contentHash,
				Text:        text,
			},
			Model: model,
		})
		for d := 0; d < dim; d++ {
			bits := binary.LittleEndian.Uint32(vecBuf[d*4 : d*4+4])
			s.vectors = append(s.vectors, math.Float32frombits(bits))
		}
		s.byKey[chunkKey{filePath: filePath, index: chunkIdx}] = idx
	}

	// Ensure we consume trailing bytes (if any) and compare CRC-32 checksum.
	if _, err := f.Seek(payloadLen, io.SeekStart); err != nil {
		return nil, err
	}
	var wantCRC [4]byte
	if _, err := io.ReadFull(f, wantCRC[:]); err != nil {
		return nil, fmt.Errorf("%w: missing checksum: %v", ErrInvalidSnapshot, err)
	}
	if binary.LittleEndian.Uint32(wantCRC[:]) != crc.Sum32() {
		return nil, fmt.Errorf("%w: checksum mismatch", ErrInvalidSnapshot)
	}

	if nextID <= maxSeenID {
		nextID = maxSeenID + 1
	}
	s.nextID = nextID
	return s, nil
}

func writeLPString(w io.Writer, s string) error {
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(s)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	if len(s) == 0 {
		return nil
	}
	_, err := io.WriteString(w, s)
	return err
}

func readLPString(r io.Reader) (string, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return "", err
	}
	n := binary.LittleEndian.Uint32(lenBuf[:])
	if n > maxSnapshotStringBytes {
		return "", fmt.Errorf("string length %d exceeds limit", n)
	}
	if n == 0 {
		return "", nil
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return "", err
	}
	return string(data), nil
}
