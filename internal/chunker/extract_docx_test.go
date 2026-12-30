package chunker

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func buildTestDOCX(t *testing.T, xmlBody string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(xmlBody)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractDOCXText(t *testing.T) {
	xmlDoc := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>Project SnapFind</w:t></w:r></w:p>
    <w:p><w:r><w:t>Offline </w:t></w:r><w:r><w:t>search for macOS.</w:t></w:r></w:p>
  </w:body>
</w:document>`

	got, err := ExtractDOCXText(buildTestDOCX(t, xmlDoc))
	if err != nil {
		t.Fatalf("ExtractDOCXText failed: %v", err)
	}
	s := string(got)
	if !strings.Contains(s, "Project SnapFind") || !strings.Contains(s, "Offline search for macOS.") {
		t.Errorf("unexpected extracted text: %q", s)
	}
}

func TestExtractDOCXErrors(t *testing.T) {
	if _, err := ExtractDOCXText([]byte("not a zip")); !errors.Is(err, ErrInvalidDOCX) {
		t.Errorf("expected ErrInvalidDOCX, got %v", err)
	}
	empty := buildTestDOCX(t, `<w:document><w:body><w:p></w:p></w:body></w:document>`)
	if _, err := ExtractDOCXText(empty); !errors.Is(err, ErrEmptyDOCXText) {
		t.Errorf("expected ErrEmptyDOCXText, got %v", err)
	}
}
