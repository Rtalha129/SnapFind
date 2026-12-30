package crawler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultMaxFileSize caps individual file reads at 10 MiB to keep peak RAM bounded.
	DefaultMaxFileSize int64 = 10 << 20
	// DefaultBinarySniffBytes is the number of leading bytes inspected to detect binary files.
	DefaultBinarySniffBytes = 512
)

// Options configures recursive traversal and file filtering behavior.
type Options struct {
	AllowedExtensions map[string]struct{}
	IgnoredDirs       map[string]struct{}
	IgnoreHidden      bool
	MaxFileSize               int64
	BinarySniffBytes          int
	SkipBinarySniffExtensions map[string]struct{}
}

// DefaultOptions returns conservative Slice 1 crawl defaults for markdown and plain text files.
func DefaultOptions() Options {
	return Options{
		AllowedExtensions: map[string]struct{}{
			".md":  {},
			".txt": {},
		},
		IgnoredDirs: map[string]struct{}{
			".git":         {},
			"node_modules": {},
			".hg":          {},
			".svn":         {},
			"__pycache__":  {},
			".Trash":       {},
		},
		IgnoreHidden:     true,
		MaxFileSize:      DefaultMaxFileSize,
		BinarySniffBytes: DefaultBinarySniffBytes,
	}
}

// DefaultOptionsWithPDF extends DefaultOptions to also discover .pdf files,
// deferring format validation to the PDF extractor instead of generic text sniffing.
func DefaultOptionsWithPDF() Options {
	opts := DefaultOptions()
	opts.AllowedExtensions[".pdf"] = struct{}{}
	opts.SkipBinarySniffExtensions = map[string]struct{}{
		".pdf": {},
	}
	return opts
}

// DefaultOptionsWithDocs extends DefaultOptions to discover .md, .txt, .pdf, and .docx files.
func DefaultOptionsWithDocs() Options {
	opts := DefaultOptionsWithPDF()
	opts.AllowedExtensions[".docx"] = struct{}{}
	opts.SkipBinarySniffExtensions[".docx"] = struct{}{}
	return opts
}

// FileEntry describes a single eligible file discovered during crawling.
type FileEntry struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// Stats captures counts emitted during a crawl run.
type Stats struct {
	FilesScanned          int
	FilesMatched          int
	DirsSkipped           int
	FilesSkippedIgnored   int
	FilesSkippedBinary    int
	FilesSkippedOversized int
	FilesSkippedEmpty     int
	FilesErrored          int
}

// WalkFunc receives each eligible file discovered by Walk.
type WalkFunc func(entry FileEntry) error

// Walk traverses root recursively and invokes fn for each eligible text file.
// Symlinks are skipped by default to avoid cycles and escaping root.
func Walk(ctx context.Context, root string, opts Options, fn WalkFunc) (Stats, error) {
	var stats Stats
	if err := ctx.Err(); err != nil {
		return stats, err
	}

	opts = normalizeOptions(opts)

	cleanRoot := filepath.Clean(root)
	rootInfo, err := os.Stat(cleanRoot)
	if err != nil {
		return stats, err
	}
	if !rootInfo.IsDir() {
		return stats, errors.New("crawler: root path is not a directory")
	}

	err = filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}

		if walkErr != nil {
			if path == cleanRoot {
				return walkErr
			}
			stats.FilesErrored++
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		// Never skip the root directory itself, even if its name starts with a dot.
		if path == cleanRoot {
			return nil
		}

		name := d.Name()

		// Skip symlinks to prevent directory loops and traversal outside root.
		if d.Type()&fs.ModeSymlink != 0 {
			stats.FilesSkippedIgnored++
			return nil
		}

		if d.IsDir() {
			if isIgnoredDir(name, opts) {
				stats.DirsSkipped++
				return fs.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
			stats.FilesSkippedIgnored++
			return nil
		}

		stats.FilesScanned++

		if opts.IgnoreHidden && isHiddenName(name) {
			stats.FilesSkippedIgnored++
			return nil
		}

		ext := strings.ToLower(filepath.Ext(name))
		if _, ok := opts.AllowedExtensions[ext]; !ok {
			stats.FilesSkippedIgnored++
			return nil
		}

		info, infoErr := d.Info()
		if infoErr != nil {
			stats.FilesErrored++
			return nil
		}

		if info.Size() == 0 {
			stats.FilesSkippedEmpty++
			return nil
		}

		if opts.MaxFileSize > 0 && info.Size() > opts.MaxFileSize {
			stats.FilesSkippedOversized++
			return nil
		}

		if _, skipSniff := opts.SkipBinarySniffExtensions[ext]; !skipSniff {
			binary, sniffErr := IsBinaryFile(path, opts.BinarySniffBytes)
			if sniffErr != nil {
				stats.FilesErrored++
				return nil
			}
			if binary {
				stats.FilesSkippedBinary++
				return nil
			}
		}

		stats.FilesMatched++
		if fn != nil {
			entry := FileEntry{
				Path:    path,
				Size:    info.Size(),
				ModTime: info.ModTime().UTC(),
			}
			if cbErr := fn(entry); cbErr != nil {
				return cbErr
			}
		}
		return nil
	})

	return stats, err
}

