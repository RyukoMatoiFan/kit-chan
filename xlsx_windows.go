package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"

	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

const maxWorkbookRows = 2000
const maxWorkbookCells = 50000

type xlsxParsed struct {
	Text                string
	SheetNames          []string
	TotalRows, ReadRows int
	Truncated           bool
}

func (x xlsxParsed) summary() string {
	return fmt.Sprintf("Visible sheets (%d): %q. Rows: %d/%d. Truncated=%t.", len(x.SheetNames), x.SheetNames, x.ReadRows, x.TotalRows, x.Truncated)
}

func xlsxText(data []byte) (string, error) {
	x, err := parseXLSX(data)
	if err != nil {
		return "", err
	}
	return x.Text, nil
}

type workbookError struct{}

func (workbookError) Error() string { return T("err.workbook") }

func parseXLSX(data []byte) (xlsxParsed, error) {
	x, err := readWorkbook(data)
	if err != nil {
		return xlsxParsed{}, workbookError{}
	}
	return x, nil
}

type workbook map[string]*zip.File

// Stream every part through the same depth and size checks, including skipped rows.
func (w workbook) scan(name, root string, visit func(xml.Token, string) error) error {
	f := w[name]
	if f == nil {
		return errToolArgs
	}
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	d := xml.NewDecoder(io.LimitReader(r, maxExpanded+1))
	var stack []string
	seen := false
	for {
		t, err := d.Token()
		if err == io.EOF && seen && len(stack) == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		parent := ""
		if len(stack) > 0 {
			parent = stack[len(stack)-1]
		}
		switch v := t.(type) {
		case xml.StartElement:
			if len(stack) >= 64 || len(stack) == 0 && (seen || v.Name.Local != root) {
				return errToolArgs
			}
			seen = true
			stack = append(stack, v.Name.Local)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.Directive:
			return errToolArgs
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(v)) != 0 {
				return errToolArgs
			}
		}
		if err := visit(t, parent); err != nil {
			return err
		}
	}
}

func bookAttr(e xml.StartElement, key string) string {
	for _, a := range e.Attr {
		if a.Name.Local == key {
			return a.Value
		}
	}
	return ""
}

