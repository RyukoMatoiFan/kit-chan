package main

import (
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

const (
	transcriptClass        = "KitChanTranscript"
	wmTranscriptScrollInfo = wmApp + 40
	wmVScroll              = 0x115
	wmMouseWheel           = 0x20a
	wmCopy                 = 0x301
)

var (
	extentEx           = gdi32.NewProc("GetTextExtentExPointW")
	extent32           = gdi32.NewProc("GetTextExtentPoint32W")
	flushGDI           = gdi32.NewProc("GdiFlush")
	doubleClickTime    = user32.NewProc("GetDoubleClickTime")
	transcripts        sync.Map
	transcriptProcAddr = syscall.NewCallback(transcriptProc)
)

type runKey struct {
	text  string
	style int
}

type gdiTranscript struct {
	dc      uintptr
	fonts   [3]uintptr
	heights [styleCount]int32
	cache   map[runKey][]int32
}

func transcriptFont(fonts [3]uintptr, style int) uintptr {
	if style >= len(fonts) {
		return fonts[0]
	}
	return fonts[style]
}

func (m *gdiTranscript) lineHeight(style int) int32 {
	if m.heights[style] == 0 {
		if _, h := colorRenderer.measure(transcriptFont(m.fonts, style), style, "Mg"); h > 0 {
			m.heights[style] = h
			return h
		}
		procSelectObject.Call(m.dc, transcriptFont(m.fonts, style))
		var tm textMetricW
		procGetTextMetricsW.Call(m.dc, uintptr(unsafe.Pointer(&tm)))
		m.heights[style] = max(1, tm.Height+tm.ExternalLeading)
	}
	return m.heights[style]
}

func (m *gdiTranscript) measureRunes(text string, style int) []int32 {
	if text == "" {
		return []int32{0}
	}
	key := runKey{text, style}
	if xs := m.cache[key]; xs != nil {
		return xs
	}
	if xs, _ := colorRenderer.measure(transcriptFont(m.fonts, style), style, text); xs != nil {
		m.cache[key] = xs
		return xs
	}
	procSelectObject.Call(m.dc, transcriptFont(m.fonts, style))
	u := utf16.Encode([]rune(text))
	dx := make([]int32, len(u))
	var size size2D
	var fit int32
	ok, _, _ := extentEx.Call(m.dc, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)), 0x7fffffff, uintptr(unsafe.Pointer(&fit)), uintptr(unsafe.Pointer(&dx[0])), uintptr(unsafe.Pointer(&size)))
	xs := make([]int32, 1, len(u)+1)
	j := 0
	for _, r := range text {
		j++
		if r > 0xffff {
			j++
		}
		if ok == 0 {
			extent32.Call(m.dc, uintptr(unsafe.Pointer(&u[0])), uintptr(j), uintptr(unsafe.Pointer(&size)))
			dx[j-1] = size.CX
		}
		xs = append(xs, max(xs[len(xs)-1], dx[j-1]))
	}
	m.cache[key] = xs
	return xs
}

type transcriptCanvas struct {
	hotCode, pressedCode *codeCard
	hwnd                 uintptr
	owner                *chatWindow
	onUndoTurn           func(*undoTurn)
	copyText             func(uintptr, string) bool
	surface              layeredSurface
	layout               transcriptLayout
	transcriptScroll
	flat                                       []uint16
	anchor, caret                              textPos
	selecting, dragging, hotBar, autoScrolling bool
	dragOffset, wheel                          int32
	anchorEntryID                              uint64
	manual                                     bool
	anchorTarget                               int32
	anchorMoving                               bool
	hotUndo, hotChoice, hotSpeech, hotRewind   int
	hotAttachEntry, hotAttachIdx               int
	pressedSpeech, pressedRewind               uint64
	pressedAttachEntry                         uint64
	pressedAttachIdx                           int
	pressedChoice                              *replyChoice
	pressed                                    *undoTurn
	doubleAt                                   time.Time
	doublePt                                   point
}

func newTranscriptCanvas(c *chatWindow) *transcriptCanvas {
	wc := wndClassExW{Style: 8, LpfnWndProc: transcriptProcAddr, HInstance: hInstance(), LpszClassName: u16ptr(transcriptClass)}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	t := &transcriptCanvas{owner: c, onUndoTurn: c.restore, copyText: copyTextToClipboard, hotUndo: -1, hotChoice: -1, hotSpeech: -1, hotRewind: -1, hotAttachEntry: -1, hotAttachIdx: -1, pressedAttachIdx: -1}
	t.followTail = true
	t.hwnd = c.child(transcriptClass, 0, wsChild|wsTabStop|wsVisible, 0)
	if t.hwnd != 0 {
		transcripts.Store(t.hwnd, t)
	}
	return t
}

func transcriptProc(h uintptr, msg uint32, wp uintptr, lp uintptr) uintptr {
	if v, ok := transcripts.Load(h); ok {
		return v.(*transcriptCanvas).handle(msg, wp, lp)
	}
	r, _, _ := procDefWindowProcW.Call(h, uintptr(msg), wp, lp)
	return r
}

func (t *transcriptCanvas) fonts() [3]uintptr {
	return [3]uintptr{t.owner.font, t.owner.fontSmall, t.owner.fontSmallBold}
}

func (t *transcriptCanvas) changed(wasBottom bool) {
	if wasBottom != (t.distToBottom() == 0) {
		postMsg(t.owner.hwnd, wmLatest, 0, 0)
	}
	invalidate(t.hwnd)
}

