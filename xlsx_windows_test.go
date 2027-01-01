package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func workbookFixture(t *testing.T, rows, target string, multi, compress bool, extra ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	add := func(name, xml string) {
		h := &zip.FileHeader{Name: name}
		if compress {
			h.Method = zip.Deflate
		}
		w, err := z.CreateHeader(h)
		mustOK(t, err)
		_, err = w.Write([]byte(xml))
		mustOK(t, err)
	}
	sheets := "<sheet name='Бюджет' r:id='a'/>"
	if multi {
		sheets += "<sheet name='Secret' state='hidden' r:id='b'/><sheet name='Private' state='veryHidden' r:id='c'/><sheet name='Итоги' r:id='d'/>"
	}
	add("xl/workbook.xml", "<workbook xmlns:r='rel'><sheets>"+sheets+"</sheets></workbook>")
	add("xl/_rels/workbook.xml.rels", fmt.Sprintf("<Relationships><Relationship Id='a' Target='%s'/><Relationship Id='d' Target='/xl/worksheets/sheet4.xml'/></Relationships>", target))
	add("xl/sharedStrings.xml", "<sst><si><t>Hello</t></si><si><r><t>При</t></r><r><t>вет</t></r></si></sst>")
	add("xl/worksheets/sheet1.xml", "<worksheet><sheetData>"+rows+"</sheetData></worksheet>")
	add("xl/worksheets/sheet4.xml", "<worksheet><sheetData><row><c><v>42</v></c></row></sheetData></worksheet>")
	for _, name := range extra {
		add(name, "")
	}
	mustOK(t, z.Close())
	return b.Bytes()
}

const sheetPath = "worksheets/sheet1.xml"

func TestWorkbookCells(t *testing.T) {
	rows := "<row><c t='s'><v>0</v></c><c t='s'><v>1</v></c><c t='inlineStr'><is><t>да</t></is></c><c t='b'><v>1</v></c><c t='b'><v>0</v></c><c><f>1+2</f><v>3</v></c><c t='str'><v>abc</v></c><c t='e'><v>#REF!</v></c></row>"
	b := workbookFixture(t, rows, sheetPath, true, false)
	x, err := parseXLSX(b)
	mustOK(t, err)
	if x.Text != "[Бюджет]\nHello\tПривет\tда\tTRUE\tFALSE\t3\tabc\t#REF!\n[Итоги]\n42\n" || x.TotalRows != 2 || x.ReadRows != 2 || x.Truncated || strings.Join(x.SheetNames, ",") != "Бюджет,Итоги" {
		t.Fatal(x)
	}
	p := filepath.Join(t.TempDir(), "budget.xlsx")
	mustOK(t, os.WriteFile(p, b, 0600))
	a, err := loadAttachment(p)
	mustOK(t, err)
	if a.SheetCount != 2 || a.ReadRows != 2 || a.diskSize != int64(len(b)) {
		t.Fatal(a)
	}
	result, _, err := readDocument(policyOptions{KnownFolders: []string{filepath.Dir(p)}}, p)
	mustOK(t, err)
	if !strings.Contains(result, "Rows: 2/2") || !strings.Contains(result, "Привет") {
		t.Fatal(result)
	}
	c := chatWindow{pendingAttachments: []*attachment{a}}
	body, _, _ := c.composeAttachments("?", &mutationScope{})
	if !strings.Contains(body, "[[CHOICE:") || !strings.Contains(body, "Truncated=false") {
		t.Fatal(body)
	}
}
func TestWorkbookLimits(t *testing.T) {
	for _, tc := range []struct {
		rows        string
		total, read int
	}{
		{"", 0, 0}, {"<row><c r='C1'><v>10</v></c></row>", 1, 1},
		{strings.Repeat("<row/>", 2001), 2001, 2000},
		{"<row>" + strings.Repeat("<c/>", 50001) + "</row><row/>", 2, 0},
		{"<row/><row><c><v>" + strings.Repeat("x", maxToolText) + "</v></c></row><row/>", 3, 1},
	} {
		x, err := parseXLSX(workbookFixture(t, tc.rows, sheetPath, false, false))
		mustOK(t, err)
		if len(x.SheetNames) != 1 || x.TotalRows != tc.total || x.ReadRows != tc.read || x.Truncated != (tc.total > tc.read) || len(x.Text) > maxToolText {
			t.Fatalf("rows %d/%d truncated %t", x.ReadRows, x.TotalRows, x.Truncated)
		}
	}
	extra := make([]string, 508)
	for i := range extra {
		extra[i] = fmt.Sprintf("extra%d", i)
	}
	encrypted := workbookFixture(t, "", sheetPath, false, false)
	encrypted[bytes.Index(encrypted, []byte("PK\x01\x02"))+8] |= 1
	for i, b := range [][]byte{
		encrypted,
		workbookFixture(t, "", sheetPath, false, false, "EncryptedPackage"),
		workbookFixture(t, "", sheetPath, false, false, extra...),
		[]byte("bad"), {0xd0, 0xcf, 0x11, 0xe0}, []byte("EncryptedPackage"),
		workbookFixture(t, "<row>", sheetPath, false, false),
		workbookFixture(t, "", "worksheets/../worksheets/sheet1.xml", false, false),
		workbookFixture(t, strings.Repeat(" ", 90000), sheetPath, false, true),
		workbookFixture(t, strings.Repeat(" ", maxExpanded), sheetPath, false, false),
		workbookFixture(t, strings.Repeat("<x>", 70)+strings.Repeat("</x>", 70), sheetPath, false, false),
		workbookFixture(t, "<row><c t='s'><v>9</v></c></row>", sheetPath, false, false),
	} {
		if _, err := xlsxText(b); err == nil || err.Error() != T("err.workbook") {
			t.Errorf("case %d: %v", i, err)
		}
	}
}
