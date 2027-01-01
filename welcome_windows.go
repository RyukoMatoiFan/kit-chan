//go:build windows

package main

import (
	"strings"
	"time"
	"unsafe"
)

const (
	welcomeStarterFiles  = 1
	welcomeStarterScreen = 2
	welcomeStarterPCHelp = 3
	welcomeStarterScam   = 4
	welcomeStarterSort   = 5
	welcomeStarterFamily = 6
	welcomeStarterMore   = 7
	welcomeDraft         = 8
	welcomeProfile       = 99
	welcomeTopic         = 100
)

// welcomeSpan is a single drawn line of the greeting body on the welcome canvas.
type welcomeSpan struct {
	text string
	x, y int32
}

// welcomeItem is one clickable text action in the vertical starter list.
type welcomeItem struct {
	id       int
	key      string
	text     string
	hitRect  rect
	textRect rect
	lines    []welcomeSpan
}

func (c *chatWindow) setStarterHits(hits map[string]int) {
	if len(hits) == 0 {
		c.starterHits = nil
	} else {
		cp := make(map[string]int, len(hits))
		for k, v := range hits {
			if v > 0 {
				cp[k] = v
			}
		}
		c.starterHits = cp
	}
	if c.hwnd != 0 && c.welcomeCanvasVisible() {
		c.refreshWelcomeRegion(c.welcome.bounds)
	}
}

func (c *chatWindow) recordStarterUse(key string) {
	if key == "" {
		return
	}
	if c.starterHits == nil {
		c.starterHits = make(map[string]int)
	}
	c.starterHits[key]++
	if c.onStarterUsed != nil {
		c.onStarterUsed(key)
	}
}

type welcomeStarterSpec struct {
	id   int
	key  string
	text string
}

func (c *chatWindow) orderedWelcomeStarters() []welcomeStarterSpec {
	if len(c.pendingAttachments) > 0 {
		if len(c.files()) == 0 {
			return []welcomeStarterSpec{{welcomeDraft, "", T("chat.describe")}, {welcomeDraft + 1, "", T("chat.explain")}}
		}
		return []welcomeStarterSpec{{welcomeDraft, "", T("chat.summarize")}, {welcomeDraft + 1, "", T("chat.check")}, {welcomeDraft + 2, "", T("chat.main_points")}}
	}
	items := []welcomeStarterSpec{
		{welcomeStarterFiles, "files", T("start.find")},
		{welcomeStarterScam, "scam", T("start.scam")},
		{welcomeStarterScreen, "screen", T("start.window")},
		{welcomeStarterSort, "sort", T("start.sort")},
		{welcomeStarterPCHelp, "pc_help", T("start.help")},
		{welcomeStarterFamily, "family", T("start.family")},
	}
	if !c.welcomeMore {
		return append(items[:4:4], welcomeStarterSpec{welcomeStarterMore, "more", T("start.more")})
	}
	return items
}

// welcomeLayout caches geometry for the empty-state inline welcome canvas.
type welcomeLayout struct {
	valid        bool
	bounds       rect
	nameRect     rect
	lines        []welcomeSpan
	hintLines    []welcomeSpan
	hintThread   rect
	hintIsError  bool
	trigText     string
	trigRect     rect
	threadRect   rect
	items        []welcomeItem
	intro        welcomeItem
	topics       []welcomeItem
	topicHeading rect
}

// welcomeCanvasVisible reports whether the clean empty-state greeting canvas
// should be painted directly on the card instead of the RichEdit transcript.
// Remains active after picking any starter action or transient status/error
// until a real conversation starts, keeping one consistent visual style.
func (c *chatWindow) welcomeCanvasVisible() bool {
	if c.topics.active || c.inPanel() || len(c.history) != 0 || c.busy || (!c.keyOpen && c.composerLines > 1) ||
		c.followupPromptOpen || c.suggestedAction != "" {
		return false
	}
	if len(c.entries) == 0 {
		return false
	}
	for _, e := range c.entries {
		if e.kind == eYou || e.kind == eKit || e.kind == folderGrantCard || e.kind == folderGrantReceipt || len(e.choices) > 0 {
			return false
		}
	}
	return true
}

func (c *chatWindow) welcomeLineStep() int32 {
	lh := c.lineH
	if lh < c.px(18) {
		lh = c.px(20)
	}
	return lh + c.px(5)
}

// wrapWelcomeText breaks greeting text into visual lines fitting maxW using the main font.
func (c *chatWindow) wrapWelcomeText(text string, startX, startY, maxW int32) ([]welcomeSpan, int32, int32) {
	return c.wrapWelcomeTextFont(c.font, text, startX, startY, maxW)
}

