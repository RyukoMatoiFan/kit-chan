package main

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func TestTextFormatRoundTrip(t *testing.T) {
	if len(cpRunes) != 128 {
		t.Fatal(len(cpRunes))
	}
	const cp = "\xcf\xf0\xe8\xe2\xe5\xf2"
	for _, tc := range []struct {
		name, raw, want, enc string
		bom                  bool
	}{
		{"u.txt", "привет", "привет", "utf8", false},
		{"bom.md", "\uFEFFПривет\r\n", "Привет\r\n", "utf8", true},
		{"le.txt", "\xff\xfe\x10\x04\x3d\xd8\x00\xde", "А😀", "utf16le", true},
		{"be.txt", "\xfe\xff\x04\x10", "А", "utf16be", true},
		{"legacy.txt", cp + "\r\n", "Привет\r\n", "cp1251", false},
		{"legacy.csv", cp + ",12\n", "Привет,12\n", "cp1251", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			p := filepath.Join(d, tc.name)
			writeFile(t, p, tc.raw)
			a, err := loadAttachment(p)
			mustOK(t, err)
			if a.text != tc.want || a.encoding != tc.enc || a.hasBOM != tc.bom || a.lowConfidence || a.diskSize != int64(len(tc.raw)) || a.isCRLF != strings.Contains(tc.want, "\r\n") {
				t.Fatal(a)
			}
			if a.encoding == "cp1251" && a.diskSize == int64(len(a.text)) {
				t.Fatal("decoded length used as file size")
			}
			got, err := readToolText(policyOptions{KnownFolders: []string{d}}, p)
			mustOK(t, err)
			if got != tc.want {
				t.Fatal(got)
			}
			src := copyFormat{a.name, a.textFormat}
			dst := filepath.Join(d, "other.txt")
			text := strings.ReplaceAll(a.text, "\r\n", "\n")
			mustOK(t, src.writeCopy(dst, text))
			if err := src.writeCopy(p, "overwrite"); err == nil {
				t.Fatal("overwrote source")
			}
			edited, err := editContent(p, []byte(text), true)
			mustOK(t, err)
			if string(edited) != tc.raw {
				t.Errorf("edit %x", edited)
			}
			for _, path := range []string{p, dst} {
				b, err := os.ReadFile(path)
				mustOK(t, err)
				if string(b) != tc.raw {
					t.Errorf("bytes %x", b)
				}
			}
			if a.encoding == "cp1251" {
				if _, err := editContent(p, []byte("😀"), true); err == nil {
					t.Fatal("lossy edit")
				}
				changed, err := editContent(p, []byte("Привет!"), true)
				mustOK(t, err)
				if string(changed) != cp+"!" {
					t.Fatal("changed format")
				}
			}
		})
	}
	for _, raw := range []string{"abc\x00", "\x01\x02\x03", "\xff\xfe\x00", "\xfe\xff\xd8\x00", "\x98", "\xef\xbb\xbf\xff"} {
		if _, _, err := decodeText([]byte(raw)); err == nil {
			t.Errorf("accepted %x", raw)
		}
	}
}
func TestPendingFilesAndSend(t *testing.T) {
	c := hiddenChat(t)
	d := t.TempDir()
	var requests chan string
	c.client, requests = localModel(t, func(int) (int, string) { return 200, okReply("edited") })
	c.ks = &keyStore{path: filepath.Join(d, "fixture.dat")}
	mustOK(t, c.ks.save("fixture-local-test"))
	c.attachHistoryStore(&historyStore{path: filepath.Join(d, "history.json")})
	var paths []string
	for _, name := range []string{"a.txt", "b.csv", "c.md", "d.pdf", "e.docx", "f.txt", "bad.xlsx", "photo.jpg"} {
		paths = append(paths, filepath.Join(d, name))
	}
	for i, b := range [][]byte{[]byte("\xdf"), []byte("b,2"), []byte("third"), samplePDF("BT (fourth) Tj ET", false), zipDocument(t, "<document><p><t>fifth</t></p></document>", zip.Store, 0), []byte("extra"), []byte("bad"), testScreenJPEG(t)} {
		mustOK(t, os.WriteFile(paths[i], b, 0600))
	}
	c.attachPaths(paths[:1])
	if len(c.files()) != 1 || !c.files()[0].lowConfidence || c.entries[len(c.entries)-1].text != T("chat.legacy") {
		t.Fatal("missing note")
	}
	c.attachPaths(paths[1:2])
	if len(c.files()) != 2 {
		t.Fatal("second drop")
	}
	c.clearAttach()
	c.attachPaths([]string{paths[0], paths[6], paths[1], paths[2], d})
	if len(c.files()) != 3 || c.files()[2].path != paths[2] {
		t.Fatal("partial drop")
	}
	c.attachPaths(paths[3:4])
	if len(c.files()) != 4 {
		t.Fatal("fourth file")
	}
	c.attachPaths(paths[4:6])
	if len(c.files()) != 5 || c.files()[4].path != paths[4] || c.entries[len(c.entries)-1].text != T("chat.file_limit") {
		t.Fatal("limit")
	}
	c.attachPaths(paths[7:])
	if len(c.pendingAttachments) != 6 || c.imageAttachment().fromScreen || c.screenPreview == nil {
		t.Fatal("image")
	}
	scope := &mutationScope{}
	body, shown, atts := c.composeAttachments("question", scope)
	clean, parsed := parseHistoryAttachments(shown)
	if !slices.Equal(scope.selected, append(slices.Clone(paths[:5]), paths[7])) || strings.Count(body, "<<FILE name=") != 5 || len(atts) != 6 || clean != "question" || len(parsed) != 6 || parsed[5].kind != "image" {
		t.Fatalf("payload %q %q %+v", body, shown, parsed)
	}
	setWindowText(c.hInput, "question")
	c.doSend()
	if len(c.pendingAttachments) != 0 || c.screenPreview != nil {
		t.Fatal("pending after send")
	}
	testPumpUntil(t, func() bool { return !c.busy })
	var request string
	select {
	case request = <-requests:
	default:
		t.Fatal("missing request")
	}
	if !strings.Contains(request, "image_url") || !strings.Contains(request, "fifth") || !strings.Contains(request, "third") {
		t.Fatal("incomplete request")
	}
	if c.lastKitReply() != "edited" || len(c.history) < 2 || strings.Contains(c.history[0].Content, "<<FILE") {
		t.Fatal("history", c.lastKitReply())
	}
	_, parsed = parseHistoryAttachments(c.history[0].Content)
	if len(parsed) != 6 {
		t.Fatal(parsed)
	}
	c.resetConversation()
	c.attachPaths(paths[:1])
	c.doSend()
	testPumpUntil(t, func() bool { return !c.busy })
	if i := c.latestKit(); i < 0 || c.entries[i].copySource == nil || c.entries[i].copySource.encoding != "cp1251" {
		t.Fatal("lost reply format")
	}
}
func TestPendingPrivacy(t *testing.T) {
	old := i18n.Language()
	defer i18n.SetLanguage(old)
	i18n.SetLanguage("ru")
	c := hiddenChat(t)
	f := &attachment{name: "file.txt"}
	x := &attachment{name: "book.xlsx", SheetCount: 3}
	img := &attachment{jpeg: []byte{1}}
	screen := &attachment{jpeg: []byte{1}, fromScreen: true}
	for _, tc := range []struct {
		input string
		atts  []*attachment
		want  string
	}{
		{"", nil, "На этом компьютере"}, {T("scam.shared"), nil, "На этом компьютере"}, {"hello", nil, "ИИ получит текст"},
		{"", []*attachment{f}, "ИИ получит файл"}, {"?", []*attachment{x}, "ИИ получит файл"},
		{"", []*attachment{img}, "ИИ получит изображение"}, {"", []*attachment{screen}, "ИИ получит снимок экрана"},
		{"", []*attachment{screen, f}, "ИИ получит файл и снимок экрана"},
		{"", []*attachment{x, img}, "ИИ получит файл и изображение"},
		{"", []*attachment{f, f, screen}, "ИИ получит данные из 2 файлов и снимок экрана"},
		{"?", []*attachment{f, img, f, x}, "ИИ получит данные из 3 файлов и изображение"},
		{"", []*attachment{f, f, f, x}, "ИИ получит данные из 4 файлов"},
		{"", []*attachment{f, f, f, f, x}, "ИИ получит данные из 5 файлов"},
	} {
		setWindowText(c.hInput, tc.input)
		c.pendingAttachments = tc.atts
		if got := c.privacyLabel(); got != tc.want {
			t.Errorf("%q want %q", got, tc.want)
		}
	}
	if x.caption() != "book.xlsx · 3 листа" {
		t.Fatal(x.caption())
	}
}
func TestPendingPicker(t *testing.T) {
	for _, tc := range []struct {
		in  string
		out []string
	}{
		{"C:\\dir\\a.txt\x00\x00", []string{"C:\\dir\\a.txt"}},
		{"C:\\dir\x00a.txt\x00б.xlsx\x00\x00", []string{"C:\\dir\\a.txt", "C:\\dir\\б.xlsx"}},
		{"C:\\\x00a.txt\x00\x00", []string{"C:\\a.txt"}},
	} {
		if got := parseOpenFileNameMulti(utf16.Encode([]rune(tc.in))); !slices.Equal(got, tc.out) {
			t.Fatal(got)
		}
	}
	short := middleEllipsisFilename("Отчёт по расходам за декабрь.xlsx", 25)
	if !strings.HasSuffix(short, "декабрь.xlsx") || !strings.Contains(short, "…") || utf8.RuneCountInString(short) != 25 {
		t.Fatal(short)
	}
	if !isSupportedImageExt(".webp") {
		t.Fatal("WebP missing")
	}
	if _, err := decodeImageBytes([]byte("RIFFxxxxWEBP"), ".webp"); err == nil || err.Error() != T("err.webp") {
		t.Fatal(err)
	}
	if !bytes.Contains([]byte(string(utf16.Decode(bubbleFileFilter()))), []byte("*.csv;*.pdf;*.docx;*.xlsx")) {
		t.Fatal("filter")
	}
}

func TestTextFormatEditAndUndo(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"\xcf\xf0\xe8\xe2\xe5\xf2\r\n", "\xca\xee\xef\xe8\xff\r\n"},
		{"\uFEFFПривет\r\n", "\uFEFFКопия\r\n"},
	} {
		e, d, _ := newLedger(t)
		p := filepath.Join(d, "table.csv")
		writeFile(t, p, tc.raw)
		ops, err := mutationOps("edit_text_file", e.Policy, fsArguments{Path: p, Text: "Копия\n"})
		mustOK(t, err)
		m, err := e.ExecuteBatch(ops)
		mustOK(t, err)
		b, err := os.ReadFile(p)
		mustOK(t, err)
		if string(b) != tc.want {
			t.Fatalf("incorrect edit %x", b)
		}
		_, err = e.Restore(m.TxID)
		mustOK(t, err)
		b, err = os.ReadFile(p)
		mustOK(t, err)
		if string(b) != tc.raw {
			t.Fatal("restore changed bytes")
		}
	}
}
