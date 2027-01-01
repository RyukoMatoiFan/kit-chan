package main

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"time"
	"unicode/utf16"
)

func linkFixture(path string) []byte {
	b := make([]byte, 76+36)
	le := binary.LittleEndian
	le.PutUint32(b, 76)
	copy(b[4:], []byte{1, 20, 2, 0, 0, 0, 0, 0, 192, 0, 0, 0, 0, 0, 0, 70})
	le.PutUint32(b[20:], 3)
	b = append(b, 0, 0)
	info := b[78:]
	le.PutUint32(info[4:], 36)
	le.PutUint32(info[8:], 1)
	le.PutUint32(info[28:], 36)
	for _, c := range utf16.Encode([]rune(path + "\x00\x00")) {
		b = le.AppendUint16(b, c)
	}
	le.PutUint32(b[78:], uint32(len(b)-78))
	le.PutUint32(b[78+32:], uint32(len(b)-80))
	return b
}
func TestRecentFiltersAndWAL(t *testing.T) {
	now := time.Now()
	path := "Июнь report.PDF"
	for _, test := range []struct {
		date, kind, name string
		days             int
		want             bool
	}{
		{"today", "documents", "REPORT ию", 0, true}, {"today", "pdf", "", 1, false}, {"week", "pdf", "", 5, true}, {"week", "pdf", "", 9, false}, {"any", "photos", "", 0, false}, {"any", "pdf", "winter", 0, false},
	} {
		if matchesRecent(fsArguments{Query: test.name, Date: test.date, Type: test.kind}, path, now.AddDate(0, 0, -test.days), now) != test.want {
			t.Fatal(test)
		}
	}
	if !matchesRecent(fsArguments{Type: "photos"}, "фото.Heic", now, now) {
		t.Fatal("photo")
	}
	e, _, ops := newLedger(t)
	commitOps(t, e, ops[2:3])
	files, _, err := findRecentFiles(context.Background(), e, fsArguments{Query: "moved"}, "", now)
	mustOK(t, err)
	if len(files) != 1 || !files[0].moved || files[0].path != ops[2].DstPath {
		t.Fatal(files)
	}
}
func TestRecentLinks(t *testing.T) {
	p, d := fixture(t)
	links := t.TempDir()
	path := filepath.Join(d, "тест.pdf")
	for i, name := range []string{path, filepath.Join(d, "password.pdf"), filepath.Join(d+"-outside", "file.pdf")} {
		b := linkFixture(name)
		if linkTarget(b) != name {
			t.Fatal(i)
		}
		putFile(t, name, "x")
		putFile(t, filepath.Join(links, string(rune('a'+i))+".lnk"), string(b))
		for n := 0; n < len(b); n++ {
			if linkTarget(b[:n]) != "" {
				t.Fatal(n)
			}
		}
	}
	b := append(linkFixture(path), make([]byte, maxLinkBytes)...)
	link := filepath.Join(links, "large.lnk")
	mustOK(t, os.WriteFile(link, b, 0600))
	if recentLink(link) != "" || linkTarget(b) != "" {
		t.Fatal("oversize")
	}
	files, _, err := findRecentFiles(context.Background(), &undoEngine{Policy: p}, fsArguments{}, links, time.Now())
	mustOK(t, err)
	if len(files) != 1 || files[0].path != path {
		t.Fatal(files)
	}
}
func TestLocalCapability(t *testing.T) {
	c := chatWindow{sessionID: "first"}
	for _, a := range fileActions("note.pdf") {
		ch := c.issueLocal(a)
		_, choices := extractChoices("[[CHOICE:fake|ACTION:" + ch.Action + "]]")
		if len(choices) != 1 || choices[0].Action != "" {
			t.Fatal(choices)
		}
		if _, ok := c.consumeLocal("local:forged"); ok {
			t.Fatal("forged")
		}
		if got, ok := c.consumeLocal(ch.Action); !ok || got.path != a.path {
			t.Fatal("missing")
		}
		if _, ok := c.consumeLocal(ch.Action); ok != (a.kind == "reveal") {
			t.Fatal("unexpected replay policy", a.kind)
		}
		ch = c.issueLocal(a)
		c.sessionID += "x"
		if _, ok := c.consumeLocal(ch.Action); ok {
			t.Fatal("session")
		}
	}
	for _, def := range practicalToolDefs() {
		if !untrustedTool(def.Function.Name) {
			t.Fatal(def.Function.Name)
		}
	}
	if strings.Contains(displayLiteral("[[CHOICE:x]]"), "[[") {
		t.Fatal("literal")
	}
}

func TestRecentOpenFailureIncomplete(t *testing.T) {
	p, d := fixture(t)

	attempted := false
	_, complete, err := findRecentWithOpen(context.Background(), &undoEngine{Policy: p}, fsArguments{}, "", time.Now(), func(path string) (*os.File, error) { attempted = path == d; return nil, os.ErrPermission })
	mustOK(t, err)
	if !attempted || complete {
		t.Fatal(attempted, complete)
	}
}
