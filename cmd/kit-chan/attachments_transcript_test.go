//go:build windows

package main

import (
	"testing"
)

func TestParseHistoryAttachments(t *testing.T) {
	clean, atts := parseHistoryAttachments("Объясни что здесь  [экран]")
	if clean != "Объясни что здесь" || len(atts) != 1 || atts[0].kind != "screen" || atts[0].ext != "IMG" {
		t.Fatalf("screen parse = %q %+v", clean, atts)
	}
	if atts[0].clickable() {
		t.Fatal("history screen attachment must not be clickable without in-memory JPEG")
	}

	clean, atts = parseHistoryAttachments("Поправь опечатки  [файл: notes_2026.md]")
	if clean != "Поправь опечатки" || len(atts) != 1 || atts[0].kind != "file" || atts[0].label != "notes_2026.md" || atts[0].ext != "MD" {
		t.Fatalf("file parse = %q %+v", clean, atts)
	}

	clean, atts = parseHistoryAttachments("Сверь документ  [file: report.docx]  [screen]")
	if clean != "Сверь документ" || len(atts) != 2 || atts[0].ext != "DOC" || atts[1].kind != "screen" {
		t.Fatalf("dual parse = %q %+v", clean, atts)
	}
}

type attachTestMeasurer struct{}

func (attachTestMeasurer) lineHeight(int) int32 { return 18 }

func (attachTestMeasurer) measureRunes(s string, _ int) []int32 {
	r := []rune(s)
	xs := make([]int32, len(r)+1)
	for i := range r {
		xs[i+1] = int32((i + 1) * 7)
	}
	return xs
}

func TestTranscriptLayoutAttachmentStrips(t *testing.T) {
	l := transcriptLayout{width: 420, dpi: 96}
	m := attachTestMeasurer{}
	thumb := &dib{W: 4, H: 4, bits: make([]byte, 4*4*4)}
	atts := []entryAttachment{
		{kind: "file", label: "notes_2026.md", ext: "MD", path: `C:\tmp\notes_2026.md`},
		{kind: "screen", label: "Снимок экрана", ext: "IMG", screenRaw: []byte{0xff, 0xd8}, thumb: thumb},
	}
	l.addWithAttachments(m, eYou, "Разбери эти материалы", "", "", "", atts)
	if len(l.bubbles) != 1 || len(l.bubbles[0].attachRects) != 2 {
		t.Fatalf("expected 2 attachment rects, got %+v", l.bubbles)
	}
	b := l.bubbles[0]
	if b.attachRects[0].Top < b.rect.Top || b.attachRects[1].Top <= b.attachRects[0].Bottom {
		t.Fatalf("invalid attachment vertical layout: bubble=%+v rects=%+v", b.rect, b.attachRects)
	}
	if len(l.lines) == 0 || l.lines[0].rect.Top <= b.attachRects[1].Bottom {
		t.Fatalf("caption text must sit below attachment strips: lines=%+v rects=%+v", l.lines, b.attachRects)
	}
	if bi, ai, ok := l.hitTestAttachment(b.attachRects[1].Left+4, b.attachRects[1].Top+4); !ok || bi != 0 || ai != 1 {
		t.Fatalf("hitTestAttachment = (%d,%d,%v), want (0,1,true)", bi, ai, ok)
	}
	// Verify drawThumbRounded writes smooth pixels without panicking.
	cv := newAACanvas(60, 40, aaColor{255, 255, 255})
	for i := 0; i < len(thumb.bits); i += 4 {
		thumb.bits[i+0], thumb.bits[i+1], thumb.bits[i+2], thumb.bits[i+3] = 200, 120, 40, 255
	}
	cv.drawThumbRounded(4, 4, 44, 28, 5, thumb, aaColor{213, 227, 245})
	mid := (18*cv.w + 26) * 4
	if cv.bits[mid+0] != 200 || cv.bits[mid+1] != 120 || cv.bits[mid+2] != 40 {
		t.Fatalf("center thumb pixel = (%d,%d,%d), want (200,120,40)", cv.bits[mid+0], cv.bits[mid+1], cv.bits[mid+2])
	}
}