// wrapWelcomeTextFont breaks text into visual lines fitting maxW using the given font,
// returning the lines and the end cursor (endX, endY) right after the last word.
func (c *chatWindow) wrapWelcomeTextFont(font uintptr, text string, startX, startY, maxW int32) ([]welcomeSpan, int32, int32) {
	if font == 0 {
		font = c.font
	}
	if maxW < c.px(80) {
		maxW = c.px(80)
	}
	step := c.welcomeLineStep()
	if font == c.fontSmall {
		step -= c.px(3)
		if step < c.px(16) {
			step = c.px(16)
		}
	}
	spaceW := c.measureTextW(font, " ")
	if spaceW < c.px(4) {
		spaceW = c.px(4)
	}

	words := strings.Fields(text)
	if len(words) == 0 {
		return nil, startX, startY
	}

	var spans []welcomeSpan
	var cur strings.Builder
	curW := int32(0)
	curY := startY

	flush := func() {
		if cur.Len() > 0 {
			spans = append(spans, welcomeSpan{text: cur.String(), x: startX, y: curY})
			cur.Reset()
			curW = 0
		}
	}

	for _, w := range words {
		ww := c.measureTextW(font, w)
		// Handle long unspaced strings (e.g. CJK without spaces) by rune wrapping.
		if ww > maxW {
			if cur.Len() > 0 {
				flush()
				curY += step
			}
			var chunk strings.Builder
			for _, r := range w {
				cand := chunk.String() + string(r)
				if chunk.Len() > 0 && c.measureTextW(font, cand) > maxW {
					spans = append(spans, welcomeSpan{text: chunk.String(), x: startX, y: curY})
					curY += step
					chunk.Reset()
				}
				chunk.WriteRune(r)
			}
			if chunk.Len() > 0 {
				cur.WriteString(chunk.String())
				curW = c.measureTextW(font, cur.String())
			}
			continue
		}
		if cur.Len() == 0 {
			cur.WriteString(w)
			curW = ww
			continue
		}
		cand := cur.String() + " " + w
		candW := c.measureTextW(font, cand)
		if candW <= maxW {
			cur.Reset()
			cur.WriteString(cand)
			curW = candW
		} else {
			flush()
			curY += step
			cur.WriteString(w)
			curW = ww
		}
	}

	endX := startX + curW
	endY := curY
	flush()
	return spans, endX, endY
}

