package main

import (
	"strings"
	"testing"
)

func TestMarkdownVisible(t *testing.T) {
	for _, p := range [][2]string{
		{"# A\n## B\n### C", "A\nB\nC"},
		{"**жирный** __да__ *а* ***б*** `a*b*c`", "жирный да а б a*b*c"},
		{"- a\n* b\n• c\n12. **d**\n> e", "- a\n* b\n• c\n12. d\ne"},
		{"```go\n**x**\n  a\n```\nend", "**x**\n  a\nend"},
		{"```cmd\r\nchkdsk C:", "chkdsk C:"},
		{"**текст", "**текст"}, {"", ""}, {"\n\n", "\n\n"},
		{"https://host/foo_bar_baz/a__b__c", "https://host/foo_bar_baz/a__b__c"},
	} {
		if got := entryVisibleText(entry{kind: eKit, text: p[0]}); got != p[1] {
			t.Errorf("%q => %q want %q", p[0], got, p[1])
		}
		for _, kind := range []int{eYou, eTopicBanner} {
			if entryVisibleText(entry{kind: kind, text: p[0]}) != p[0] {
				t.Fatal(kind)
			}
		}
	}
	b := parseMarkdown("# H\n> Q\n1. A\n```\nx\n```")
	if !b[0].heading || !b[1].quote || b[2].marker != 3 || !b[3].code {
		t.Fatal(b)
	}
	for i, s := range strings.Split("**a** *b* ***c*** `d` __e__", " ") {
		if parseMarkdown(s)[0].styles[0] != []int{boldStyle, italicStyle, boldItalicStyle, codeStyle, boldStyle}[i] {
			t.Fatal(s)
		}
	}
}

func TestMarkdownWrap(t *testing.T) {
	for _, dpi := range []int32{96, 144, 192} {
		l := transcriptLayout{dpi: dpi}
		l.width = l.px(210)
		m := fixedTranscript(l.px(8))
		code := strings.Repeat("a*b🎄", 70)
		l.add(m, eKit, "1. **один** два три четыре пять шесть семь\n```txt\n"+code, "", "", "")
		checkTranscriptBounds(t, &l)
		if l.lines[1].rect.Left-l.lines[0].rect.Left != l.px(8)*3 {
			t.Fatal("hanging indent", l.lines[:2])
		}
		card := l.bubbles[0].cards[0]
		var body strings.Builder
		for _, line := range l.lines {
			if line.style == codeStyle {
				if line.rect.Top < card.copyBtnRect.Bottom || line.rect.Bottom > card.codeBlockRect.Bottom {
					t.Fatal(card, line)
				}
				body.WriteString(line.text)
			}
		}
		if body.String() != code || card.body != code {
			t.Fatal("lost open code")
		}
	}
}
