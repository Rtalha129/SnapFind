package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunStatsAndQuery(t *testing.T) {
	root := t.TempDir()

	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes", "snapfind.md"),
		[]byte("SnapFind is a local offline semantic search indexer for macOS."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "notes", "recipe.txt"),
		[]byte("Boil pasta in salted water for nine minutes and serve hot."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "empty.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fake.txt"), []byte{'a', 0x00, 'b'}, 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	err := run(context.Background(), []string{
		"-dir", root,
		"-chunk-size", "200",
		"-overlap", "40",
		"-query", "offline semantic search macOS",
		"-top-k", "2",
	}, &buf)
	if err != nil {
		t.Fatalf("run failed: %v\noutput:\n%s", err, buf.String())
	}

	out := buf.String()
	for _, want := range []string{
		"indexed: 2",
		"binary=1",
		"empty=1",
		"Chunks created: 2",
		"snapfind.md",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}
}

func TestRunBenchmarkFlag(t *testing.T) {
	var buf bytes.Buffer
	err := run(context.Background(), []string{
		"-bench",
		"-bench-chunks", "100",
		"-bench-queries", "10",
		"-dim", "32",
		"-top-k", "5",
	}, &buf)
	if err != nil {
		t.Fatalf("run -bench failed: %v\noutput:\n%s", err, buf.String())
	}

	out := buf.String()
	for _, want := range []string{
		"Benchmark: brute-force-cosine",
		"Benchmark: hnsw-cosine",
		"100 chunks x 32 dims",
		"Latency:   p50=",
		"Speedup:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected output to contain %q, got:\n%s", want, out)
		}
	}
}

func TestRunInvalidChunkFlags(t *testing.T) {
	var buf bytes.Buffer
	err := run(context.Background(), []string{"-chunk-size", "100", "-overlap", "100"}, &buf)
	if err == nil {
		t.Fatalf("expected error when overlap >= chunk-size")
	}
	if err := run(context.Background(), []string{"-mode", "unknown"}, &buf); err == nil {
		t.Fatalf("expected error for invalid -mode")
	}
}
