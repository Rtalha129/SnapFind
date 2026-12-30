package chunker

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// maxDOCXEntryBytes caps decompressed XML size to guard against zip bombs.
const maxDOCXEntryBytes int64 = 16 << 20 // 16 MiB

var (
	// ErrInvalidDOCX is returned when input is not a valid ZIP-based .docx archive.
	ErrInvalidDOCX = errors.New("chunker: input is not a valid DOCX archive")
	// ErrEmptyDOCXText is returned when a .docx document contains no extractable text.
	ErrEmptyDOCXText = errors.New("chunker: no extractable text found in DOCX")
)

// ExtractDOCXText extracts plain UTF-8 paragraph text from a .docx file's word/document.xml
// using only the Go standard library.
func ExtractDOCXText(data []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, ErrInvalidDOCX
	}

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, ErrInvalidDOCX
	}

	var docFile *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return nil, ErrInvalidDOCX
	}

	rc, err := docFile.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	dec := xml.NewDecoder(io.LimitReader(rc, maxDOCXEntryBytes))
	var (
		out      strings.Builder
		inText   bool
		needLine bool
	)

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				out.WriteByte('\t')
			case "br":
				out.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p", "tr":
				if out.Len() > 0 {
					needLine = true
				}
			}
		case xml.CharData:
			if !inText {
				continue
			}
			if needLine {
				if out.Len() > 0 && out.String()[out.Len()-1] != '\n' {
					out.WriteByte('\n')
				}
				needLine = false
			}
			out.Write(t)
		}
	}

	result := strings.TrimSpace(out.String())
	if result == "" {
		return nil, ErrEmptyDOCXText
	}
	return []byte(result), nil
}