func (t *transcriptCanvas) scroll(y int32) {
	was := t.distToBottom() == 0
	t.takeOver()
	t.userScroll(y)
	t.changed(was)
}

func (t *transcriptCanvas) update(first int) {
	if t == nil || t.hwnd == 0 {
		return
	}
	c, l := t.owner, &t.layout
	cr := getClientRect(t.hwnd)
	was := t.distToBottom() == 0
	if cr.w() != l.width || l.dpi != c.dpi {
		first = 0
	}
	first = min(first, len(l.bubbles), len(c.entries))
	if first < len(l.bubbles) {
		l.truncate(first)
		t.hotCode, t.pressedCode = nil, nil
		t.flat = nil
		for _, p := range []*textPos{&t.anchor, &t.caret} {
			if p.entryIdx < 0 || p.entryIdx >= len(c.entries) {
				*p = textPos{}
			}
		}
	}
	if cr.w() <= 0 || c.font == 0 {
		return
	}
	if first < len(c.entries) {
		dc, _, _ := procGetDC.Call(t.hwnd)
		if dc == 0 {
			return
		}
		defer procReleaseDC.Call(t.hwnd, dc)
		old, _, _ := procSelectObject.Call(dc, c.font)
		defer procSelectObject.Call(dc, old)
		m := &gdiTranscript{dc: dc, fonts: t.fonts(), cache: make(map[runKey][]int32)}
		l.width, l.dpi = cr.w(), c.dpi
		t.flat = nil
		latest := c.choiceOwner()
		for i := first; i < len(c.entries); i++ {
			e := c.entries[i]
			day, receipt, button := "", "", ""
			if i == 0 || dayLabel(e.at) != dayLabel(c.entries[i-1].at) {
				day = "— " + dayLabel(e.at) + " —"
			}
			if e.turnReverted {
				receipt = "↺ " + T("undo.reverted")
			} else if e.turn != nil {
				receipt = turnDescription(e.turn)
				if !c.reading {
					button = T("undo.short")
				}
			}
			text := e.text
			if e.kind == eErr && len(e.choices) == 0 {
				text = T("chat.error_prefix") + text
			}
			var choices []replyChoice
			if i == latest && !c.busy && !c.reading {
				choices = e.choices
			}
			l.addEntryLayout(m, e.kind, text, day, receipt, button, e.attachments, e.localOnly, choices...)
			if e.kind == eErr && len(e.choices) == 0 {
				l.splitPrefix(utf8.RuneCountInString(T("chat.error_prefix")))
			}
		}
	}
	if t.anchorEntryID != 0 {
		t.followTail = false
	}
	t.resize(l.contentH, cr.h())
	if t.anchorEntryID != 0 {
		for i := len(l.bubbles) - 1; i >= 0; i-- {
			if c.entries[i].id == t.anchorEntryID {
				t.anchorTarget = min(t.maxScroll(), max(0, l.bubbles[i].rect.Top-l.px(8)))
				if !t.anchorMoving && t.scrollY != t.anchorTarget {
					timer, _, _ := procSetTimer.Call(t.hwnd, 2, 16, 0)
					t.anchorMoving = timer != 0
					if !t.anchorMoving {
						t.scrollY = t.anchorTarget
					}
				}
				break
			}
		}
	}
	c.needT = l.contentH
	t.changed(was)
}

func (t *transcriptCanvas) plain() []uint16 {
	if t.flat == nil {
		var b strings.Builder
		for i, e := range t.owner.entries {
			if i > 0 {
				b.WriteString("\r\n")
			}
			if i < len(t.layout.bubbles) {
				bubble := t.layout.bubbles[i]
				if bubble.day != "" {
					b.WriteString(bubble.day + "\r\n")
				}
			}
			switch e.kind {
			case eKit:
				b.WriteString(T("chat.kit_prefix"))
			case eYou:
				b.WriteString(T("chat.you_prefix"))
			case eErr:
				b.WriteString(T("chat.error_prefix"))
			}
			b.WriteString(crlf(entryVisibleText(e)))
			if e.turnReverted {
				b.WriteString("\r\n↺ " + T("undo.reverted"))
			} else if e.turn != nil {
				b.WriteString("\r\n" + turnDescription(e.turn) + " " + T("undo.short"))
			}
		}
		t.flat = utf16.Encode([]rune(b.String()))
	}
	return t.flat
}

func (t *transcriptCanvas) ordered() (textPos, textPos) {
	if t.caret.before(t.anchor) {
		return t.caret, t.anchor
	}
	return t.anchor, t.caret
}

type choicePalette struct{ fill, hover, border, text uint32 }

var folderSurface, folderBorder = uiPalette.surfaceTinted, borderClr
var choiceColors = [...]choicePalette{
	choiceFolderCheck: {chipFill, uiPalette.surfaceHover, borderClr, inkClr},
	choiceFolderAllow: {uiPalette.accentStrong, kitClr, kitClr, uiPalette.surfaceRaised},
	choicePC:          {uiPalette.surfaceSoft, uiPalette.surfaceHoverAccent, uiPalette.surfaceHoverAccent, kitClr},
	choiceChange:      {uiPalette.accentStrong, kitClr, kitClr, uiPalette.surfaceRaised},
	choiceRestore:     {chipFill, uiPalette.surfaceHover, borderClr, uiPalette.warning},
	choicePrimary:     {uiPalette.surfaceSoft, uiPalette.surfaceHoverAccent, uiPalette.surfaceHoverAccent, kitClr},
	choiceSecondary:   {uiPalette.surfaceRaised, uiPalette.surfaceHover, borderClr, inkClr},
	choiceNegative:    {uiPalette.surfaceRaised, uiPalette.surfaceHover, borderClr, inkClr},
}

