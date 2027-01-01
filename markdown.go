package main

import (
	"strings"
	"unicode"
)

// Keep formatting until layout. Private control tags never become runs.
func markdownReply(s string) string { return strings.TrimSpace(stripReplyMarkers(s)) }

type mdBlock struct {
	text                 string
	styles               []int // one per visible rune, nil for a uniform style
	marker               int
	heading, quote, code bool
}

func entryVisibleText(e entry) string {
	if e.kind != eKit {
		return e.text
	}
	blocks := parseMarkdown(e.text)
	var out strings.Builder
	for i, b := range blocks {
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(b.text)
	}
	return out.String()
}

func parseMarkdown(text string) []mdBlock {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var blocks []mdBlock
	for i := 0; i < len(lines); i++ {
		s := lines[i]
		if strings.HasPrefix(s, "```") {
			start := i + 1
			for i = start; i < len(lines) && strings.TrimSpace(lines[i]) != "```"; i++ {
			}
			blocks = append(blocks, mdBlock{text: strings.Join(lines[start:i], "\n"), code: true})
			continue
		}
		var b mdBlock
		base := bodyStyle
		switch {
		case strings.HasPrefix(s, "# "), strings.HasPrefix(s, "## "), strings.HasPrefix(s, "### "):
			b.heading = true
			base = headingStyle
			s = s[strings.IndexByte(s, ' ')+1:]
		case strings.HasPrefix(s, "> "):
			b.quote = true
			s = s[2:]
		case strings.HasPrefix(s, "- "), strings.HasPrefix(s, "* "), strings.HasPrefix(s, "• "):
			b.marker = 2
		default:
			n := 0
			for n < len(s) && s[n] >= '0' && s[n] <= '9' {
				n++
			}
			if n > 0 && strings.HasPrefix(s[n:], ". ") {
				b.marker = n + 2
			}
		}
		r := []rune(s)
		out := append([]rune(nil), r[:b.marker]...)
		b.styles = make([]int, b.marker)
		word := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' }
		for j := b.marker; j < len(r); {
			start, end, next, style := j, j+1, j+1, base
			ch := r[j]
			if ch == '*' || ch == '_' || ch == '`' {
				n := 1
				if ch != '`' {
					for j+n < len(r) && r[j+n] == ch {
						n++
					}
				}
				end = j + n
				next = end
				valid := ch != '_' || n == 2 && (j == 0 || !word(r[j-1]))
				if valid && n <= 3 && end < len(r) && (ch == '`' || !unicode.IsSpace(r[end])) {
					for k := end; k < len(r); k++ {
						if r[k] != ch {
							continue
						}
						stop := k + 1
						for stop < len(r) && r[stop] == ch {
							stop++
						}
						if stop-k == n && k > end && (ch == '`' || !unicode.IsSpace(r[k-1])) && (ch != '_' || stop == len(r) || !word(r[stop])) {
							start, end, next = j+n, k, stop
							style = []int{0, italicStyle, boldStyle, boldItalicStyle}[n]
							if ch == '`' {
								style = codeStyle
							}
							break
						}
						k = stop - 1
					}
				}
			}
			out = append(out, r[start:end]...)
			for k := start; k < end; k++ {
				b.styles = append(b.styles, style)
			}
			j = next
		}
		b.text = string(out)
		blocks = append(blocks, b)
	}
	return blocks
}
