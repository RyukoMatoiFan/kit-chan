package main

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func zipDocument(t *testing.T, xml string, method uint16, extra int) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, err := w.CreateHeader(&zip.FileHeader{Name: "word/document.xml", Method: method})
	mustOK(t, err)
	_, err = f.Write([]byte(xml))
	mustOK(t, err)
	for i := 0; i < extra; i++ {
		_, err = w.Create(fmt.Sprint(i))
		mustOK(t, err)
	}
	mustOK(t, w.Close())
	return b.Bytes()
}
func TestDocxLimitsAndText(t *testing.T) {
	xml := "<w:document><w:p><w:t>First</w:t></w:p><w:p><w:t>Second</w:t><w:tab/><w:t>+7 999 123 45 67</w:t></w:p><w:tr><w:tc><w:p><w:t>A</w:t></w:p></w:tc><w:tc><w:p><w:t>B</w:t></w:p></w:tc></w:tr></w:document>"
	s, err := docxText(zipDocument(t, xml, zip.Deflate, 0))
	mustOK(t, err)
	if s != "First\nSecond\t[redacted]\nA\tB" {
		t.Fatal(s)
	}
	for _, b := range [][]byte{zipDocument(t, strings.Repeat("x", 70000), zip.Deflate, 0), zipDocument(t, strings.Repeat("x", maxExpanded+1), zip.Store, 0), zipDocument(t, xml, zip.Store, 512)} {
		if _, err = docxText(b); err == nil {
			t.Fatal("accepted oversized archive")
		}
	}
}
func samplePDF(text string, compressed bool) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	dict := ""
	if compressed {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		w.Write([]byte(text))
		w.Close()
		text = z.String()
		dict = "/Filter /FlateDecode"
	}
	objects := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 160 200] /Contents 4 0 R /Resources << >> >>", fmt.Sprintf("<< /Length %d %s >>\nstream\n%s\nendstream", len(text), dict, text)}
	offsets := []int{}
	for i, s := range objects {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, s)
	}
	pos := b.Len()
	b.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", pos)
	return b.Bytes()
}
func TestPDFTextAndBounds(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		s, err := pdfText(samplePDF("BT (foo\\(bar\\)) Tj [(te) -100 <7374>] TJ <FEFF04100411> ' 1 2 (end\\041) \" (ИНН 1234567890) Tj ET", compressed))
		mustOK(t, err)
		if s != "foo(bar)\ntest\nАБ\nend!\n[redacted]" {
			t.Fatal(s)
		}
	}
	if _, err := pdfText(samplePDF(strings.Repeat("a", maxExpanded+1), true)); err == nil {
		t.Fatal("flate bomb")
	}
}
func TestPDFConsent(t *testing.T) {
	p, d := fixture(t)
	path := filepath.Join(d, "scan.pdf")
	b := samplePDF("0 0 32 32 re f", false)
	putFile(t, path, string(b))
	s, actions, err := readDocument(p, path)
	mustOK(t, err)
	if !strings.Contains(s, "1–3") || actions[0].kind != "scan" || !strings.Contains(actions[0].label, "scan.pdf") {
		t.Fatal(s)
	}
	call := safetyCall(t, "read_document", map[string]string{"path": path})
	runner := newFSAgentRunner(safetyModel(t, "ignored", []toolCall{call}), &undoEngine{Policy: p})
	out, err := runner.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "read"})
	mustOK(t, err)
	if !strings.Contains(out.Reply, T("doc.scan")) || len(out.localActions) == 0 || out.localActions[0].kind != "scan" {
		t.Fatal(out.Reply)
	}
	c := chatWindow{}
	choice := c.issueLocal(actions[0])
	a, ok := c.consumeLocal(choice.Action)
	if !ok {
		t.Fatal("consent")
	}
	if _, ok = c.consumeLocal(choice.Action); ok {
		t.Fatal("replay")
	}
	putFile(t, path, "changed")
	if _, err = a.render(p); err == nil {
		t.Fatal("substitution")
	}
}
func TestPDFNativePreview(t *testing.T) {
	pages, err := renderPDF(samplePDF("0 0 32 32 re f", false))
	if err != nil {
		t.Skip("Windows.Data.Pdf unavailable", err)
	}
	if len(pages) != 1 || pages[0].W < 1 || pages[0].H < 1 {
		t.Fatal("page")
	}
}
func TestDocumentOpenPolicy(t *testing.T) {
	p, d := fixture(t)
	for _, ext := range strings.Fields("PDF docx xlsx txt md jpg png") {
		if !canOpenDocument("file." + ext) {
			t.Fatal(ext)
		}
	}
	for _, ext := range strings.Fields("exe bat ps1 cmd js vbs lnk html svg msi") {
		path := filepath.Join(d, "file."+ext)
		if canOpenDocument(path) {
			t.Fatal(ext)
		}
	}
	for _, path := range []string{filepath.Join(d, "password.pdf"), filepath.Join(d+"-outside", "file.pdf")} {
		putFile(t, path, "x")
		if (localAction{kind: "open", path: path}).openFile(p, 0) == nil {
			t.Fatal(path)
		}
		if _, _, err := readDocument(p, path); err == nil {
			t.Fatal(path)
		}
	}
}
