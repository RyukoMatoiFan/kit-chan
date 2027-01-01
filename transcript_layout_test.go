//go:build windows

package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

type fixedTranscript int32

func (m fixedTranscript) lineHeight(style int) int32 { return int32(m) * 2 }

func (m fixedTranscript) measureRunes(s string, style int) []int32 {
	xs := []int32{0}
	for _, r := range s {
		w := int32(m)
		if r == 'i' {
			w /= 2
		}
		xs = append(xs, xs[len(xs)-1]+w)
	}
	return xs
}

func TestExternalSpeechLayout(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144, 192} {
		l := transcriptLayout{dpi: dpi, width: 180 * dpi / 96}
		for _, text := range []string{"Hi", strings.Repeat("Long text ", 30)} {
			l.add(fixedTranscript(l.px(8)), eKit, text, "", "", "")
			b := l.bubbles[len(l.bubbles)-1]
			r := b.speechRect
			if r.Left != b.rect.Right+l.px(6) || r.Right > l.width-l.px(14) || r.w() != l.px(32) || r.h() != r.w() || r.Bottom != b.rect.Bottom-l.px(2) {
				t.Fatal(dpi, b.rect, r)
			}
			if b.rect.Bottom != l.lines[len(l.lines)-1].rect.Bottom+l.px(9) {
				t.Fatal("inner footer")
			}
		}
	}
}
func checkTranscriptBounds(t *testing.T, l *transcriptLayout) {
	t.Helper()
	var bottom int32
	for i, b := range l.bubbles {
		if b.rect.Left < 0 || b.rect.Right > l.width-l.px(12) || b.rect.Top < bottom {
			t.Fatalf("bubble %d out of bounds at %d: %v", i, l.dpi, b.rect)
		}
		bottom = b.rect.Bottom
		for _, label := range b.labels {
			if label.rect.Right > l.width-l.px(12) || label.rect.Top >= b.divider && b.divider > 0 && label.rect.Right > b.rect.Right {
				t.Fatal(label)
			}
			if b.undoRect.w() > 0 && label.rect.Bottom > b.undoRect.Top && label.rect.Top < b.undoRect.Bottom && label.rect.Right > b.undoRect.Left {
				t.Fatal("receipt overlaps button")
			}
		}
	}
	for _, line := range l.lines {
		b := l.bubbles[line.entryIdx].rect
		if len(line.charX) != utf8.RuneCountInString(line.text)+1 || line.charX[0] != 0 || line.charX[len(line.charX)-1] != line.rect.w() || line.rect.Left < b.Left || line.rect.Right > b.Right || line.rect.Top < b.Top || line.rect.Bottom > b.Bottom {
			t.Fatalf("line outside %v: %+v", b, line)
		}
		for i, x := range line.charX[1:] {
			if x < line.charX[i] {
				t.Fatal("non-monotone")
			}
		}
	}
}

func TestTranscriptWrapAndUndo(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144} {
		l := transcriptLayout{dpi: dpi}
		l.width = l.px(430)
		m := fixedTranscript(l.px(8))
		path := "C:" + "\\Users\\Имя\\" + strings.Repeat("VeryLongPathWithoutSpaces", 24) + ".txt"
		url := "https://test.invalid/" + strings.Repeat("abc-", 60) + strings.Repeat("Z", 180)
		l.add(m, eYou, path, "— Сегодня —", "", "")
		l.add(m, eKit, url, "", "✓ Создала папку «Фото»", "↶ Вернуть")
		l.add(m, eErr, "Ошибка: текст\nподробности", "", "", "")
		l.splitPrefix(8)
		errLine := l.lines[l.bubbles[2].first]
		if errLine.startRune != 0 || errLine.text != "текст" {
			t.Fatal(errLine)
		}
		l.add(m, eMeta, "Готово", "", "", "")
		checkTranscriptBounds(t, &l)
		var got [2]string
		for _, line := range l.lines {
			if line.entryIdx < 2 {
				got[line.entryIdx] += line.text
			}
		}
		if got != [2]string{path, url} {
			t.Fatal("lost text")
		}
		b := l.bubbles[1].undoRect
		if i, ok := l.hitTestUndo(b.Left, b.Top); !ok || i != 1 {
			t.Fatal(b)
		}
		if _, ok := l.hitTestUndo(b.Right, b.Top); ok {
			t.Fatal("outside button")
		}
		l.truncate(1)
		l.add(m, eKit, url, "", "↺ Возвращено", "")
		if _, ok := l.hitTestUndo(b.Left, b.Top); ok || l.bubbles[1].undoRect != (rect{}) {
			t.Fatal("still clickable")
		}
	}
}

