package main

import (
	"sort"
	"strings"
	"sync"
	"unicode"
)

const (
	bodyStyle = iota
	smallStyle
	buttonStyle
	boldStyle
	italicStyle
	boldItalicStyle
	codeStyle
	headingStyle
	styleCount
)

type transcriptMeasurer interface {
	lineHeight(int) int32
	measureRunes(string, int) []int32
}

type textPos struct{ entryIdx, runeIdx int }

func (a textPos) before(b textPos) bool {
	return a.entryIdx < b.entryIdx || a.entryIdx == b.entryIdx && a.runeIdx < b.runeIdx
}

func wordBounds(s string, i int) (int, int) {
	r := []rune(s)
	if len(r) == 0 {
		return 0, 0
	}
	i = max(0, min(i, len(r)-1))
	word := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' }
	a, b := i, i+1
	if word(r[i]) {
		for a > 0 && word(r[a-1]) {
			a--
		}
		for b < len(r) && word(r[b]) {
			b++
		}
	}
	return a, b
}

func paragraphBounds(s string, i int) (int, int) {
	r := []rune(s)
	i = max(0, min(i, len(r)))
	a, b := i, i
	for a > 0 && r[a-1] != '\n' {
		a--
	}
	for b < len(r) && r[b] != '\n' {
		b++
	}
	if b > a && r[b-1] == '\r' {
		b--
	}
	return a, b
}

func extractSelectedText(entries []entry, a, b textPos) string {
	if b.before(a) {
		a, b = b, a
	}
	var out strings.Builder
	for i := max(0, a.entryIdx); i <= b.entryIdx && i < len(entries); i++ {
		if i > a.entryIdx {
			out.WriteString("\r\n")
		}
		r := []rune(entryVisibleText(entries[i]))
		lo, hi := 0, len(r)
		if i == a.entryIdx {
			lo = max(0, min(hi, a.runeIdx))
		}
		if i == b.entryIdx {
			hi = max(lo, min(hi, b.runeIdx))
		}
		out.WriteString(crlf(string(r[lo:hi])))
	}
	return out.String()
}

type transcriptRun struct {
	start, end, style int
	text              string
}
type codeCard struct {
	codeBlockRect, copyBtnRect rect
	body                       string
}
type transcriptLine struct {
	runs                                []transcriptRun
	quote                               bool
	entryIdx, startRune, endRune, style int
	text                                string
	rect                                rect
	charX                               []int32
}

type choiceKind int

const (
	choiceSecondary choiceKind = iota
	choicePrimary
	choiceNegative
	choicePC
	choiceChange
	choiceRestore
	choiceFolderCheck
	choiceFolderAllow
)

func choiceStyle(i, n int, label string) choiceKind {
	if i == n-1 {
		lower := strings.ToLower(label)
		for _, prefix := range []string{
			"нет", "не нужно", "не надо", "отмена", "позже", "спасибо", "хватит",
			"ничего не", "оставить", "не сейчас", "пропустить",
			"no", "cancel", "later", "thanks", "skip", "not now", "never mind",
		} {
			if strings.HasPrefix(lower, prefix) {
				return choiceNegative
			}
		}
	}
	if i == 0 {
		return choicePrimary
	}
	return choiceSecondary
}

func choiceFontStyle(c replyChoice) int {
	if strings.HasPrefix(c.Action, "approve:") {
		return buttonStyle
	}
	return smallStyle
}

func choiceIconSlot(kind choiceKind, px func(int32) int32) int32 {
	if kind == choicePC {
		return px(16)
	}
	return 0
}

type entryAttachment struct {
	kind      string // "screen" or "file"
	label     string
	ext       string
	path      string
	screenRaw []byte // in-memory only; never persisted to disk
	thumb     *dib
}

func (a entryAttachment) clickable() bool {
	return (len(a.screenRaw) > 0) || (a.kind == "file" && a.path != "")
}

func docBadgeExt(name string) string {
	dot := strings.LastIndexByte(name, '.')
	if dot < 0 || dot == len(name)-1 {
		return "FILE"
	}
	ext := strings.ToUpper(strings.TrimSpace(name[dot+1:]))
	switch ext {
	case "DOCX":
		return "DOC"
	case "XLSX":
		return "XLS"
	case "PPTX":
		return "PPT"
	case "JPEG":
		return "JPG"
	case "MARKDOWN":
		return "MD"
	}
	if len(ext) > 4 {
		return ext[:4]
	}
	return ext
}