func (c *chatWindow) computeWelcomeLayout(m, startY, w int32) welcomeLayout {
	var wl welcomeLayout
	if !c.welcomeCanvasVisible() || w <= 0 {
		return wl
	}
	wl.valid = true
	lh := c.lineH
	if lh < c.px(18) {
		lh = c.px(20)
	}

	// Greeting body starts cleanly right under the header hairline (no duplicate name).
	wl.nameRect = rect{m, startY, m + w, startY}
	bodyY := startY + c.px(2)

	// Greeting body lines
	greet := strings.TrimSpace(c.entries[0].text)
	if len(c.pendingAttachments) > 0 {
		greet = T("chat.attachment_question")
	}
	spans, _, endY := c.wrapWelcomeText(greet, m, bodyY, w)
	wl.lines = spans

	var bottomY int32

	curY := endY + lh + c.px(8)
	threadX, threadW := m, c.px(2)
	step := max(c.smallH, c.px(16))
	var pinned []chatSession
	if c.historyStore != nil {
		pinned = c.historyStore.listPinnedTopics()
	}
	gap, chipH := c.px(6), max(step+c.px(8), c.px(32))
	chip := func(key, label string, r rect) {
		wl.topics = append(wl.topics, welcomeItem{id: welcomeTopic + len(wl.topics), key: key, text: label, hitRect: r})
	}
	if len(pinned) > 0 {
		label := "+ " + T("topic.short")
		right := m + w
		left := right - min(w/2, c.measureTextW(c.fontSmall, label)+c.px(20))
		wl.topicHeading = rect{m, curY, left - gap, curY + chipH}
		cols := (w - gap) / 2
		for i, a := range pinned[:min(4, len(pinned))] {
			x := m + int32(i%2)*(cols+gap)
			top := curY + int32(i/2+1)*(chipH+gap)
			chip(a.ID, topicLabel(a), rect{x, top, x + cols, top + chipH})
		}
		chip("", label, rect{left, curY, right, curY + chipH})
		curY += int32(1+(min(4, len(pinned))+1)/2) * (chipH + gap)
	}
	for _, it := range c.orderedWelcomeStarters() {
		inset := c.px(40)
		row := max(c.px(44), step+c.px(24))
		width := w
		if it.id == welcomeStarterMore || it.id >= welcomeDraft {
			inset = c.px(10)
			row = max(c.px(32), step+c.px(8))
			width = min(w, c.measureTextW(c.fontSmall, it.text)+2*inset+c.px(4))
		}
		lines, _, _ := c.wrapWelcomeTextFont(c.fontSmall, it.text, 0, 0, width-inset-c.px(10))
		row = max(row, int32(len(lines))*step+c.px(8))
		hit := rect{m, curY, m + width, curY + row}
		tr := rect{m + inset, curY, hit.Right - c.px(10), hit.Bottom}
		for i := range lines {
			lines[i].y = curY + (row-int32(len(lines))*step)/2 + int32(i)*step
		}
		wl.items = append(wl.items, welcomeItem{id: it.id, key: it.key, text: it.text, lines: lines, hitRect: hit, textRect: tr})
		bottomY = hit.Bottom
		curY = bottomY + c.px(4)
	}
	if c.historyStore != nil && len(pinned) == 0 && len(wl.items) > 0 {
		last := wl.items[len(wl.items)-1].hitRect
		label := "+ " + T("topic.create")
		width := min(w, c.measureTextW(c.fontSmall, label)+c.px(20))
		top := last.Top
		if m+w-width < last.Right+gap {
			top = curY
		}
		chip("", label, rect{m + w - width, top, m + w, top + chipH})
		bottomY = max(bottomY, top+chipH)
	}
	if c.offerProfile() && len(wl.items) > 0 {
		text := T("profile.meet")
		width := min(w, c.measureTextW(c.fontSmall, text)+c.px(24))
		last := wl.items[len(wl.items)-1].hitRect
		left, top, right := last.Right+gap, last.Top, m+w
		for _, topic := range wl.topics {
			if topic.hitRect.Bottom > top && topic.hitRect.Top < top+chipH {
				right = min(right, topic.hitRect.Left-gap)
			}
		}
		if left+width > right {
			left, top = m, bottomY+gap
		}
		wl.intro = welcomeItem{id: welcomeProfile, text: text, hitRect: rect{left, top, left + width, top + chipH}}
		bottomY = max(bottomY, top+chipH)
	}
	wl.threadRect = rect{}

	// Render the latest status/error note cleanly below the starter list.
	if len(c.entries) > 1 && !c.missingKey() {
		last := c.entries[len(c.entries)-1]
		if hint := strings.TrimSpace(last.text); hint != "" && hint != greet {
			hintY := bottomY + c.px(10)
			hintTextX := m + c.px(11)
			hSpans, _, hEndY := c.wrapWelcomeTextFont(c.fontSmall, hint, hintTextX, hintY, w-c.px(11))
			wl.hintLines = hSpans
			wl.hintIsError = last.kind == eErr
			if len(hSpans) > 0 {
				smallLH := c.lineH - c.px(2)
				if smallLH < c.px(16) {
					smallLH = c.px(16)
				}
				wl.hintThread = rect{threadX, hintY + c.px(2), threadX + threadW, hEndY + smallLH - c.px(2)}
				bottomY = hEndY + smallLH
			}
		}
	}

	wl.bounds = rect{m - c.px(4), startY - c.px(2), m + w + c.px(4), bottomY + c.px(4)}
	return wl
}