func TestTranscriptHitAndSelection(t *testing.T) {
	l := transcriptLayout{width: 360, dpi: 96}
	entries := []entry{{kind: eKit, text: "Привет i🐈\nnext"}, {kind: eYou, text: "yes"}, {kind: eKit, text: "ответ"}}
	for _, e := range entries {
		l.add(fixedTranscript(8), e.kind, e.text, "", "", "")
	}
	for _, line := range l.lines {
		for k, x := range line.charX {
			i, n, ok := l.hitTestText(line.rect.Left+x, line.rect.Top+1)
			if !ok || i != line.entryIdx || n != line.startRune+k {
				t.Fatal(i, n, line)
			}
		}
	}
	if i, k, _ := l.hitTestText(900, -5); i != 0 || k != 0 {
		t.Fatal(i, k)
	}
	if i, k, _ := l.hitTestText(-5, l.contentH); i != 2 || k != 5 {
		t.Fatal(i, k)
	}
	if got := extractSelectedText(entries, textPos{0, 1}, textPos{0, 4}); got != "рив" {
		t.Fatal(got)
	}
	if got := extractSelectedText(entries, textPos{2, 2}, textPos{0, 8}); got != "🐈\r\nnext\r\nyes\r\nот" {
		t.Fatal(got)
	}
	for _, s := range []string{"Привет", "Hello_123"} {
		if a, b := wordBounds("!"+s+"?", 3); a != 1 || b != 1+utf8.RuneCountInString(s) {
			t.Fatal(a, b)
		}
	}
	if a, b := paragraphBounds("x\nabc\r\ny", 3); a != 2 || b != 5 {
		t.Fatal(a, b)
	}
}

func TestTranscriptScroll(t *testing.T) {
	l := transcriptLayout{width: 400, dpi: 120}
	s := transcriptScroll{followTail: true}
	for _, v := range [][2]int32{{40, 300}, {500, 300}, {650, 300}, {650, 120}} {
		s.resize(v[0], v[1])
		if s.distToBottom() != 0 || s.scrollY != s.maxScroll() {
			t.Fatal(s)
		}
	}
	thumb := s.thumbRect(&l)
	if thumb.Bottom != 120 || thumb.h() != 30 || thumb.w() != l.px(6) || s.dragPosition(thumb.Top, thumb.h()) != s.maxScroll() {
		t.Fatal(thumb)
	}
	s.userScroll(77)
	s.resize(2000, 110)
	if s.followTail || s.scrollY != 77 {
		t.Fatal(s)
	}
}

func TestChoiceLayout(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144} {
		l := transcriptLayout{dpi: dpi}
		l.width = l.px(330)
		m := fixedTranscript(l.px(8))
		s := transcriptScroll{followTail: true}
		l.add(m, eKit, "Ready?", "", "Saved", "↶ Вернуть")
		s.resize(l.contentH, l.px(50))
		l.truncate(0)
		choices := []replyChoice{{"Да, проверь", ""}, {strings.Repeat("Long ", 20), ""}, {"Открыть", ""}, {"Позже", ""}}
		l.add(m, eKit, "Ready?", "", "Saved", "↶ Вернуть", choices...)
		s.resize(l.contentH, l.px(50))
		b := l.bubbles[0]
		checkTranscriptBounds(t, &l)
		if s.distToBottom() != 0 || len(b.choiceRects) != 4 || b.choiceKinds[0] != choicePrimary || b.choiceKinds[3] != choiceNegative {
			t.Fatal(dpi, b.choiceRects, b.choiceKinds)
		}
		if len(b.choiceLines[1]) != 2 || b.choiceRects[1].h() <= b.choiceRects[0].h() {
			t.Fatalf("dpi=%d expected 2-line wrap for long choice, got lines=%v rects=%v", dpi, b.choiceLines[1], b.choiceRects)
		}
		if b.choiceRects[1].Top <= b.choiceRects[0].Bottom || b.choiceRects[2].Top <= b.choiceRects[1].Bottom || b.choiceRects[2].Top != b.choiceRects[3].Top {
			t.Fatal(dpi, b.choiceRects)
		}
		if b.choiceRects[0].Top-b.undoRect.Bottom < l.px(10) {
			t.Fatalf("dpi=%d expected >=10px gap below undo receipt, got %d", dpi, b.choiceRects[0].Top-b.undoRect.Bottom)
		}
		for j, r := range b.choiceRects {
			i, k, ok := l.hitTestChoice(r.Left+1, r.Top+1)
			if !ok || i != 0 || k != j || r.Right > b.rect.Right || r.Bottom > b.rect.Bottom || r.Top <= b.undoRect.Bottom {
				t.Fatal(dpi, j, r)
			}
		}
		if _, _, ok := l.hitTestChoice(b.undoRect.Left, b.undoRect.Top); ok {
			t.Fatal("undo hit")
		}
	}
}