func docBadgePalette(ext string) (fill, border, text uint32) {
	switch strings.ToUpper(ext) {
	case "MD", "TXT", "RTF", "LOG":
		return uiPalette.surfaceTinted, borderClr, uiPalette.accentText
	case "PDF":
		return uiPalette.surfaceTinted, borderClr, uiPalette.danger
	case "DOC", "DOCX":
		return uiPalette.surfaceTinted, borderClr, uiPalette.accentText
	case "XLS", "XLSX", "CSV":
		return uiPalette.surfaceTinted, borderClr, uiPalette.success
	case "IMG", "PNG", "JPG", "GIF", "BMP", "WEBP":
		return uiPalette.surfaceTinted, borderClr, uiPalette.ink
	default:
		return uiPalette.surfaceTinted, borderClr, uiPalette.ink
	}
}

type historyTags struct{ screen, file, image string }

var embeddedHistoryTags = sync.OnceValue(func() []historyTags {
	var tags []historyTags
	for lang := range builtinLangNames {
		d := loadEmbeddedLocale(lang)
		tags = append(tags, historyTags{d["chat.tag_screen"], d["chat.tag_file"], d["chat.tag_image"]})
	}
	return tags
})

func parseHistoryAttachments(raw string) (string, []entryAttachment) {
	tags := append([]historyTags{{T("chat.tag_screen"), T("chat.tag_file"), T("chat.tag_image")}}, embeddedHistoryTags()...)
	s := strings.TrimSpace(raw)
	var out []entryAttachment
	for len(out) < maxPendingFiles+1 {
		before := s
		for _, group := range tags {
			tag := group.screen
			if tag != "" && strings.HasSuffix(s, tag) {
				s = strings.TrimSpace(strings.TrimSuffix(s, tag))
				out = append(out, entryAttachment{kind: "screen", label: T("chat.screen_caption"), ext: "IMG"})
				break
			}
		}
		if before != s {
			continue
		}
		best := -1
		var match entryAttachment
		for _, group := range tags {
			for _, pattern := range []string{group.file, group.image} {
				pre, suf, ok := strings.Cut(pattern, "%s")
				if !ok || pre == "" || suf == "" || !strings.HasSuffix(s, suf) {
					continue
				}
				idx := strings.LastIndex(s, pre)
				if idx <= best || idx+len(pre) >= len(s)-len(suf) {
					continue
				}
				name := strings.TrimSpace(s[idx+len(pre) : len(s)-len(suf)])
				if name == "" || strings.ContainsAny(name, "\r\n[]") {
					continue
				}
				kind, ext := "file", docBadgeExt(name)
				if pattern == group.image {
					kind, ext = "image", "IMG"
				}
				match = entryAttachment{kind: kind, label: middleEllipsisFilename(name, 36), ext: ext}
				best = idx
			}
		}
		if best < 0 {
			break
		}
		out = append(out, match)
		s = strings.TrimSpace(s[:best])
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return s, out
}

type transcriptBubble struct {
	cards                                             []codeCard
	choiceRects                                       []rect
	choiceLabels                                      []string
	choiceLines                                       [][]string
	choiceKinds                                       []choiceKind
	choiceFontStyles                                  []int
	choiceLineH                                       int32
	attachRects                                       []rect
	attachments                                       []entryAttachment
	top                                               int32
	first                                             int
	rect, localRect, undoRect, speechRect, rewindRect rect
	divider                                           int32
	day, button                                       string
	labels                                            []transcriptLine
}

type transcriptLayout struct {
	width, dpi, contentH int32
	bubbles              []transcriptBubble
	lines                []transcriptLine
}

func (l *transcriptLayout) px(n int32) int32 { return (l.dpi*n + 48) / 96 }

func wrapTranscript(m transcriptMeasurer, idx int, s string, style int, width, y, gap int32) ([]transcriptLine, int32) {
	return wrapBlock(m, idx, mdBlock{text: s}, style, width, y, gap, 0, 0)
}

// Measure each style separately, exactly as painted. Keep cluster-internal
// carets at the leading edge and never end a line inside a cluster.
func wrapBlock(m transcriptMeasurer, idx int, b mdBlock, style int, width, y, gap, inset, hanging int32) ([]transcriptLine, int32) {
	var lines []transcriptLine
	r := []rune(b.text)
	measure := func(i, stop int) ([]int32, []transcriptRun, int32) {
		xs := []int32{0}
		var runs []transcriptRun
		h := m.lineHeight(style)
		for j := i; j < stop; {
			st, k := style, stop
			if b.styles != nil {
				st = b.styles[j]
				k = j + 1
				for k < stop && b.styles[k] == st {
					k++
				}
			}
			text := string(r[j:k])
			offset := xs[len(xs)-1]
			for _, x := range m.measureRunes(text, st)[1:] {
				xs = append(xs, offset+x)
			}
			h = max(h, m.lineHeight(st))
			runs = append(runs, transcriptRun{j - i, k - i, st, text})
			j = k
		}
		return xs, runs, h
	}
	for start := 0; start <= len(r); {
		end := start
		for end < len(r) && r[end] != '\n' {
			end++
		}
		limit := end
		if limit > start && r[limit-1] == '\r' {
			limit--
		}
		for i := start; ; {
			left := inset
			if i > start {
				left += hanging
			}
			available := max(1, width-left)
			stop := min(limit, i+256)
			for stop < limit && joinsPrevious(r, stop) {
				stop++
			}
			xs, runs, h := measure(i, stop)
			n := sort.Search(len(xs), func(k int) bool { return xs[k] > available }) - 1
			if i+n < limit {
				for n > 0 && (xs[n] == xs[n-1] || joinsPrevious(r, i+n)) {
					n--
				}
				if n == 0 {
					n = 1
					for i+n < stop && (xs[n] == 0 || joinsPrevious(r, i+n)) {
						n++
					}
				}
				for j := n; j > 0; j-- {
					c := r[i+j-1]
					if (unicode.IsSpace(c) || strings.ContainsRune("-/\\", c)) && !joinsPrevious(r, i+j) {
						n = j
						break
					}
				}
			}
			if i+n != stop {
				xs, runs, h = measure(i, i+n)
			}
			for n > 1 && xs[n] > available {
				k := n - 1
				for k > 0 && (xs[k] == xs[k-1] || joinsPrevious(r, i+k)) {
					k--
				}
				if k == 0 {
					break
				}
				n = k
				xs, runs, h = measure(i, i+n)
			}
			line := transcriptLine{entryIdx: idx, startRune: i, endRune: i + n, style: style, text: string(r[i : i+n]), rect: rect{left, y, left + min(available, xs[n]), y + h}, charX: xs, quote: b.quote}
			if b.styles != nil {
				line.runs = runs
			}
			lines = append(lines, line)
			y += h
			i += n
			if i >= limit {
				break
			}
		}
		start = end + 1
		if start <= len(r) {
			y += gap
		}
	}
	return lines, y
}

func joinsPrevious(r []rune, i int) bool {
	if i <= 0 || i >= len(r) {
		return false
	}
	c := r[i]
	return c == '\u200d' || r[i-1] == '\u200d' || unicode.IsMark(c) || c >= 0x1f3fb && c <= 0x1f3ff
}

func (l *transcriptLayout) wrapMarkdown(m transcriptMeasurer, idx int, text string, width, x, y int32, bubble *transcriptBubble) ([]transcriptLine, int32) {
	p := l.px
	var lines []transcriptLine
	offset := 0
	for _, b := range parseMarkdown(text) {
		style := bodyStyle
		left, right, hanging := int32(0), int32(0), int32(0)
		var card codeCard
		switch {
		case b.code:
			style = codeStyle
			left, right = p(9), p(9)
			y += p(4)
			card.body = b.text
			card.codeBlockRect = rect{x, y, x + width, 0}
			xs := m.measureRunes(T("chat.copy"), smallStyle)
			edge := x + width - p(6)
			card.copyBtnRect = rect{max(x, edge-xs[len(xs)-1]-p(16)), y + p(5), edge, y + p(11) + m.lineHeight(smallStyle)}
			y = card.copyBtnRect.Bottom + p(4)
		case b.heading:
			y += p(4)
		case b.quote:
			left = p(11)
		case b.marker > 0:
			left = p(5)
			xs := m.measureRunes(string([]rune(b.text)[:b.marker]), style)
			hanging = min(width/2, xs[len(xs)-1])
		}
		block, end := wrapBlock(m, idx, b, style, width-right, y, 0, left, hanging)
		for j := range block {
			block[j].startRune += offset
			block[j].endRune += offset
		}
		lines = append(lines, block...)
		offset += len([]rune(b.text)) + 1
		y = end
		if b.code {
			card.codeBlockRect.Bottom = y + p(8)
			bubble.cards = append(bubble.cards, card)
			y = card.codeBlockRect.Bottom + p(3)
		}
		if b.heading {
			y += p(3)
		}
		y += p(2)
	}
	return lines, y - p(2)
}

func moveLines(lines []transcriptLine, x int32) {
	for i := range lines {
		lines[i].rect.Left += x
		lines[i].rect.Right += x
	}
}

func widest(lines []transcriptLine) int32 {
	var w int32
	for _, line := range lines {
		w = max(w, line.rect.w())
	}
	return w
}

// Rewind to the first changed bubble. Dates and localized labels are supplied by the UI.
func (l *transcriptLayout) truncate(first int) {
	if first < len(l.bubbles) {
		b := l.bubbles[first]
		l.contentH = b.top
		l.lines = l.lines[:b.first]
		l.bubbles = l.bubbles[:first]
	}
}

func (l *transcriptLayout) add(m transcriptMeasurer, kind int, text, day, receipt, button string, choices ...replyChoice) {
	l.addWithAttachments(m, kind, text, day, receipt, button, nil, choices...)
}

func (l *transcriptLayout) addWithAttachments(m transcriptMeasurer, kind int, text, day, receipt, button string, attachments []entryAttachment, choices ...replyChoice) {
	l.addEntryLayout(m, kind, text, day, receipt, button, attachments, false, choices...)
}
func (l *transcriptLayout) addEntryLayout(m transcriptMeasurer, kind int, text, day, receipt, button string, attachments []entryAttachment, localOnly bool, choices ...replyChoice) {
	p := l.px
	idx := len(l.bubbles)
	x, y := p(6), l.contentH
	work := max(1, l.width-x-p(14))
	b := transcriptBubble{top: y, first: len(l.lines), day: day, button: button}
	if day != "" {
		labels, bottom := wrapTranscript(m, -1, day, smallStyle, work, y+p(4), 0)
		for i := range labels {
			moveLines(labels[i:i+1], x+(work-labels[i].rect.w())/2)
		}
		b.labels = labels
		y = bottom + p(6)
	}
	pad, v, capW, style := p(11), p(8), work*88/100, bodyStyle
	switch kind {
	case eKit:
		pad, v = p(12), p(9)
		if text != "" {
			capW = min(capW, work-p(6)-p(32))
		}
	case eYou:
		capW = work * 82 / 100
		if text != "" {
			capW = min(capW, work-p(6)-p(32))
		}
	case eTopicBanner, folderGrantCard:
		capW, style = work, smallStyle
	case eMeta, folderGrantReceipt:
		pad, v, capW, style = p(2), p(2), work, smallStyle
	}
	inner := max(1, capW-2*pad)
	textTop := y + v
	iconInset := int32(0)
	if kind == folderGrantCard {
		iconInset = p(26)
	}
	attachMaxW := int32(0)
	if kind == eYou && len(attachments) > 0 {
		stripH := p(36)
		stripGap := p(4)
		curY := textTop
		for _, att := range attachments {
			xs := m.measureRunes(att.label, smallStyle)
			leadW := p(28) + p(6) + p(8) // badge + leftPad + gap
			if att.thumb != nil {
				leadW = p(44) + p(4) + p(8) // mini-thumb + leftPad + gap
			}
			sw := min(inner, max(p(100), leadW+xs[len(xs)-1]+p(12)))
			b.attachRects = append(b.attachRects, rect{0, curY, sw, curY + stripH})
			b.attachments = append(b.attachments, att)
			attachMaxW = max(attachMaxW, sw)
			curY += stripH + stripGap
		}
		if text != "" {
			textTop = curY - stripGap + p(6)
		} else {
			textTop = curY - stripGap
		}
	}
	var lines []transcriptLine
	bottom := textTop
	if kind == folderGrantReceipt {
		xs := m.measureRunes(text, style)
		bottom += m.lineHeight(style)
		lines = []transcriptLine{{entryIdx: idx, endRune: len(xs) - 1, style: style, text: text, rect: rect{0, textTop, min(inner, xs[len(xs)-1]), bottom}, charX: xs}}
	} else if kind == eKit {
		lines, bottom = l.wrapMarkdown(m, idx, text, inner, x+pad, textTop, &b)
	} else if text != "" || len(b.attachRects) == 0 {
		lines, bottom = wrapTranscript(m, idx, text, style, max(1, inner-iconInset), textTop, p(2))
	}
	w := max(p(4), widest(lines)+iconInset, attachMaxW)
	if len(b.cards) > 0 {
		w = inner
	} else if kind == eKit {
		for _, line := range lines {
			w = max(w, line.rect.Right)
		}
	}
	if kind == eKit && localOnly {
		xs := m.measureRunes(T("chat.local_only"), smallStyle)
		bw := min(inner, xs[len(xs)-1]+p(16))
		b.localRect = rect{x + pad, bottom + p(6), x + pad + bw, bottom + p(12) + m.lineHeight(smallStyle)}
		w = max(w, bw)
		bottom = b.localRect.Bottom
	}
	if kind == eKit && receipt != "" {
		b.divider = bottom + p(6)
		top := b.divider + p(6)
		bw, bh := int32(0), int32(0)
		if button != "" {
			xs := m.measureRunes(button, buttonStyle)
			bw = min(inner, xs[len(xs)-1]+p(18))
			bh = max(p(32), m.lineHeight(buttonStyle)+p(6))
		}
		available := inner
		beside := bw > 0 && inner-bw >= p(115)
		if beside {
			available -= bw + p(8)
		}
		xs := m.measureRunes(receipt, smallStyle)
		end := top + m.lineHeight(smallStyle)
		labels := []transcriptLine{{entryIdx: -1, endRune: len(xs) - 1, style: smallStyle, text: receipt, rect: rect{0, top, min(available, xs[len(xs)-1]), end}, charX: xs}}
		lw := widest(labels)
		bottom = end
		if beside {
			w = max(w, lw+bw+p(8))
			bottom = max(end, top+bh)
			for i := range labels {
				dy := (bottom - end) / 2
				labels[i].rect.Top += dy
				labels[i].rect.Bottom += dy
			}
			top += (bottom - top - bh) / 2
		} else {
			w = max(w, lw, bw)
			if bw > 0 {
				top = end + p(4)
				bottom = top + bh
			}
		}
		moveLines(labels, x+pad)
		b.labels = append(b.labels, labels...)
		if bw > 0 {
			b.undoRect = rect{x + pad + w - bw, top, x + pad + w, top + bh}
		}
	}
	if (kind == eKit || kind == eErr || kind == folderGrantCard) && len(choices) > 0 {
		gap := p(6)
		topGap := p(7)
		if receipt != "" {
			topGap = p(10)
		}
		padX := p(11)
		lh := m.lineHeight(smallStyle)
		lineGap := p(1)
		singleH := max(p(32), lh+p(6))
		multiH := max(p(44), 2*lh+lineGap+p(10))
		textMax := max(p(20), inner-2*padX)
		b.choiceLineH = lh

		type chipItem struct {
			w, h  int32
			lines []string
		}
		items := make([]chipItem, len(choices))
		for i, c := range choices {
			style := choiceFontStyle(c)
			b.choiceLabels = append(b.choiceLabels, c.Label)
			kind := choiceStyle(i, len(choices), c.Label)
			switch {
			case c.Action == "folder:toggle":
				kind = choiceFolderCheck
			case c.Action == "folder:allow":
				kind = choiceFolderAllow
			case c.Action == "folder:decline":
				kind = choiceSecondary
			case strings.HasPrefix(c.Action, "approve:"):
				kind = choiceChange
			case strings.HasPrefix(c.Action, "cancel:"):
				kind = choiceNegative
			case c.Action != "" && c.Label == T("undo.short"):
				kind = choiceRestore
			case c.Action != "":
				kind = choicePC
			}
			b.choiceKinds = append(b.choiceKinds, kind)
			b.choiceFontStyles = append(b.choiceFontStyles, style)
			iconW := choiceIconSlot(kind, p)
			xs := m.measureRunes(c.Label, style)
			natW := max(p(32), xs[len(xs)-1]+2*padX+iconW+p(4))
			if natW <= inner {
				if kind == choiceFolderCheck {
					natW = inner
				}
				items[i] = chipItem{w: natW, h: singleH, lines: []string{c.Label}}
				continue
			}
			wrapMax := max(p(20), textMax-iconW)
			wrapped, _ := wrapTranscript(m, -1, c.Label, style, wrapMax, 0, 0)
			if len(wrapped) <= 1 {
				items[i] = chipItem{w: inner, h: singleH, lines: []string{c.Label}}
				continue
			}
			line0 := strings.TrimSpace(wrapped[0].text)
			line1 := strings.TrimSpace(wrapped[1].text)
			if len(wrapped) > 2 {
				r := []rune(c.Label)
				line1 = strings.TrimSpace(string(r[wrapped[1].startRune:]))
			}
			cw := inner
			if len(wrapped) == 2 {
				xs0 := m.measureRunes(line0, style)
				xs1 := m.measureRunes(line1, style)
				cw = min(inner, max(xs0[len(xs0)-1], xs1[len(xs1)-1])+2*padX+iconW+p(4))
			}
			items[i] = chipItem{w: cw, h: multiH, lines: []string{line0, line1}}
		}

		// Natural flex-wrap: short choices share a row; long labels take full width
		// (wrapping up to 2 lines) instead of being truncated to half-width pills.
		rowTop := bottom + topGap
		rowH := int32(0)
		used := int32(0)
		for _, it := range items {
			if used > 0 && (used+it.w > inner || len(it.lines) > 1) {
				rowTop += rowH + gap
				rowH = 0
				used = 0
			}
			left := x + pad + used
			b.choiceRects = append(b.choiceRects, rect{left, rowTop, left + it.w, rowTop + it.h})
			b.choiceLines = append(b.choiceLines, it.lines)
			w = max(w, used+it.w)
			rowH = max(rowH, it.h)
			if len(it.lines) > 1 {
				used = inner
			} else {
				used += it.w + gap
			}
		}
		bottom = rowTop + rowH
	}
	w += 2 * pad
	if kind == eYou {
		x += work - w
	}
	for k := range b.attachRects {
		b.attachRects[k].Left += x + pad
		b.attachRects[k].Right += x + pad
	}
	b.rect = rect{x, y, x + w, bottom + v}
	if kind == eKit && text != "" && work > p(6)+p(32) {
		b.rect.Right = min(b.rect.Right, x+capW)
		side := p(32)
		left, top := b.rect.Right+p(6), b.rect.Bottom-side-p(2)
		b.speechRect = rect{left, top, left + side, top + side}
	}
	if kind == eYou && (text != "" || len(b.attachRects) > 0) && work > p(6)+p(32) {
		side := p(32)
		left, top := b.rect.Left-p(6)-side, b.rect.Bottom-side-p(2)
		if left >= 0 {
			b.rewindRect = rect{left, top, left + side, top + side}
		}
	}
	moveLines(lines, x+pad+iconInset)
	l.lines = append(l.lines, lines...)
	l.bubbles = append(l.bubbles, b)
	l.contentH = b.rect.Bottom + p(7)
}

// Separate the localized error label from selectable text without changing
// the line breaks measured with the prefix present.
func (l *transcriptLayout) splitPrefix(n int) {
	b := &l.bubbles[len(l.bubbles)-1]
	for i := b.first; i < len(l.lines); i++ {
		line := &l.lines[i]
		if line.startRune < n {
			k := min(n, line.endRune) - line.startRune
			r := []rune(line.text)
			label := *line
			label.text = string(r[:k])
			label.endRune = label.startRune + k
			label.charX = label.charX[:k+1]
			label.rect.Right = label.rect.Left + label.charX[k]
			b.labels = append(b.labels, label)
			line.rect.Left = label.rect.Right
			line.text = string(r[k:])
			xs := make([]int32, len(line.charX)-k)
			for j := range xs {
				xs[j] = line.charX[j+k] - line.charX[k]
			}
			line.charX = xs
		}
		line.startRune = max(0, line.startRune-n)
		line.endRune = max(0, line.endRune-n)
	}
}

func (l *transcriptLayout) nearest(y int32) int {
	i := sort.Search(len(l.lines), func(i int) bool { return l.lines[i].rect.Bottom > y })
	if i > 0 && (i == len(l.lines) || l.lines[i].rect.Top-y > y-l.lines[i-1].rect.Bottom) {
		i--
	}
	return i
}

func (l *transcriptLayout) hitTestText(x, y int32) (int, int, bool) {
	if len(l.lines) == 0 {
		return 0, 0, false
	}
	line := l.lines[l.nearest(y)]
	if y < l.lines[0].rect.Top {
		return 0, 0, true
	}
	if y >= l.lines[len(l.lines)-1].rect.Bottom {
		return line.entryIdx, line.endRune, true
	}
	x -= line.rect.Left
	xs := line.charX
	k := sort.Search(len(xs)-1, func(i int) bool { return 2*x < xs[i]+xs[i+1] })
	for k > 0 && xs[k] == xs[k-1] {
		k--
	}
	return line.entryIdx, max(0, line.startRune+k), true
}

func (l *transcriptLayout) bubbleAt(y int32) int {
	return sort.Search(len(l.bubbles), func(i int) bool { return l.bubbles[i].rect.Bottom > y })
}

func (l *transcriptLayout) hitTestChoice(x, y int32) (int, int, bool) {
	i := l.bubbleAt(y)
	if i < len(l.bubbles) {
		for j, r := range l.bubbles[i].choiceRects {
			if ptInRect(r, x, y) {
				return i, j, true
			}
		}
	}
	return -1, -1, false
}

func (l *transcriptLayout) hitTestAttachment(x, y int32) (int, int, bool) {
	i := l.bubbleAt(y)
	if i < len(l.bubbles) {
		for k, r := range l.bubbles[i].attachRects {
			if ptInRect(r, x, y) {
				return i, k, true
			}
		}
	}
	return -1, -1, false
}

func (l *transcriptLayout) hitTestUndo(x, y int32) (int, bool) {
	i := l.bubbleAt(y)
	return i, i < len(l.bubbles) && ptInRect(l.bubbles[i].undoRect, x, y)
}

type transcriptScroll struct {
	contentH, viewportH, scrollY int32
	followTail                   bool
}

func (s transcriptScroll) maxScroll() int32 { return max(0, s.contentH-s.viewportH) }

func (s transcriptScroll) distToBottom() int32 { return max(0, s.maxScroll()-s.scrollY) }

func (s *transcriptScroll) resize(content, h int32) {
	s.contentH, s.viewportH = content, h
	s.scrollY = min(s.scrollY, s.maxScroll())
	if s.followTail {
		s.scrollY = s.maxScroll()
	}
}

func (s *transcriptScroll) userScroll(y int32) {
	s.scrollY = max(0, min(y, s.maxScroll()))
	s.followTail = s.distToBottom() == 0
}

func proportion(a, b, d int32) int32 {
	if d <= 0 {
		return 0
	}
	return int32((int64(a)*int64(b) + int64(d)/2) / int64(d))
}

func (s transcriptScroll) thumbRect(l *transcriptLayout) rect {
	if s.maxScroll() == 0 {
		return rect{}
	}
	h := min(s.viewportH, max(l.px(24), proportion(s.viewportH, s.viewportH, s.contentH)))
	y := proportion(s.scrollY, s.viewportH-h, s.maxScroll())
	return rect{l.width - l.px(3) - l.px(6), y, l.width - l.px(3), y + h}
}

func (s transcriptScroll) dragPosition(top, h int32) int32 {
	return proportion(max(0, min(top, s.viewportH-h)), s.maxScroll(), s.viewportH-h)
}