func (t *transcriptCanvas) paint() {
	var ps paintStruct
	dc, _, _ := procBeginPaint.Call(t.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(t.hwnd, uintptr(unsafe.Pointer(&ps)))
	cr := getClientRect(t.hwnd)
	s, l := &t.surface, &t.layout
	if cr.w() <= 0 || cr.h() <= 0 || s.ensure(cr.w(), cr.h()) != nil {
		return
	}
	// Finish queued GDI reads before touching DIB memory directly.
	flushGDI.Call()
	aa := aaCanvas{int(s.w), int(s.h), s.bits}
	bg := colorFromRef(bgClr)
	pixels := unsafe.Slice((*uint32)(unsafe.Pointer(&s.bits[0])), int(s.w*s.h))
	for i := range pixels {
		pixels[i] = 0xff000000 | uint32(bg.r)<<16 | uint32(bg.g)<<8 | uint32(bg.b)
	}
	round := func(r rect, radius int32, color, border uint32) {
		aa.fillRoundRect(float64(r.Left), float64(r.Top), float64(r.w()), float64(r.h()), float64(radius), colorFromRef(color), border != 0, max(1, float64(l.dpi)/96), colorFromRef(border))
	}
	view := func(r rect) rect { r.Top -= t.scrollY; r.Bottom -= t.scrollY; return r }
	entries := t.owner.entries
	first := l.bubbleAt(t.scrollY)
	last := first
	for last < len(l.bubbles) && last < len(entries) && l.bubbles[last].top < t.scrollY+s.h {
		i := last
		last++
		b := l.bubbles[i]
		r := view(b.rect)
		x, y, w, h := float64(r.Left), float64(r.Top), float64(r.w()), float64(r.h())
		big, small := float64(l.px(10)), float64(l.px(3))
		if b.localRect.w() > 0 {
			round(view(b.localRect), l.px(6), uiPalette.blushFill, 0)
		}
		switch entries[i].kind {
		case eTopicBanner:
			round(r, l.px(10), uiPalette.blushFill, uiPalette.blushRing)
		case folderGrantCard:
			round(r, l.px(10), folderSurface, folderBorder)
			left, top := r.Left+l.px(11), r.Top+l.px(10)
			round(rect{left, top, left + l.px(9), top + l.px(6)}, l.px(2), uiPalette.warning, 0)
			round(rect{left, top + l.px(3), left + l.px(19), top + l.px(15)}, l.px(2), uiPalette.surfaceRaised, uiPalette.warning)
		case eKit:
			aa.bottomShadow(x, y, w, h, small, big, float64(l.px(1)))
			aa.fillRoundRectCorners(x, y, w, h, big, big, big, small, colorFromRef(uiPalette.surfaceRaised), true, max(1, float64(l.dpi)/96), colorFromRef(uiPalette.borderWarm))
		case eYou:
			aa.fillRoundRectCorners(x, y, w, h, big, big, small, big, colorFromRef(uiPalette.surfaceSoft), false, 0, aaColor{})
			for k, ar := range b.attachRects {
				att := b.attachments[k]
				vr := view(ar)
				stripFill := uiPalette.surfaceRaised
				if att.clickable() && t.hotAttachEntry == i && t.hotAttachIdx == k {
					stripFill = uiPalette.surfaceSoft
				}
				round(vr, l.px(8), stripFill, uiPalette.borderWarm)
				if att.thumb != nil {
					tw, th := 3*int(l.px(14)), 2*int(l.px(14))
					tx := int(vr.Left + l.px(4))
					ty := int(vr.Top + (vr.h()-int32(th))/2)
					aa.drawThumbRounded(tx, ty, tw, th, float64(l.px(5)), att.thumb, colorFromRef(uiPalette.surfaceTinted))
				} else {
					bfill, bborder, _ := docBadgePalette(att.ext)
					bw, bh := l.px(28), l.px(24)
					bx := vr.Left + l.px(6)
					by := vr.Top + (vr.h()-bh)/2
					round(rect{bx, by, bx + bw, by + bh}, l.px(6), bfill, bborder)
				}
			}
		case eErr:
			aa.fillRoundRectCorners(x, y, w, h, big, big, big, small, colorFromRef(uiPalette.surfaceRaised), true, max(1, float64(l.dpi)/96), colorFromRef(uiPalette.borderWarm))
		}
		if b.divider != 0 {
			y := b.divider - t.scrollY
			round(rect{r.Left + l.px(11), y, r.Right - l.px(11), y + max(1, l.px(1))}, 0, uiPalette.headDiv, 0)
		}
		for j, chip := range b.choiceRects {
			palette := choiceColors[b.choiceKinds[j]]
			fill := palette.fill
			if t.hotChoice == j {
				fill = palette.hover
			}
			pressed := j < len(entries[i].choices) && t.pressedChoice == &entries[i].choices[j]
			if pressed {
				fill = palette.border
			}
			vchip := view(chip)
			radius := chip.h() / 2
			if entries[i].kind == folderGrantCard {
				radius = l.px(8)
			}
			round(vchip, radius, fill, palette.border)
			if b.choiceKinds[j] == choicePC {
				inset := min(l.px(11), chip.w()/4)
				cx := float64(vchip.Left+inset) + float64(l.px(6))
				cy := float64(vchip.Top+vchip.Bottom) / 2.0
				icCol := colorFromRef(kitClr)
				if pressed {
					icCol = colorFromRef(palette.text)
				}
				aa.drawVectorIcon(icoActionArrow, cx, cy, float64(l.px(14)), icCol)
			}
		}
		if b.speechRect.w() > 0 {
			button := view(b.speechRect)
			cx, cy := float64(button.Left+button.Right)/2, float64(button.Top+button.Bottom)/2
			radius, size := float64(button.w())/2, float64(l.px(18))
			if t.owner.speechID == entries[i].id && t.owner.tts != nil && t.owner.tts.IsSpeaking() {
				aa.fillCircle(cx, cy, radius, aaColor{219, 234, 254})
				aa.drawStopIcon(cx, cy, size, aaColor{29, 78, 216})
			} else {
				col := aaColor{148, 163, 184}
				if t.hotSpeech == i {
					aa.fillCircle(cx, cy, radius, aaColor{235, 243, 254})
					col = aaColor{37, 99, 235}
				}
				aa.drawSpeakerIcon(cx, cy, size, col)
			}
		}
		if b.rewindRect.w() > 0 && !t.owner.busy && !t.owner.reading {
			button := view(b.rewindRect)
			cx, cy := float64(button.Left+button.Right)/2, float64(button.Top+button.Bottom)/2
			radius, size := float64(button.w())/2, float64(l.px(16))
			col := aaColor{148, 163, 184}
			if t.pressedRewind == entries[i].id && t.pressedRewind != 0 {
				aa.fillCircle(cx, cy, radius, aaColor{219, 234, 254})
				col = aaColor{29, 78, 216}
			} else if t.hotRewind == i {
				aa.fillCircle(cx, cy, radius, aaColor{235, 243, 254})
				col = aaColor{37, 99, 235}
			}
			aa.drawReturnIcon(cx, cy, size, col)
		}
		if b.button != "" {
			color := uiPalette.surfaceTinted
			if i == t.hotUndo {
				color = uiPalette.surfaceHover
			}
			round(view(b.undoRect), b.undoRect.h()/2, color, uiPalette.borderWarm)
		}
	}
	cream := uiPalette.surfaceTinted
	for _, b := range l.bubbles[first:last] {
		for j := range b.cards {
			card := &b.cards[j]
			if card.codeBlockRect.Bottom < t.scrollY || card.codeBlockRect.Top >= t.scrollY+s.h {
				continue
			}
			round(view(card.codeBlockRect), l.px(8), cream, uiPalette.borderWarm)
			fill := uiPalette.surfaceRaised
			if card == t.hotCode {
				fill = uiPalette.surfaceHoverAccent
			}
			if card == t.pressedCode {
				fill = uiPalette.blushRing
			}
			round(view(card.copyBtnRect), card.copyBtnRect.h()/2, fill, uiPalette.borderWarm)
		}
	}
	a, z := t.ordered()
	lo := sort.Search(len(l.lines), func(i int) bool { return l.lines[i].rect.Bottom > t.scrollY })
	hi := lo
	for hi < len(l.lines) && l.lines[hi].rect.Top < t.scrollY+s.h {
		line := l.lines[hi]
		hi++
		if line.quote {
			bar := view(line.rect)
			bar.Left -= l.px(10)
			bar.Right = bar.Left + l.px(3)
			round(bar, l.px(1), uiPalette.blushRing, 0)
		}
		for _, run := range line.runs {
			if run.style == codeStyle {
				round(view(line.runRect(run)), l.px(3), cream, 0)
			}
		}
		i := line.entryIdx
		if i < a.entryIdx || i > z.entryIdx || a == z {
			continue
		}
		left, right := line.startRune, line.endRune
		if i == a.entryIdx {
			left = max(left, a.runeIdx)
		}
		if i == z.entryIdx {
			right = min(right, z.runeIdx)
		}
		if left < right {
			r := view(line.rect)
			r.Right = r.Left + line.charX[right-line.startRune]
			r.Left += line.charX[left-line.startRune]
			round(r, 0, uiPalette.surfaceHoverAccent, 0)
		}
	}
	if t.maxScroll() > 0 {
		col := uiPalette.borderInput
		if t.dragging {
			col = uiPalette.accentStrong
		} else if t.hotBar {
			col = uiPalette.inkSecondary
		}
		thumb := t.thumbRect(l)
		round(thumb, thumb.w()/2, col, 0)
	}
	fonts := t.fonts()
	old, _, _ := procSelectObject.Call(s.dc, fonts[0])
	bubbleSetBkMode.Call(s.dc, transparentBk)
	draw := func(r rect, text string, style int, color uint32, flags int) {
		if r.Bottom <= t.scrollY || r.Top >= t.scrollY+s.h || text == "" {
			return
		}
		r = view(r)
		drawColorText(s.dc, r, text, transcriptFont(fonts, style), style, color, uintptr(dtSingleLine|dtNoPrefix|flags))
	}
	for _, b := range l.bubbles[first:last] {
		for _, card := range b.cards {
			draw(card.copyBtnRect, T("chat.copy"), smallStyle, uiPalette.accentText, dtCenter|dtVCenter|dtEndEllipsis)
		}
		if b.localRect.w() > 0 {
			draw(b.localRect, T("chat.local_only"), smallStyle, uiPalette.blushInk, dtCenter|dtVCenter|dtEndEllipsis)
		}
		for _, line := range b.labels {
			color := metaClr
			if line.entryIdx >= 0 {
				color = errClr
			}
			draw(line.rect, line.text, line.style, color, dtEndEllipsis)
		}
		for k, ar := range b.attachRects {
			att := b.attachments[k]
			var leadW int32
			if att.thumb != nil {
				leadW = l.px(44) + l.px(4) + l.px(8)
			} else {
				_, _, btext := docBadgePalette(att.ext)
				bw, bh := l.px(28), l.px(24)
				bx := ar.Left + l.px(6)
				by := ar.Top + (ar.h()-bh)/2
				draw(rect{bx, by, bx + bw, by + bh}, att.ext, buttonStyle, btext, dtCenter|dtVCenter|dtEndEllipsis)
				leadW = bw + l.px(6) + l.px(8)
			}
			lblRect := rect{ar.Left + leadW, ar.Top, ar.Right - l.px(8), ar.Bottom}
			draw(lblRect, att.label, smallStyle, txtClr, dtLeft|dtVCenter|dtEndEllipsis)
		}
		for j, chip := range b.choiceRects {
			inset := min(l.px(11), chip.w()/4)
			chip.Left += inset
			chip.Right -= inset
			if iconW := choiceIconSlot(b.choiceKinds[j], l.px); iconW > 0 && chip.w() > iconW {
				chip.Left += iconW
			}
			color := choiceColors[b.choiceKinds[j]].text
			style := smallStyle
			if j < len(b.choiceFontStyles) {
				style = b.choiceFontStyles[j]
			}
			lines := b.choiceLines[j]
			if len(lines) <= 1 {
				align := dtCenter
				if b.choiceKinds[j] == choiceFolderCheck {
					align = dtLeft
				}
				draw(chip, b.choiceLabels[j], style, color, align|dtVCenter|dtEndEllipsis)
				continue
			}
			lh := b.choiceLineH
			lineGap := l.px(1)
			totalH := int32(len(lines))*lh + int32(len(lines)-1)*lineGap
			y := chip.Top + (chip.h()-totalH)/2
			for _, line := range lines {
				draw(rect{chip.Left, y, chip.Right, y + lh}, line, style, color, dtLeft|dtVCenter|dtEndEllipsis)
				y += lh + lineGap
			}
		}
		draw(b.undoRect, b.button, buttonStyle, uiPalette.warning, dtCenter|dtVCenter|dtEndEllipsis)
	}
	for _, line := range l.lines[lo:hi] {
		if line.entryIdx < 0 || line.entryIdx >= len(entries) {
			continue
		}
		color := txtClr
		switch entries[line.entryIdx].kind {
		case eErr:
			color = errClr
		case folderGrantReceipt:
			draw(line.rect, line.text, line.style, metaClr, dtEndEllipsis)
			continue
		case eTopicBanner:
			color = uiPalette.blushInk
		case eMeta:
			color = metaClr
		}
		if line.quote {
			color = uiPalette.inkSecondary
		}
		if len(line.runs) == 0 {
			draw(line.rect, line.text, line.style, color, dtVCenter)
		} else {
			for _, run := range line.runs {
				ink := color
				if run.style == codeStyle {
					ink = uiPalette.accentText
				}
				draw(line.runRect(run), run.text, run.style, ink, dtVCenter)
			}
		}
	}
	procSelectObject.Call(s.dc, old)
	t.owner.drawCanvasFocus(t.hwnd, s.dc, t.scrollY)
	procBitBlt.Call(dc, 0, 0, uintptr(s.w), uintptr(s.h), s.dc, 0, 0, srcCopy)
}

func (t *transcriptCanvas) cursorPoint() point {
	p, _ := getCursorPos()
	procScreenToClient.Call(t.hwnd, uintptr(unsafe.Pointer(&p)))
	return p
}

func (t *transcriptCanvas) onBar(x int32) bool {
	return t.maxScroll() > 0 && x >= t.layout.width-t.layout.px(12) && x < t.layout.width
}

func (t *transcriptCanvas) rewindAt(x, y int32) int {
	if t.owner.busy || t.owner.reading {
		return -1
	}
	y += t.scrollY
	i := t.layout.bubbleAt(y)
	if i < len(t.layout.bubbles) && i < len(t.owner.entries) && t.owner.entries[i].kind == eYou && ptInRect(t.layout.bubbles[i].rewindRect, x, y) {
		return i
	}
	return -1
}

func (line transcriptLine) runRect(run transcriptRun) rect {
	r := line.rect
	r.Right = min(r.Right, r.Left+line.charX[run.end])
	r.Left += line.charX[run.start]
	return r
}

func (t *transcriptCanvas) codeAt(x, y int32) *codeCard {
	y += t.scrollY
	i := t.layout.bubbleAt(y)
	if i < len(t.layout.bubbles) {
		cards := t.layout.bubbles[i].cards
		for j := range cards {
			if ptInRect(cards[j].copyBtnRect, x, y) {
				return &cards[j]
			}
		}
	}
	return nil
}

func (t *transcriptCanvas) hover(x, y int32) {
	if card := t.codeAt(x, y); card != t.hotCode {
		t.hotCode = card
		invalidate(t.hwnd)
	}
	bar := t.onBar(x)
	i, ok := t.layout.hitTestUndo(x, y+t.scrollY)
	if !ok {
		i = -1
	}
	_, j, _ := t.layout.hitTestChoice(x, y+t.scrollY)
	attE, attK := t.attachAt(x, y)
	speech := t.speechAt(x, y)
	rewind := t.rewindAt(x, y)
	if speech != t.hotSpeech || rewind != t.hotRewind || bar != t.hotBar || i != t.hotUndo || j != t.hotChoice || attE != t.hotAttachEntry || attK != t.hotAttachIdx {
		t.hotSpeech = speech
		t.hotRewind = rewind
		t.hotChoice = j
		t.hotAttachEntry, t.hotAttachIdx = attE, attK
		t.hotBar, t.hotUndo = bar, i
		invalidate(t.hwnd)
	}
}

func (t *transcriptCanvas) attachAt(x, y int32) (int, int) {
	i, k, ok := t.layout.hitTestAttachment(x, y+t.scrollY)
	if !ok || i >= len(t.owner.entries) || k >= len(t.owner.entries[i].attachments) {
		return -1, -1
	}
	if !t.owner.entries[i].attachments[k].clickable() {
		return -1, -1
	}
	return i, k
}

func (t *transcriptCanvas) stopDrag() {
	procKillTimer.Call(t.hwnd, 1)
	t.selecting, t.dragging, t.pressed = false, false, nil
	t.pressedChoice = nil
	t.pressedCode = nil
	t.pressedSpeech = 0
	t.pressedRewind = 0
	t.pressedAttachEntry = 0
	t.pressedAttachIdx = -1
	t.autoScrolling = false
	invalidate(t.hwnd)
}

func (t *transcriptCanvas) extend(x, y int32) {
	if i, k, ok := t.layout.hitTestText(x, y+t.scrollY); ok {
		t.caret = textPos{i, k}
		invalidate(t.hwnd)
	}
}

func (t *transcriptCanvas) down(x, y int32, dbl bool) {
	setFocus(t.hwnd)
	t.owner.kbdNav = false
	l := &t.layout
	if t.onBar(x) {
		thumb := t.thumbRect(l)
		switch {
		case y < thumb.Top:
			t.scroll(t.scrollY - t.viewportH)
		case y >= thumb.Bottom:
			t.scroll(t.scrollY + t.viewportH)
		default:
			t.takeOver()
			t.dragging = true
			t.dragOffset = y - thumb.Top
			procSetCapture.Call(t.hwnd)
			invalidate(t.hwnd)
		}
		return
	}
	if card := t.codeAt(x, y); card != nil {
		t.pressedCode = card
		procSetCapture.Call(t.hwnd)
		invalidate(t.hwnd)
		return
	}
	if i := t.speechAt(x, y); i >= 0 {
		t.pressedSpeech = t.owner.entries[i].id
		procSetCapture.Call(t.hwnd)
		return
	}
	if i := t.rewindAt(x, y); i >= 0 {
		t.pressedRewind = t.owner.entries[i].id
		invalidate(t.hwnd)
		procSetCapture.Call(t.hwnd)
		return
	}
	if i, k := t.attachAt(x, y); i >= 0 {
		t.pressedAttachEntry = t.owner.entries[i].id
		t.pressedAttachIdx = k
		invalidate(t.hwnd)
		procSetCapture.Call(t.hwnd)
		return
	}
	if i, j, ok := l.hitTestChoice(x, y+t.scrollY); ok {
		if t.owner.busy || i >= len(t.owner.entries) || j >= len(t.owner.entries[i].choices) {
			return
		}
		t.pressedChoice = &t.owner.entries[i].choices[j]
		invalidate(t.hwnd)
		procSetCapture.Call(t.hwnd)
		return
	}
	if i, ok := l.hitTestUndo(x, y+t.scrollY); ok {
		t.pressed = t.owner.entries[i].turn
		procSetCapture.Call(t.hwnd)
		return
	}
	i, k, ok := l.hitTestText(x, y+t.scrollY)
	if !ok {
		return
	}
	text := entryVisibleText(t.owner.entries[i])
	delay, _, _ := doubleClickTime.Call()
	dx, dy := x-t.doublePt.X, y-t.doublePt.Y
	triple := time.Since(t.doubleAt) <= time.Duration(delay)*time.Millisecond && dx*dx+dy*dy <= l.px(5)*l.px(5)
	t.doubleAt = time.Time{}
	a, b := k, k
	if triple {
		a, b = paragraphBounds(text, k)
	} else if dbl {
		t.doubleAt = time.Now()
		t.doublePt = point{x, y}
		line := l.lines[l.nearest(y+t.scrollY)]
		// Word selection uses the glyph under the pointer, not the closest caret.
		if k > line.startRune && k <= line.endRune && x < line.rect.Left+line.charX[k-line.startRune] {
			k--
		}
		a, b = wordBounds(text, k)
		for a > line.startRune && line.charX[a-line.startRune] == line.charX[a-line.startRune-1] {
			a--
		}
		for b > line.startRune && b < line.endRune && line.charX[b-line.startRune] == line.charX[b-line.startRune-1] {
			b++
		}
	} else {
		t.selecting = true
		procSetCapture.Call(t.hwnd)
	}
	t.anchor, t.caret = textPos{i, a}, textPos{i, b}
	invalidate(t.hwnd)
}

func (t *transcriptCanvas) copySelection() {
	if text := extractSelectedText(t.owner.entries, t.anchor, t.caret); text != "" {
		t.copyText(t.hwnd, text)
	}
}

func (t *transcriptCanvas) contextMenu(p point) {
	if p.X == -1 && p.Y == -1 {
		r := getWindowRect(t.hwnd)
		p = point{r.Left + 8, r.Top + 8}
	}
	local := p
	procScreenToClient.Call(t.hwnd, uintptr(unsafe.Pointer(&local)))
	y := local.Y + t.scrollY
	i := t.layout.bubbleAt(y)
	entries := t.owner.entries
	single := i < len(entries) && i < len(t.layout.bubbles) && ptInRect(t.layout.bubbles[i].rect, local.X, y)
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	add := func(id uintptr, key string) {
		procAppendMenuW.Call(menu, 0, id, uintptr(unsafe.Pointer(u16ptr(T(key)))))
	}
	if t.anchor != t.caret {
		add(1, "chat.copy_selection")
	}
	if single {
		add(2, "chat.copy_message")
		if entries[i].copySource != nil {
			add(5, "chat.proposal_save")
		}
		if entries[i].kind == eYou && !t.owner.busy && !t.owner.reading {
			add(4, "chat.return_to_question")
		}
	} else {
		add(3, "chat.copy_all")
	}
	id, _, _ := procTrackPopupMenu.Call(menu, 0x102, uintptr(p.X), uintptr(p.Y), 0, t.hwnd, 0)
	switch id {
	case 1:
		t.copySelection()
	case 2:
		t.copyText(t.hwnd, crlf(entryVisibleText(entries[i])))
	case 3:
		t.copyText(t.hwnd, string(utf16.Decode(t.plain())))
	case 4:
		t.owner.returnToQuestion(i)
	case 5:
		t.owner.saveReplyCopy(entries[i])
	}
}

func (t *transcriptCanvas) scrollCommand(code uintptr) {
	y := t.scrollY
	switch code {
	case 0:
		y -= t.owner.lineH
	case 1:
		y += t.owner.lineH
	case 2:
		y -= t.viewportH
	case 3:
		y += t.viewportH
	case 6:
		y = 0
	case 7:
		y = t.maxScroll()
	default:
		return
	}
	t.scroll(y)
}

func (t *transcriptCanvas) offsetPos(n int) textPos {
	var end textPos
	for i, e := range t.owner.entries {
		end = textPos{entryIdx: i}
		for _, r := range entryVisibleText(e) {
			// Go 1.22 lacks utf16.RuneLen. Round split pairs down.
			units := 1
			if r > 0xffff {
				units = 2
			}
			if n < units {
				return end
			}
			n -= units
			end.runeIdx++
		}
		if n <= 0 {
			return end
		}
		n -= 2 // CRLF
	}
	return end
}

func (t *transcriptCanvas) handle(msg uint32, wp uintptr, lp uintptr) uintptr {
	h := t.hwnd
	x, y := int32(int16(loword(lp))), int32(int16(hiword(lp)))
	switch msg {
	case wmDestroy:
		t.stopDrag()
		transcripts.Delete(h)
		t.surface.free()
		t.hwnd = 0
		return 0
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		t.paint()
		return 0
	case wmSize:
		t.update(len(t.layout.bubbles))
		return 0
	case wmGetTextLength:
		return uintptr(len(t.plain()))
	case wmGetText:
		if wp == 0 || lp == 0 {
			return 0
		}
		src := t.plain()
		n := int(min(wp-1, uintptr(len(src))))
		if n > 0 && n < len(src) && utf16.IsSurrogate(rune(src[n-1])) && src[n-1] < 0xdc00 {
			n--
		}
		// LPARAM is also used for packed coordinates and integer sentinels.
		// Keep it scalar across Go stack growth.
		buf := make([]uint16, n+1)
		copy(buf, src[:n])
		procRtlMoveMemory.Call(lp, uintptr(unsafe.Pointer(&buf[0])), uintptr(2*len(buf)))
		return uintptr(n)
	case wmTranscriptScrollInfo:
		// WM_APP payloads are not marshaled. Accept scalar queries only.
		if lp == 0 {
			switch wp {
			case 1:
				return uintptr(t.scrollY)
			case 2:
				return uintptr(t.contentH)
			case 3:
				return uintptr(t.viewportH)
			case 4:
				return uintptr(t.maxScroll())
			case 5:
				return uintptr(t.distToBottom())
			}
		}
		return 0
	case wmVScroll:
		t.scrollCommand(uintptr(loword(wp)))
		return 0
	case wmMouseWheel:
		t.wheel += int32(int16(hiword(wp))) * 3 * t.owner.lineH
		t.scroll(t.scrollY - t.wheel/120)
		t.wheel %= 120
		p := t.cursorPoint()
		t.hover(p.X, p.Y)
		return 0
	case emSetSel:
		if int32(wp) < 0 {
			t.anchor = t.caret
			invalidate(h)
			return 0
		}
		t.anchor = t.offsetPos(int(int32(wp)))
		n := int(int32(lp))
		if n < 0 {
			n = 1<<31 - 1
		}
		t.caret = t.offsetPos(n)
		invalidate(h)
		return 0
	case wmCopy:
		t.copySelection()
		return 0
	case wmKeyDown:
		if getKeyState(vkControl) < 0 && getKeyState(vkMenu) >= 0 {
			switch wp {
			case 'A':
				sendMsg(h, emSetSel, 0, ^uintptr(0))
				return 0
			case 'C':
				t.copySelection()
				return 0
			}
		}
		switch wp {
		case 0x21, 0x22:
			t.scrollCommand(wp - 0x21 + 2)
		case 0x23:
			t.scrollCommand(7)
		case 0x24:
			t.scrollCommand(6)
		case 0x26:
			t.scrollCommand(0)
		case 0x28:
			t.scrollCommand(1)
		}
		return 0
	case wmRButtonUp:
		r := getWindowRect(h)
		t.contextMenu(point{r.Left + x, r.Top + y})
		return 0
	case wmContextMenu:
		t.contextMenu(point{x, y})
		return 0
	case wmLButtonDown, wmLButtonDblClk:
		t.down(x, y, msg == wmLButtonDblClk)
		return 0
	case wmMouseMove:
		trackLeave(h)
		if t.dragging {
			t.scroll(t.dragPosition(y-t.dragOffset, t.thumbRect(&t.layout).h()))
		} else if t.selecting {
			t.extend(x, y)
			outside := y < 0 || y >= t.viewportH
			if outside != t.autoScrolling {
				t.autoScrolling = outside
				if outside {
					procSetTimer.Call(h, 1, 45, 0)
				} else {
					procKillTimer.Call(h, 1)
				}
			}
		}
		t.hover(x, y)
		return 0
	case wmTimer:
		if wp == 2 {
			was := t.distToBottom() == 0
			if t.anchorEntryID == 0 || !t.advanceAnchor() {
				t.anchorMoving = false
				procKillTimer.Call(h, 2)
			}
			t.changed(was)
			return 0
		}
		if wp == 1 && t.selecting {
			p := t.cursorPoint()
			if p.Y < 0 {
				t.scrollCommand(0)
			} else if p.Y >= t.viewportH {
				t.scrollCommand(1)
			}
			t.extend(p.X, p.Y)
		}
		return 0
	case wmMouseLeave:
		t.hover(-1, -1)
		return 0
	case wmCaptureChanged:
		t.stopDrag()
		return 0
	case wmLButtonUp:
		if card := t.pressedCode; card != nil {
			t.stopDrag()
			procReleaseCapture.Call()
			if t.codeAt(x, y) == card {
				t.copyText(h, crlf(card.body))
			}
			return 0
		}
		if id := t.pressedSpeech; id != 0 {
			t.stopDrag()
			procReleaseCapture.Call()
			if i := t.speechAt(x, y); i >= 0 && t.owner.entries[i].id == id {
				t.owner.speakEntry(i)
			}
			return 0
		}
		if id := t.pressedRewind; id != 0 {
			t.stopDrag()
			procReleaseCapture.Call()
			if i := t.rewindAt(x, y); i >= 0 && t.owner.entries[i].id == id {
				t.owner.returnToQuestion(i)
			}
			return 0
		}
		if id, k := t.pressedAttachEntry, t.pressedAttachIdx; id != 0 && k >= 0 {
			t.stopDrag()
			procReleaseCapture.Call()
			if i, k2 := t.attachAt(x, y); i >= 0 && k2 == k && t.owner.entries[i].id == id {
				t.owner.openEntryAttachment(i, k)
			}
			return 0
		}
		pressed := t.pressed
		choice := t.pressedChoice
		if t.selecting {
			t.extend(x, y)
		}
		if t.selecting || t.dragging || pressed != nil || choice != nil {
			t.stopDrag()
			procReleaseCapture.Call()
		}
		if choice != nil {
			if i, j, ok := t.layout.hitTestChoice(x, y+t.scrollY); ok && i < len(t.owner.entries) && j < len(t.owner.entries[i].choices) && choice == &t.owner.entries[i].choices[j] {
				t.hotChoice = -1
				t.owner.onChoiceClick(*choice)
			}
			return 0
		}
		if i, ok := t.layout.hitTestUndo(x, y+t.scrollY); ok && pressed != nil && t.owner.entries[i].turn == pressed && t.onUndoTurn != nil {
			t.onUndoTurn(pressed)
		}
		return 0
	case wmSetCursor:
		p := t.cursorPoint()
		cursor := uintptr(idcArrow)
		_, _, chip := t.layout.hitTestChoice(p.X, p.Y+t.scrollY)
		attE, _ := t.attachAt(p.X, p.Y)
		chip = chip || t.codeAt(p.X, p.Y) != nil || t.speechAt(p.X, p.Y) >= 0 || t.rewindAt(p.X, p.Y) >= 0 || attE >= 0
		if _, ok := t.layout.hitTestUndo(p.X, p.Y+t.scrollY); ok || chip {
			cursor = idcHand
		} else if len(t.layout.lines) > 0 && ptInRect(t.layout.lines[t.layout.nearest(p.Y+t.scrollY)].rect, p.X, p.Y+t.scrollY) {
			cursor = 32513
		}
		setCursor(loadCursor(cursor))
		return 1
	}
	r, _, _ := procDefWindowProcW.Call(h, uintptr(msg), wp, lp)
	return r
}

func (t *transcriptCanvas) resetSelection() {
	if t != nil {
		t.anchor, t.caret = textPos{}, textPos{}
		t.resetFollow()
	}
}

func (t *transcriptCanvas) takeOver() {
	t.manual = true
	t.anchorMoving = false
	t.anchorEntryID = 0
	if t.hwnd != 0 {
		procKillTimer.Call(t.hwnd, 2)
	}
}
func (t *transcriptCanvas) resetFollow() {
	t.takeOver()
	t.followTail = true
	t.manual = false
}
func (t *transcriptCanvas) advanceAnchor() bool {
	d := t.anchorTarget - t.scrollY
	if d > 0 {
		t.scrollY += (d + 2) / 3
	} else {
		t.scrollY = t.anchorTarget
	}
	return t.scrollY != t.anchorTarget
}
