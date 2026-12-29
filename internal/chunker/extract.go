package chunker

import (
	"bytes"
	"compress/zlib"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// maxPDFStreamBytes caps decompressed bytes per FlateDecode stream to guard against zlib bombs.
	maxPDFStreamBytes int64 = 16 << 20 // 16 MiB
)

var (
	// ErrInvalidPDF is returned when input does not begin with a valid %PDF- header.
	ErrInvalidPDF = errors.New("chunker: input is not a valid PDF")
	// ErrEmptyPDFText is returned when a PDF contains no extractable plain text streams.
	ErrEmptyPDFText = errors.New("chunker: no extractable text found in PDF")
)

// ExtractShellHistory converts zsh extended history (`: <ts>:<dur>;<cmd>`) and plain bash
// history into clean newline-delimited commands suitable for ChunkBytes.
// Multiline backslash-continued zsh entries are joined into a single logical entry.
func ExtractShellHistory(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}

	raw := string(data)
	lines := strings.Split(raw, "\n")
	var out strings.Builder

	var current strings.Builder
	inContinuation := false

	flush := func() {
		cmd := strings.TrimSpace(current.String())
		current.Reset()
		inContinuation = false
		if cmd == "" {
			return
		}
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(cmd)
	}

	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if inContinuation {
			if strings.HasSuffix(line, `\`) {
				current.WriteString(strings.TrimSuffix(line, `\`))
				current.WriteByte(' ')
				continue
			}
			current.WriteString(line)
			flush()
			continue
		}

		cmd := stripZshHistoryPrefix(line)
		if strings.TrimSpace(cmd) == "" {
			continue
		}

		if strings.HasSuffix(cmd, `\`) {
			current.WriteString(strings.TrimSuffix(cmd, `\`))
			current.WriteByte(' ')
			inContinuation = true
			continue
		}

		current.WriteString(cmd)
		flush()
	}

	if inContinuation || current.Len() > 0 {
		flush()
	}

	if out.Len() == 0 {
		return nil
	}
	return []byte(out.String())
}

// stripZshHistoryPrefix removes the `: <unix_ts>:<elapsed>;` header when present.
func stripZshHistoryPrefix(line string) string {
	if !strings.HasPrefix(line, ": ") {
		return line
	}
	semi := strings.IndexByte(line, ';')
	if semi < 0 {
		return line
	}
	meta := line[2:semi]
	colon := strings.IndexByte(meta, ':')
	if colon <= 0 || colon >= len(meta)-1 {
		return line
	}
	tsPart := meta[:colon]
	durPart := meta[colon+1:]
	if isAllDigits(tsPart) && isAllDigits(durPart) {
		return line[semi+1:]
	}
	return line
}

func isAllDigits(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ExtractPDFText performs best-effort offline text extraction from PDF content streams
// using only the Go standard library (supports uncompressed and FlateDecode streams,
// Tj/TJ/'/" operators, literal string escapes, and hex strings).
// Encrypted or image-only PDFs return ErrEmptyPDFText.
func ExtractPDFText(data []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, ErrInvalidPDF
	}

	var out strings.Builder
	pos := 0
	streamMarker := []byte("stream")
	endStreamMarker := []byte("endstream")

	for pos < len(data) {
		idx := bytes.Index(data[pos:], streamMarker)
		if idx < 0 {
			break
		}
		streamStart := pos + idx
		// Guard against matching substrings like "endstream".
		if streamStart > 0 && isPDFNameChar(data[streamStart-1]) {
			pos = streamStart + len(streamMarker)
			continue
		}

		// Stream content begins immediately after EOL following "stream".
		contentStart := streamStart + len(streamMarker)
		if contentStart < len(data) && data[contentStart] == '\r' {
			contentStart++
		}
		if contentStart < len(data) && data[contentStart] == '\n' {
			contentStart++
		} else if streamStart+len(streamMarker) == contentStart {
			// "stream" not followed by newline is not a valid stream keyword.
			pos = contentStart
			continue
		}

		endIdx := bytes.Index(data[contentStart:], endStreamMarker)
		if endIdx < 0 {
			break
		}
		contentEnd := contentStart + endIdx
		rawStream := bytes.TrimRight(data[contentStart:contentEnd], "\r\n")

		// Check nearby preceding dictionary for /FlateDecode.
		dictStart := streamStart - 256
		if dictStart < 0 {
			dictStart = 0
		}
		dict := data[dictStart:streamStart]
		isFlate := bytes.Contains(dict, []byte("/FlateDecode"))

		var decoded []byte
		if isFlate {
			zr, err := zlib.NewReader(bytes.NewReader(rawStream))
			if err != nil {
				pos = contentEnd + len(endStreamMarker)
				continue
			}
			dec, err := io.ReadAll(io.LimitReader(zr, maxPDFStreamBytes))
			_ = zr.Close()
			if err != nil && len(dec) == 0 {
				pos = contentEnd + len(endStreamMarker)
				continue
			}
			decoded = dec
		} else {
			decoded = rawStream
		}

		if text := parsePDFTextOperators(decoded); text != "" {
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(text)
		}

		pos = contentEnd + len(endStreamMarker)
	}

	result := strings.TrimSpace(out.String())
	if result == "" {
		return nil, ErrEmptyPDFText
	}
	return []byte(result), nil
}

func isPDFNameChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// parsePDFTextOperators extracts text operands from common PDF text-showing operators:
// (str) Tj, [(a) -10 (b)] TJ, (str) ', and aw ac (str) ".
func parsePDFTextOperators(content []byte) string {
	var out strings.Builder
	var lastStrings []string
	inText := false

	i := 0
	n := len(content)
	for i < n {
		b := content[i]
		// Skip comments.
		if b == '%' {
			for i < n && content[i] != '\n' && content[i] != '\r' {
				i++
			}
			continue
		}
		// Skip whitespace.
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == 0 {
			i++
			continue
		}
		// Literal string (...)
		if b == '(' {
			s, next := readPDFLiteralString(content, i)
			if inText {
				lastStrings = append(lastStrings, s)
			}
			i = next
			continue
		}
		// Hex string <...> (skip << dictionary delimiters)
		if b == '<' {
			if i+1 < n && content[i+1] == '<' {
				i += 2
				continue
			}
			s, next := readPDFHexString(content, i)
			if inText {
				lastStrings = append(lastStrings, s)
			}
			i = next
			continue
		}
		// Array [...] used by TJ
		if b == '[' {
			arr, next := readPDFTextArray(content, i)
			if inText && arr != "" {
				lastStrings = append(lastStrings, arr)
			}
			i = next
			continue
		}
		if b == '\'' || b == '"' {
			if inText && len(lastStrings) > 0 {
				appendPDFText(&out, strings.Join(lastStrings, " "), true)
				lastStrings = lastStrings[:0]
			}
			i++
			continue
		}
		// Read operator token.
		start := i
		for i < n && content[i] != ' ' && content[i] != '\t' && content[i] != '\n' &&
			content[i] != '\r' && content[i] != '\f' && content[i] != '(' &&
			content[i] != '[' && content[i] != '<' && content[i] != '/' && content[i] != '%' {
			i++
		}
		if i == start {
			i++
			continue
		}
		tok := string(content[start:i])
		switch tok {
		case "BT":
			inText = true
			lastStrings = lastStrings[:0]
		case "ET":
			if len(lastStrings) > 0 {
				appendPDFText(&out, strings.Join(lastStrings, " "), true)
			}
			inText = false
			lastStrings = lastStrings[:0]
		case "Tj", "TJ":
			if inText && len(lastStrings) > 0 {
				appendPDFText(&out, strings.Join(lastStrings, " "), false)
				lastStrings = lastStrings[:0]
			}
		case "T*", "Td", "TD":
			if inText && out.Len() > 0 {
				appendNewline(&out)
			}
		}
	}

	return strings.TrimSpace(out.String())
}

func appendPDFText(out *strings.Builder, s string, newline bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return
	}
	if out.Len() > 0 {
		if newline {
			appendNewline(out)
		} else {
			last := out.String()[out.Len()-1]
			if last != '\n' && last != ' ' {
				out.WriteByte(' ')
			}
		}
	}
	out.WriteString(s)
}

func appendNewline(out *strings.Builder) {
	if out.Len() > 0 && out.String()[out.Len()-1] != '\n' {
		out.WriteByte('\n')
	}
}

func readPDFLiteralString(data []byte, start int) (string, int) {
	var buf bytes.Buffer
	depth := 0
	i := start
	for i < len(data) {
		b := data[i]
		if b == '(' {
			depth++
			if depth > 1 {
				buf.WriteByte(b)
			}
			i++
			continue
		}
		if b == ')' {
			depth--
			i++
			if depth == 0 {
				break
			}
			buf.WriteByte(b)
			continue
		}
		if b == '\\' && i+1 < len(data) {
			i++
			esc := data[i]
			switch esc {
			case 'n':
				buf.WriteByte('\n')
			case 'r':
				buf.WriteByte('\r')
			case 't':
				buf.WriteByte('\t')
			case 'b':
				buf.WriteByte('\b')
			case 'f':
				buf.WriteByte('\f')
			case '(', ')', '\\':
				buf.WriteByte(esc)
			case '\r':
				if i+1 < len(data) && data[i+1] == '\n' {
					i++
				}
			case '\n':
				// escaped line continuation
			default:
				if esc >= '0' && esc <= '7' {
					oct := string(esc)
					for k := 0; k < 2 && i+1 < len(data) && data[i+1] >= '0' && data[i+1] <= '7'; k++ {
						i++
						oct += string(data[i])
					}
					if val, err := strconv.ParseUint(oct, 8, 8); err == nil {
						buf.WriteByte(byte(val))
					}
				} else {
					buf.WriteByte(esc)
				}
			}
			i++
			continue
		}
		buf.WriteByte(b)
		i++
	}
	return sanitizePDFBytes(buf.Bytes()), i
}

func readPDFHexString(data []byte, start int) (string, int) {
	var hexDigits bytes.Buffer
	i := start + 1
	for i < len(data) && data[i] != '>' {
		b := data[i]
		if b != ' ' && b != '\t' && b != '\n' && b != '\r' {
			hexDigits.WriteByte(b)
		}
		i++
	}
	if i < len(data) && data[i] == '>' {
		i++
	}
	if hexDigits.Len()%2 == 1 {
		hexDigits.WriteByte('0')
	}
	raw := make([]byte, 0, hexDigits.Len()/2)
	s := hexDigits.String()
	for j := 0; j+1 < len(s); j += 2 {
		val, err := strconv.ParseUint(s[j:j+2], 16, 8)
		if err != nil {
			continue
		}
		raw = append(raw, byte(val))
	}
	return sanitizePDFBytes(raw), i
}

func readPDFTextArray(data []byte, start int) (string, int) {
	var out strings.Builder
	i := start + 1
	for i < len(data) && data[i] != ']' {
		b := data[i]
		switch {
		case b == '(':
			s, next := readPDFLiteralString(data, i)
			out.WriteString(s)
			i = next
		case b == '<':
			s, next := readPDFHexString(data, i)
			out.WriteString(s)
			i = next
		case b == '-' || (b >= '0' && b <= '9'):
			numStart := i
			i++
			for i < len(data) && (data[i] == '.' || (data[i] >= '0' && data[i] <= '9')) {
				i++
			}
			// Large negative kerning adjustments in TJ represent word spaces.
			if kern, err := strconv.ParseFloat(string(data[numStart:i]), 64); err == nil && kern < -120 {
				if out.Len() > 0 && out.String()[out.Len()-1] != ' ' {
					out.WriteByte(' ')
				}
			}
		default:
			i++
		}
	}
	if i < len(data) && data[i] == ']' {
		i++
	}
	return strings.TrimSpace(out.String()), i
}

func sanitizePDFBytes(b []byte) string {
	// Skip UTF-16BE BOM payloads simply by decoding ASCII high/low pairs when present.
	if len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF {
		var out strings.Builder
		for i := 2; i+1 < len(b); i += 2 {
			r := rune(b[i])<<8 | rune(b[i+1])
			if r >= 0x20 || r == '\n' || r == '\t' {
				out.WriteRune(r)
			}
		}
		return out.String()
	}
	if utf8.Valid(b) {
		return string(b)
	}
	var out strings.Builder
	for _, x := range b {
		if x >= 0x20 && x <= 0x7E || x == '\n' || x == '\t' {
			out.WriteByte(x)
		}
	}
	return out.String()
}
