package main

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const maxDocument = 25 << 20
const maxExpanded = 2 << 20

func limitedBytes(r io.Reader, n int) ([]byte, error) {
	b, err := io.ReadAll(&io.LimitedReader{R: r, N: int64(n) + 1})
	if err != nil || len(b) > n {
		return nil, errToolArgs
	}
	return b, nil
}
func limitedFile(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > int64(n) {
		return nil, errToolArgs
	}
	return limitedBytes(f, n)
}
func documentBytes(p policyOptions, path string) ([]byte, error) {
	pin, err := p.resolved().pinUser(path, opRead, false)
	if err != nil {
		return nil, errPrivacyBlocked
	}
	defer pin.close()
	// Never hydrate offline or recall-on-access placeholders.
	if pin.attrs&(0x1000|0x00400000|0x00040000) != 0 {
		return nil, errPrivacyBlocked
	}
	return limitedFile(path, maxDocument)
}
func canOpenDocument(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".pdf", ".docx", ".xlsx", ".txt", ".md", ".csv", ".jpg", ".png":
		return true
	}
	return false
}
func docxText(data []byte) (string, error) {
	if len(data) > maxDocument {
		return "", errToolArgs
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 512 {
		return "", errToolArgs
	}
	var main *zip.File
	for _, f := range z.File {
		if f.UncompressedSize64 > 65536 && (f.CompressedSize64 > maxDocument || f.UncompressedSize64 > 100*f.CompressedSize64) {
			return "", errToolArgs
		}
		if f.Name == "word/document.xml" {
			if main != nil {
				return "", errToolArgs
			}
			main = f
		}
	}
	if main == nil || main.UncompressedSize64 > maxExpanded {
		return "", errToolArgs
	}
	f, err := main.Open()
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := limitedBytes(f, maxExpanded)
	if err != nil {
		return "", err
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	var out strings.Builder
	depth := 0
	text, cell, pendingSpace := false, false, false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errToolArgs
		}
		switch v := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > 128 {
				return "", errToolArgs
			}
			switch v.Name.Local {
			case "t":
				if pendingSpace {
					out.WriteByte(' ')
					pendingSpace = false
				}
				text = true
			case "tab":
				out.WriteByte('\t')
			case "br", "cr":
				out.WriteByte('\n')
			case "tc":
				cell = true
			}
		case xml.CharData:
			if text {
				out.Write(v)
			}
		case xml.EndElement:
			depth--
			switch v.Name.Local {
			case "t":
				text = false
			case "p":
				if cell {
					pendingSpace = true
				} else {
					out.WriteByte('\n')
				}
			case "tc":
				cell, pendingSpace = false, false
				out.WriteByte('\t')
			case "tr":
				out.WriteByte('\n')
			}
		}
	}
	return documentText(out.String()), nil
}
func documentText(s string) string {
	s = RedactOutgoingText(strings.TrimSpace(strings.ReplaceAll(s, "\x00", "")))
	if len(s) > maxToolText {
		s = strings.ToValidUTF8(s[:maxToolText], "")
	}
	return s
}

func pdfString(b []byte) string {
	if bytes.HasPrefix(b, []byte{254, 255}) {
		var u []uint16
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, binary.BigEndian.Uint16(b[i:]))
		}
		return string(utf16.Decode(u))
	}
	if utf8.Valid(b) {
		return string(b)
	}
	var out strings.Builder
	for _, c := range b {
		out.WriteRune(rune(c))
	}
	return out.String()
}

// Consume exactly one literal or hex token, including nested parentheses.
func pdfOperand(b []byte) (string, int) {
	var buf []byte
	if b[0] == '<' {
		for i := 1; i < len(b); i++ {
			switch b[i] {
			case '>':
				if len(buf)%2 != 0 {
					buf = append(buf, '0')
				}
				n, err := hex.Decode(buf, buf)
				if err != nil {
					return "", i + 1
				}
				return pdfString(buf[:n]), i + 1
			case ' ', '\r', '\n', '\t', '\f', 0:
				continue
			default:
				buf = append(buf, b[i])
			}
		}
		return "", len(b)
	}
	depth := 1
	for i := 1; i < len(b); i++ {
		c := b[i]
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return pdfString(buf), i + 1
			}
		case '\\':
			i++
			if i == len(b) {
				return "", i
			}
			c = b[i]
			switch c {
			case '\r':
				if i+1 < len(b) && b[i+1] == '\n' {
					i++
				}
				continue
			case '\n':
				continue
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			default:
				if c >= '0' && c <= '7' {
					c -= '0'
					for j := 0; j < 2 && i+1 < len(b) && b[i+1] >= '0' && b[i+1] <= '7'; j++ {
						i++
						c = c*8 + b[i] - '0'
					}
				}
			}
		}
		buf = append(buf, c)
	}
	return "", len(b)
}

