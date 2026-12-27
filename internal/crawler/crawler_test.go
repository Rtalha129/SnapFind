package crawler

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func mustWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestCrawlNestedAndIgnoreRules(t *testing.T) {
	root := t.TempDir()

	// Eligible files across nested directories.
	mustWriteFile(t, filepath.Join(root, "readme.md"), []byte("# SnapFind\nLocal search"))
	mustWriteFile(t, filepath.Join(root, "notes", "2026", "plan.txt"), []byte("hybrid search notes"))
	mustWriteFile(t, filepath.Join(root, "docs", "UPPER.MD"), []byte("uppercase extension"))

	// Ignored directories and hidden files.
	mustWriteFile(t, filepath.Join(root, ".git", "config"), []byte("core"))
	mustWriteFile(t, filepath.Join(root, "node_modules", "pkg", "README.md"), []byte("dep readme"))
	mustWriteFile(t, filepath.Join(root, ".hidden_dir", "secret.md"), []byte("hidden"))
	mustWriteFile(t, filepath.Join(root, ".DS_Store"), []byte("finder"))
	mustWriteFile(t, filepath.Join(root, ".secret.txt"), []byte("dotfile"))

	// Ignored non-text extensions.
	mustWriteFile(t, filepath.Join(root, "image.png"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x01})
	mustWriteFile(t, filepath.Join(root, "main.go"), []byte("package main"))

	// Misnamed binary payload saved as .txt.
	mustWriteFile(t, filepath.Join(root, "fake.txt"), []byte{'h', 'e', 'l', 0x00, 'l', 'o'})

	// Empty file.
	mustWriteFile(t, filepath.Join(root, "empty.md"), nil)

	// Oversized file (exceeds test cap of 32 bytes).
	mustWriteFile(t, filepath.Join(root, "huge.txt"), []byte(strings.Repeat("a", 64)))

	opts := DefaultOptions()
	opts.MaxFileSize = 32

	entries, stats, err := Crawl(context.Background(), root, opts)
	if err != nil {
		t.Fatalf("Crawl failed: %v", err)
	}

	if len(entries) != 3 {
		t.Fatalf("expected 3 matched entries, got %d (%+v)", len(entries), entries)
	}
	if stats.FilesMatched != 3 {
		t.Errorf("expected FilesMatched=3, got %d", stats.FilesMatched)
	}
	if stats.DirsSkipped != 3 {
		t.Errorf("expected DirsSkipped=3 (.git, node_modules, .hidden_dir), got %d", stats.DirsSkipped)
	}
	if stats.FilesSkippedBinary != 1 {
		t.Errorf("expected FilesSkippedBinary=1, got %d", stats.FilesSkippedBinary)
	}
	if stats.FilesSkippedEmpty != 1 {
		t.Errorf("expected FilesSkippedEmpty=1, got %d", stats.FilesSkippedEmpty)
	}
	if stats.FilesSkippedOversized != 1 {
		t.Errorf("expected FilesSkippedOversized=1, got %d", stats.FilesSkippedOversized)
	}
	if stats.FilesSkippedIgnored < 4 {
		t.Errorf("expected at least 4 ignored files, got %d", stats.FilesSkippedIgnored)
	}
}

func TestCrawlEmptyDirectory(t *testing.T) {
	root := t.TempDir()
	entries, stats, err := Crawl(context.Background(), root, DefaultOptions())
	if err != nil {
		t.Fatalf("Crawl failed: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 entries, got %d", len(entries))
	}
	if stats.FilesScanned != 0 || stats.FilesMatched != 0 {
		t.Fatalf("expected zero stats, got %+v", stats)
	}
}

func TestCrawlMissingOrFileRoot(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	if _, _, err := Crawl(context.Background(), missing, DefaultOptions()); err == nil {
		t.Fatalf("expected error for missing root")
	}

	fileRoot := filepath.Join(t.TempDir(), "note.txt")
	mustWriteFile(t, fileRoot, []byte("hello"))
	if _, _, err := Crawl(context.Background(), fileRoot, DefaultOptions()); err == nil {
		t.Fatalf("expected error for non-directory root")
	}
}

func TestCrawlContextCanceled(t *testing.T) {
	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "a.txt"), []byte("hello"))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := Crawl(ctx, root, DefaultOptions()); err == nil {
		t.Fatalf("expected context cancellation error")
	}
}

func TestCrawlSkipsSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated permissions on windows")
	}

	root := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "outside.txt")
	mustWriteFile(t, target, []byte("should not follow"))
	mustWriteFile(t, filepath.Join(root, "inside.txt"), []byte("safe"))

	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	entries, stats, err := Crawl(context.Background(), root, DefaultOptions())
	if err != nil {
		t.Fatalf("Crawl failed: %v", err)
	}
	if len(entries) != 1 || filepath.Base(entries[0].Path) != "inside.txt" {
		t.Fatalf("expected only inside.txt, got %+v", entries)
	}
	if stats.FilesSkippedIgnored < 1 {
		t.Errorf("expected symlink to be counted as ignored, got %+v", stats)
	}
}

func TestCrawlUnreadableFileDoesNotAbort(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permission test requires non-root POSIX environment")
	}

	root := t.TempDir()
	mustWriteFile(t, filepath.Join(root, "ok.txt"), []byte("readable"))
	unreadable := filepath.Join(root, "locked.txt")
	mustWriteFile(t, unreadable, []byte("secret"))
	if err := os.Chmod(unreadable, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o644) })

	entries, stats, err := Crawl(context.Background(), root, DefaultOptions())
	if err != nil {
		t.Fatalf("expected crawl to continue past unreadable file, got %v", err)
	}
	if len(entries) != 1 || filepath.Base(entries[0].Path) != "ok.txt" {
		t.Fatalf("expected ok.txt to be indexed, got %+v", entries)
	}
	if stats.FilesErrored != 1 {
		t.Errorf("expected FilesErrored=1, got %d", stats.FilesErrored)
	}
}

func TestIsBinaryMultiByteUTF8Tail(t *testing.T) {
	// Simulate a fixed sniff buffer cutting a 3-byte UTF-8 rune ("日") in half.
	sample := append([]byte("hello "), []byte("日")[:2]...)
	if IsBinary(sample) {
		t.Errorf("valid UTF-8 with truncated tail rune should not be flagged as binary")
	}

	// Control byte flood should be flagged binary.
	control := bytesRepeat([]byte{0x01, 0x02, 0x03, 'a'}, 20)
	if !IsBinary(control) {
		t.Errorf("control-byte payload should be flagged as binary")
	}
}

func bytesRepeat(pattern []byte, count int) []byte {
	out := make([]byte, 0, len(pattern)*count)
	for i := 0; i < count; i++ {
		out = append(out, pattern...)
	}
	return out
}