// paintWelcome renders the empty-state greeting directly onto the card DC
// with zero child Win32 buttons and crisp SDF anti-aliased accents.
func (c *chatWindow) paintWelcome(dc uintptr) {
	wl := c.welcome
	if !wl.valid || !c.welcomeCanvasVisible() {
		return
	}
	v := c.welcomeView
	saved, _, _ := saveWelcomeDC.Call(dc)
	defer restoreWelcomeDC.Call(dc, saved)
	clipWelcomeDC.Call(dc, uintptr(v.Left), uintptr(v.Top), uintptr(v.Right), uintptr(v.Bottom))
	defer c.drawCanvasFocus(c.hwnd, dc, 0)
	scale := float64(c.dpi) / 96.0
	if scale <= 0 {
		scale = 1.0
	}

	for _, sp := range wl.lines {
		sr := rect{sp.x, sp.y, wl.nameRect.Right, sp.y + c.lineH + c.px(4)}
		drawColorText(dc, sr, sp.text, c.font, bodyStyle, inkClr, dtLeft|dtSingleLine|dtNoPrefix)
	}

	if wl.topicHeading.w() > 0 {
		drawPanelText(dc, c.fontSmallBold, T("topic.mine"), wl.topicHeading, mutedClr, dtLeft)
	}
	chips := wl.topics
	if wl.intro.id != 0 {
		chips = append(chips, wl.intro)
	}
	for _, it := range chips {
		r := it.hitRect
		fill, ring, ink := uiPalette.blushFill, uiPalette.blushRing, uiPalette.blushInk
		if it.id == welcomeProfile {
			fill, ring, ink = chipFill, borderClr, kitClr
		}
		if c.welcomeHover == it.id {
			fill = uiPalette.surfaceHoverAccent
		}
		if c.welcomePressed == it.id {
			fill = ring
		}
		cv := newAACanvas(int(r.w()), int(r.h()), colorFromRef(bgClr))
		cv.fillRoundRect(0, 0, float64(r.w()), float64(r.h()), float64(r.h())/2, colorFromRef(fill), true, max(1, scale), colorFromRef(ring))
		cv.blitTo(dc, r.Left, r.Top)
		r.Left += c.px(8)
		r.Right -= c.px(8)
		drawPanelText(dc, c.fontSmall, it.text, r, ink, dtCenter)
	}
	if len(wl.items) > 0 {
		step := max(c.smallH, c.px(16))
		icons := [...]vectorIcon{icoNone, icoAttach, icoScreen, icoSliders, icoShield, icoCopy, icoActionArrow}
		for _, it := range wl.items {
			r := it.hitRect
			hot := c.welcomeHover == it.id || c.welcomePressed == it.id
			fill, ink := uiPalette.surfaceTinted, inkClr
			if hot {
				fill = uiPalette.surfaceHover
			}
			if it.id == welcomeStarterMore {
				ink = linkClr
				if !hot {
					fill = bgClr
				}
			}
			cv := newAACanvas(int(r.w()), int(r.h()), colorFromRef(bgClr))
			cv.fillRoundRect(0, 0, float64(r.w()), float64(r.h()), float64(uiMetrics.R8)*scale, colorFromRef(fill), hot, max(1, scale), colorFromRef(compBorder))
			if it.id < len(icons) {
				cv.drawVectorIcon(icons[it.id], 21*scale, float64(r.h())/2, 19*scale, colorFromRef(ink))
			}
			cv.blitTo(dc, r.Left, r.Top)
			align := uintptr(dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis | dtNoPrefix)
			for _, line := range it.lines {
				tr := it.textRect
				tr.Top = line.y
				tr.Bottom = tr.Top + step
				drawColorText(dc, tr, line.text, c.fontSmall, bodyStyle, ink, align)
			}
		}
	}

	// 3. Optional status/hint note below the starter list
	if len(wl.hintLines) > 0 {
		if wl.hintThread.w() > 0 && wl.hintThread.h() > 0 {
			tw, th := int(wl.hintThread.w()), int(wl.hintThread.h())
			barClr := kitClr
			if wl.hintIsError {
				barClr = errClr
			}
			cv := newAACanvas(tw, th, colorFromRef(bgClr))
			cv.fillRoundRect(0, 0, float64(tw), float64(th), float64(tw)*0.5, colorFromRef(barClr), false, 0, aaColor{})
			cv.blitTo(dc, wl.hintThread.Left, wl.hintThread.Top)
		}
		hintFont := c.fontSmall
		if hintFont == 0 {
			hintFont = c.font
		}
		ink := mutedClr
		if wl.hintIsError {
			ink = errClr
		}
		for _, sp := range wl.hintLines {
			sr := rect{sp.x, sp.y, wl.nameRect.Right, sp.y + c.lineH + c.px(2)}
			drawColorText(dc, sr, sp.text, hintFont, bodyStyle, ink, dtLeft|dtSingleLine|dtNoPrefix)
		}
	}
}

func ptInRect(r rect, x, y int32) bool {
	return r.w() > 0 && r.h() > 0 && x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

// welcomeHitTest returns the action ID under (x,y), or 0.
func (c *chatWindow) welcomeHitTest(x, y int32) int {
	if !c.welcome.valid || !c.welcomeCanvasVisible() {
		return 0
	}
	if ptInRect(c.welcome.intro.hitRect, x, y) && (c.welcomeView.w() == 0 || ptInRect(c.welcomeView, x, y)) {
		return welcomeProfile
	}
	for _, it := range c.welcome.topics {
		if (c.welcomeView.w() == 0 || ptInRect(c.welcomeView, x, y)) && ptInRect(it.hitRect, x, y) {
			return it.id
		}
	}
	for _, it := range c.welcome.items {
		if (c.welcomeView.w() == 0 || ptInRect(c.welcomeView, x, y)) && ptInRect(it.hitRect, x, y) {
			return it.id
		}
	}
	return 0
}

func (c *chatWindow) invalidateWelcome() {
	if c.hwnd == 0 {
		return
	}
	if c.welcome.valid && c.welcome.bounds.w() > 0 && c.welcome.bounds.h() > 0 {
		r := c.welcome.bounds
		procInvalidateRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r)), 0)
		return
	}
	invalidate(c.hwnd)
}