func pdfOperators(out *strings.Builder, b []byte) {
	var pending strings.Builder
	array, inText := false, false
	for len(b) > 0 {
		c := b[0]
		switch c {
		case '%':
			i := bytes.IndexAny(b, "\r\n")
			if i < 0 {
				return
			}
			b = b[i:]
			continue
		case '[':
			array = true
			pending.Reset()
		case ']':
			array = false
		case '(', '<':
			if c == '<' && len(b) > 1 && b[1] == '<' {
				b = b[2:]
				continue
			}
			s, n := pdfOperand(b)
			if !array {
				pending.Reset()
			}
			pending.WriteString(s)
			b = b[n:]
			continue
		default:
			n := bytes.IndexAny(b, " \r\n\t\f\x00[]()<>/%")
			if n < 0 {
				n = len(b)
			}
			if n > 0 {
				switch string(b[:n]) {
				case "BT":
					inText = true
					pending.Reset()
				case "ET":
					inText = false
					pending.Reset()
				case "Tj", "TJ", "'", "\"":
					if inText {
						out.WriteString(pending.String())
						out.WriteByte('\n')
					}
					pending.Reset()
				case "BI":
					return // never interpret inline image bytes as text
				}
				b = b[n:]
				continue
			}
		}
		b = b[1:]
	}
}

func pdfText(data []byte) (string, error) {
	if len(data) > maxDocument || !bytes.HasPrefix(data, []byte("%PDF-")) {
		return "", errToolArgs
	}
	var out strings.Builder
	budget := maxExpanded
	for streams := 0; ; streams++ {
		i := bytes.Index(data, []byte("stream"))
		if i < 0 {
			break
		}
		if streams >= 1024 {
			return "", errToolArgs
		}
		dict := data[:i]
		data = data[i+6:]
		if len(data) == 0 || data[0] != '\r' && data[0] != '\n' {
			continue
		}
		data = bytes.TrimPrefix(bytes.TrimPrefix(data, []byte("\r")), []byte("\n"))
		end := bytes.Index(data, []byte("endstream"))
		if end < 0 {
			return "", errToolArgs
		}
		b := data[:end]
		data = data[end+9:]
		start := bytes.LastIndex(dict, []byte("<<"))
		if start < 0 {
			continue
		}
		dict = dict[start:]
		if bytes.Contains(dict, []byte("/Image")) || bytes.Contains(dict, []byte("/FontFile")) {
			continue
		}
		if bytes.Contains(dict, []byte("/Filter")) {
			if !bytes.Contains(dict, []byte("/FlateDecode")) {
				continue
			}
			r, err := zlib.NewReader(bytes.NewReader(b))
			if err != nil {
				continue
			}
			b, err = limitedBytes(r, budget)
			r.Close()
			if err != nil {
				return "", err
			}
		}
		budget -= len(b)
		if budget < 0 {
			return "", errToolArgs
		}
		pdfOperators(&out, b)
	}
	return documentText(out.String()), nil
}

func readDocument(p policyOptions, path string) (string, []localAction, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".pdf" && ext != ".docx" && ext != ".xlsx" {
		return "", nil, errToolArgs
	}
	b, err := documentBytes(p, path)
	if err != nil {
		return "", nil, err
	}
	var text string
	actions := fileActions(path)
	if ext == ".xlsx" {
		x, err := parseXLSX(b)
		if err != nil {
			return "", nil, err
		}
		return x.summary() + "\n" + x.Text, actions, nil
	} else if ext == ".docx" {
		text, err = docxText(b)
	} else {
		text, err = pdfText(b)
		if err == nil && utf8.RuneCountInString(text) < 12 {
			scan := scanAction(path, b)
			actions = append([]localAction{scan}, actions...)
			text = T("doc.scan") + " " + scan.label + "\n" + text
		}
	}
	return text, actions, err
}