func readWorkbook(data []byte) (x xlsxParsed, err error) {
	if len(data) > maxDocument || !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return x, errToolArgs
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 512 {
		return x, errToolArgs
	}
	w := workbook{}
	remaining := uint64(maxExpanded)
	for _, f := range z.File {
		n := f.UncompressedSize64
		if w[f.Name] != nil || f.Flags&1 != 0 || f.Name == "EncryptedPackage" || n > remaining || f.CompressedSize64 > maxDocument || n > 65536 && n > 100*f.CompressedSize64 {
			return x, errToolArgs
		}
		remaining -= n
		w[f.Name] = f
	}
	targets := map[string]string{}
	err = w.scan("xl/_rels/workbook.xml.rels", "Relationships", func(t xml.Token, _ string) error {
		if e, ok := t.(xml.StartElement); ok && e.Name.Local == "Relationship" {
			id, target := bookAttr(e, "Id"), bookAttr(e, "Target")
			if id == "" || targets[id] != "" {
				return errToolArgs
			}
			if bookAttr(e, "TargetMode") == "External" {
				target = "!"
			}
			targets[id] = target
		}
		return nil
	})
	if err != nil {
		return x, err
	}
	var sheets []string
	used := map[string]bool{}
	err = w.scan("xl/workbook.xml", "workbook", func(t xml.Token, parent string) error {
		e, ok := t.(xml.StartElement)
		if !ok || parent != "sheets" || e.Name.Local != "sheet" {
			return nil
		}
		switch bookAttr(e, "state") {
		case "hidden", "veryHidden":
			return nil
		}
		name := bookAttr(e, "name")
		target := targets[bookAttr(e, "id")]
		if strings.HasPrefix(target, "/") {
			target = target[1:]
		} else {
			target = "xl/" + target
		}
		if name == "" || len(name) > 128 || path.Dir(target) != "xl/worksheets" || path.Clean(target) != target || strings.ContainsAny(target, "\\%:") || !strings.HasSuffix(target, ".xml") || used[target] || w[target] == nil {
			return errToolArgs
		}
		used[target] = true
		sheets = append(sheets, target)
		x.SheetNames = append(x.SheetNames, name)
		return nil
	})
	if err != nil {
		return x, err
	}
	var shared []string
	if w["xl/sharedStrings.xml"] != nil {
		var s strings.Builder
		inText := false
		err = w.scan("xl/sharedStrings.xml", "sst", func(t xml.Token, parent string) error {
			switch v := t.(type) {
			case xml.StartElement:
				if v.Name.Local == "si" {
					s.Reset()
				}
				inText = v.Name.Local == "t" && (parent == "si" || parent == "r")
			case xml.CharData:
				if inText {
					s.Write(v)
				}
			case xml.EndElement:
				inText = false
				if v.Name.Local == "si" {
					shared = append(shared, s.String())
				}
			}
			return nil
		})
		if err != nil {
			return x, err
		}
	}
	// Include the sheet inventory and truncation metadata in the output budget.
	budget := min(maxAttachBytes, maxToolText) - len(x.summary()) - 128
	if budget < 0 {
		return x, errToolArgs
	}
	var out strings.Builder
	cells := 0
	for i, sheet := range sheets {
		header := fmt.Sprintf("[%s]\n", x.SheetNames[i])
		if out.Len()+len(header) > budget {
			x.Truncated = true
		}
		if !x.Truncated {
			out.WriteString(header)
		}
		var row, value strings.Builder
		var typ string
		var inRow, inCell, collect, hasData bool
		cols := 0
		err = w.scan(sheet, "worksheet", func(t xml.Token, parent string) error {
			switch v := t.(type) {
			case xml.StartElement:
				switch v.Name.Local {
				case "sheetData":
					hasData = true
				case "row":
					if inRow || parent != "sheetData" {
						return errToolArgs
					}
					inRow = true
					x.TotalRows++
					if x.TotalRows > maxWorkbookRows {
						x.Truncated = true
					}
					row.Reset()
					cols = 0
				case "c":
					if !inRow || inCell {
						return errToolArgs
					}
					inCell = true
					cells++
					if cells > maxWorkbookCells {
						x.Truncated = true
					}
					typ = bookAttr(v, "t")
					value.Reset()
					// Preserve gaps in sparse rows.
					col := 0
					for _, ch := range bookAttr(v, "r") {
						if ch < 'A' || ch > 'Z' {
							break
						}
						col = col*26 + int(ch-'A') + 1
						if col > 16384 {
							return errToolArgs
						}
					}
					if !x.Truncated {
						for cols+1 < col {
							row.WriteByte('\t')
							cols++
						}
						if cols > 0 {
							row.WriteByte('\t')
						}
						cols++
					}
				case "v", "t":
					collect = inCell && (parent == "c" || parent == "is" || parent == "r")
				}
			case xml.CharData:
				if collect && !x.Truncated {
					value.Write(v)
				}
			case xml.EndElement:
				switch v.Name.Local {
				case "v", "t":
					collect = false
				case "c":
					inCell = false
					if x.Truncated {
						return nil
					}
					s := value.String()
					if s != "" {
						switch typ {
						case "s":
							idx, err := strconv.Atoi(strings.TrimSpace(s))
							if err != nil || idx < 0 || idx >= len(shared) {
								return errToolArgs
							}
							s = shared[idx]
						case "b":
							switch s {
							case "1", "true":
								s = "TRUE"
							case "0", "false":
								s = "FALSE"
							default:
								return errToolArgs
							}
						}
					}
					s = strings.Map(func(r rune) rune {
						switch r {
						case '\r', '\n', '\t':
							return ' '
						}
						return r
					}, s)
					if out.Len()+row.Len()+len(s)+1 > budget {
						x.Truncated = true
					} else {
						row.WriteString(s)
					}
				case "row":
					inRow = false
					if out.Len()+row.Len()+1 > budget {
						x.Truncated = true
					}
					if !x.Truncated {
						out.WriteString(row.String())
						out.WriteByte('\n')
						x.ReadRows++
					}
				}
			}
			return nil
		})
		if err != nil || !hasData {
			return x, errToolArgs
		}
	}
	x.Text = out.String()
	return x, nil
}