func (c *chatWindow) refreshWelcomeRegion(oldBounds rect) {
	c.fitWindow()
	r := c.welcome.bounds
	if oldBounds.w() > 0 && oldBounds.h() > 0 {
		if r.w() <= 0 || r.h() <= 0 {
			r = oldBounds
		} else {
			if oldBounds.Left < r.Left {
				r.Left = oldBounds.Left
			}
			if oldBounds.Top < r.Top {
				r.Top = oldBounds.Top
			}
			if oldBounds.Right > r.Right {
				r.Right = oldBounds.Right
			}
			if oldBounds.Bottom > r.Bottom {
				r.Bottom = oldBounds.Bottom
			}
		}
	}
	if r.w() > 0 && r.h() > 0 {
		procInvalidateRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r)), 0)
	} else {
		c.invalidateWelcome()
	}
}

func (c *chatWindow) setWelcomeHint(hint string) {
	if len(c.entries) > 1 && !c.missingKey() {
		c.entries[len(c.entries)-1].text = hint
		c.entries[len(c.entries)-1].kind = eMeta
		c.renderTranscript()
	} else {
		c.appendMeta(hint)
	}
}

func (c *chatWindow) onWelcomeClick(hit int) {
	c.onWelcomeClickAt(hit, time.Now())
}

func (c *chatWindow) onWelcomeClickAt(hit int, now time.Time) {
	if !c.welcomeCanvasVisible() {
		return
	}
	if hit == welcomeProfile && c.offerProfile() {
		c.startIntro()
		return
	}
	for _, it := range c.welcome.topics {
		if hit == it.id {
			c.welcomeHover, c.welcomePressed = 0, 0
			if it.key == "" {
				c.openTopicPanel(idTopicNew)
			} else {
				c.selectSession(it.key)
			}
			return
		}
	}
	for _, it := range c.orderedWelcomeStarters() {
		if it.id != hit {
			continue
		}
		if !c.acceptQuickClick(now) {
			return
		}
		c.welcomeHover, c.welcomePressed = 0, 0
		if hit == welcomeStarterMore {
			c.welcomeMore = true
			c.fitWindow()
			return
		}
		if hit >= welcomeDraft {
			c.setInputText(it.text)
			c.refreshSend()
			c.focusActiveControl()
			return
		}
		c.welcomeMore = false
		c.recordStarterUse(it.key)
		if c.runner != nil && c.localStarter(hit) {
			return
		}
		prompt := it.text
		if hit == welcomeStarterSort {
			prompt = T("chat.files_draft")
		}
		setWindowText(c.hInput, prompt)
		c.refreshSend()
		if c.hInput != 0 {
			c.doSend()
		}
		if !c.busy {
			c.fitWindow()
		}
		c.focusActiveControl()
		return
	}
}

// hideAndResetIfIdle hides the chat window and, when no real conversation or
// active draft/attachment is in progress, cleanly restores the fresh welcome
// screen so "Показать, что я умею" is always available again next time.
func (c *chatWindow) hideAndResetIfIdle() {
	c.notebooks.flush(c.sessionID)
	if !c.busy {
		c.stopThinking()
	}
	c.clearSad()
	c.tts.Stop()
	showWindow(c.hwnd, swHide)
	if len(c.entries) != 0 || len(c.history) != 0 || c.busy || len(c.pendingAttachments) > 0 {
		return
	}
	if c.hInput != 0 && strings.TrimSpace(getWindowText(c.hInput)) != "" {
		return
	}
	c.clearLocal()
	c.tipsOpen = false
	c.welcomeHover = 0
	c.welcomePressed = 0
	c.pcHelpMode = false
	c.followupMode = false
	c.followupPromptOpen = false
	c.suggestedAction = ""
	if len(c.entries) != 1 || c.entries[0].kind != eMeta {
		c.entries = []entry{{id: c.allocEntryID(), kind: eMeta, text: c.initialGreeting()}}
		c.renderTranscript()
	}
	c.fitWindow()
}
