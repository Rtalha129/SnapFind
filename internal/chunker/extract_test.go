package chunker

import (
	"bytes"
	"compress/zlib"
	"errors"
	"strings"
	"testing"
)

func TestExtractShellHistory(t *testing.T) {
	input := strings.Join([]string{
		": 1700000001:0;git status",
		": 1700000002:3;go test -race \\",
		"./...",
		"",
		"brew install go",
		": not-a-timestamp;echo keep",
		"   ",
		": 1700000005:0;curl --unix-socket /tmp/snap.sock http://localhost/v1/health",
	}, "\n")

	got := string(ExtractShellHistory([]byte(input)))
	lines := strings.Split(got, "\n")
	want := []string{
		"git status",
		"go test -race  ./...",
		"brew install go",
		": not-a-timestamp;echo keep",
		"curl --unix-socket /tmp/snap.sock http://localhost/v1/health",
	}

	if len(lines) != len(want) {
		t.Fatalf("line count mismatch: got %d (%q), want %d", len(lines), got, len(want))
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d: got %q, want %q", i, lines[i], want[i])
		}
	}

	if ExtractShellHistory(nil) != nil {
		t.Errorf("expected nil for empty history")
	}
	if ExtractShellHistory([]byte("  \n\t\n")) != nil {
		t.Errorf("expected nil for whitespace-only history")
	}
}

func makeFlateStream(t *testing.T, content string) []byte {
	t.Helper()
	var zbuf bytes.Buffer
	zw := zlib.NewWriter(&zbuf)
	if _, err := zw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return zbuf.Bytes()
}

func TestExtractPDFTextUncompressedAndFlate(t *testing.T) {
	uncompressed := "%PDF-1.4\n1 0 obj\n<< /Length 44 >>\nstream\nBT (Hello \\(SnapFind\\)) Tj T* [(Local) -200 (Search)] TJ ET\nendstream\nendobj\n%%EOF"
	got, err := ExtractPDFText([]byte(uncompressed))
	if err != nil {
		t.Fatalf("ExtractPDFText uncompressed failed: %v", err)
	}
	s := string(got)
	if !strings.Contains(s, "Hello (SnapFind)") || !strings.Contains(s, "Local Search") {
		t.Errorf("unexpected extracted text: %q", s)
	}

	compressed := makeFlateStream(t, "BT (Offline macOS) Tj T* <484E5357> Tj ET")
	var pdf bytes.Buffer
	pdf.WriteString("%PDF-1.7\n2 0 obj\n<< /Filter /FlateDecode >>\nstream\n")
	pdf.Write(compressed)
	pdf.WriteString("\nendstream\nendobj\n%%EOF")

	got, err = ExtractPDFText(pdf.Bytes())
	if err != nil {
		t.Fatalf("ExtractPDFText flate failed: %v", err)
	}
	s = string(got)
	if !strings.Contains(s, "Offline macOS") || !strings.Contains(s, "HNSW") {
		t.Errorf("unexpected flate extracted text: %q", s)
	}
}

func TestExtractPDFTextInvalidAndEmpty(t *testing.T) {
	if _, err := ExtractPDFText([]byte("not a pdf")); !errors.Is(err, ErrInvalidPDF) {
		t.Errorf("expected ErrInvalidPDF, got %v", err)
	}
	emptyPDF := []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n%%EOF")
	if _, err := ExtractPDFText(emptyPDF); !errors.Is(err, ErrEmptyPDFText) {
		t.Errorf("expected ErrEmptyPDFText, got %v", err)
	}
}