// Crawl traverses root and returns all eligible FileEntry records along with crawl Stats.
func Crawl(ctx context.Context, root string, opts Options) ([]FileEntry, Stats, error) {
	var entries []FileEntry
	stats, err := Walk(ctx, root, opts, func(entry FileEntry) error {
		entries = append(entries, entry)
		return nil
	})
	return entries, stats, err
}

// IsBinaryFile reads up to sniffBytes from path and reports whether it appears to be binary.
func IsBinaryFile(path string, sniffBytes int) (bool, error) {
	if sniffBytes <= 0 {
		sniffBytes = DefaultBinarySniffBytes
	}

	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	buf := make([]byte, sniffBytes)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}

	return IsBinary(buf[:n]), nil
}

// IsBinary reports whether sample appears to contain binary (non-text UTF-8) data.
func IsBinary(sample []byte) bool {
	if len(sample) == 0 {
		return false
	}

	// Null bytes are a strong indicator of binary content.
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}

	trimmed := trimIncompleteUTF8Tail(sample)
	if !utf8.Valid(trimmed) {
		return true
	}

	var controlCount int
	for _, b := range trimmed {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != '\f' && b != '\v' {
			controlCount++
		}
	}

	return float64(controlCount)/float64(len(trimmed)) > 0.10
}

func normalizeOptions(opts Options) Options {
	defaults := DefaultOptions()
	if opts.AllowedExtensions == nil {
		opts.AllowedExtensions = defaults.AllowedExtensions
	}
	if opts.IgnoredDirs == nil {
		opts.IgnoredDirs = defaults.IgnoredDirs
	}
	if opts.MaxFileSize <= 0 {
		opts.MaxFileSize = defaults.MaxFileSize
	}
	if opts.BinarySniffBytes <= 0 {
		opts.BinarySniffBytes = defaults.BinarySniffBytes
	}
	return opts
}

func isIgnoredDir(name string, opts Options) bool {
	if _, ok := opts.IgnoredDirs[name]; ok {
		return true
	}
	return opts.IgnoreHidden && isHiddenName(name)
}

func isHiddenName(name string) bool {
	return len(name) > 0 && name[0] == '.'
}

// trimIncompleteUTF8Tail trims up to 3 trailing bytes belonging to a UTF-8 rune
// truncated by a fixed-size sniff buffer so valid multi-byte text is not flagged binary.
func trimIncompleteUTF8Tail(b []byte) []byte {
	n := len(b)
	if n == 0 {
		return b
	}
	if utf8.Valid(b) {
		return b
	}

	limit := utf8.UTFMax - 1
	if n < limit {
		limit = n
	}

	for i := 1; i <= limit; i++ {
		if utf8.RuneStart(b[n-i]) {
			if !utf8.FullRune(b[n-i:]) {
				return b[:n-i]
			}
			break
		}
	}
	return b
}
