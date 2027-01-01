package main

import (
	"math"
	"strings"
	"syscall"
	"unsafe"
)

type coachStepInfo struct {
	StepIndex, TotalSteps   int
	Hint, WindowTitle       string
	TargetRect, MonitorRect rect
	Warning, Confirming     bool
	Fix                     string
}

type coachAction uintptr

const (
	coachDismiss coachAction = iota
	coachDone
	coachDifferent
	coachOpen
	coachStop
	coachFix
	wmCoach = wmApp + 41
	wmPlay  = wmApp + 46
)

func placeCoachBar(t, m rect, s size2D) rect {
	w, h := s.CX, s.CY
	if w <= 0 || h <= 0 || w > m.w() || h > m.h() {
		return rect{}
	}
	x := max(m.Left, min(m.Right-w, t.Left+(t.w()-w)/2))
	y := max(m.Top, min(m.Bottom-h, t.Top+(t.h()-h)/2))
	for _, p := range []point{{x, t.Bottom + 12}, {x, t.Top - h - 12}, {t.Right + 12, y}, {t.Left - w - 12, y}} {
		if p.X >= m.Left && p.Y >= m.Top && p.X+w <= m.Right && p.Y+h <= m.Bottom {
			return rect{p.X, p.Y, p.X + w, p.Y + h}
		}
	}
	// A tight corner can still fit even when none of the margins allows a 12 px gap.
	var best rect
	score := int64(-1)
	for _, x := range []int32{m.Left, m.Right - w} {
		for _, y := range []int32{m.Top, m.Bottom - h} {
			if x < t.Right && x+w > t.Left && y < t.Bottom && y+h > t.Top {
				continue
			}
			dx, dy := int64(2*x+w-t.Left-t.Right), int64(2*y+h-t.Top-t.Bottom)
			if d := dx*dx + dy*dy; d > score {
				score = d
				best = rect{x, y, x + w, y + h}
			}
		}
	}
	return best
}

type coachTailSide int

const (
	tailNone coachTailSide = iota
	tailLeft
	tailRight
	tailTop
	tailBottom
)

type coachPairPlacement struct {
	BarRect      rect
	MascotPos    point
	TailSide     coachTailSide
	TailOffset   int32
	MascotPlaced bool
}

func placeCoachPair(target, monitor rect, mascotSize, barSize size2D) coachPairPlacement {
	return placeCoachPairWithTail(target, monitor, mascotSize, barSize, 0)
}

func placeCoachPairWithTail(target, monitor rect, mascotSize, barSize size2D, tail int32) coachPairPlacement {
	solo := coachPairPlacement{BarRect: placeCoachBar(target, monitor, barSize)}
	mw, mh, bw, bh := mascotSize.CX, mascotSize.CY, barSize.CX, barSize.CY
	if solo.BarRect.w() == 0 || mw <= 0 || mh <= 0 || mw > monitor.w() || mh > monitor.h() {
		return solo
	}
	const gap = 6
	// Try a single bounding box first so both windows stay beside the target.
	if box := placeCoachBar(target, monitor, size2D{mw + gap + bw + tail, max(mh, bh)}); box.w() > 0 {
		bw += tail
		side := tailLeft
		mx, bx := box.Left, box.Right-bw
		if target.w() > 0 && target.Left+target.Right < monitor.Left+monitor.Right {
			side = tailRight
			mx, bx = box.Right-mw, box.Left
		}
		by := box.Top + (box.h()-bh)/2
		return coachPairPlacement{rect{bx, by, bx + bw, by + bh}, point{mx, box.Top + (box.h()-mh)/2}, side, bh / 2, true}
	}
	if box := placeCoachBar(target, monitor, size2D{max(mw, bw), mh + gap + bh + tail}); box.w() > 0 {
		bh += tail
		side := tailTop
		my, by := box.Top, box.Bottom-bh
		if target.h() > 0 && box.Top >= target.Bottom {
			side = tailBottom
			my, by = box.Bottom-mh, box.Top
		}
		bx := box.Left + (box.w()-bw)/2
		return coachPairPlacement{rect{bx, by, bx + bw, by + bh}, point{box.Left + (box.w()-mw)/2, my}, side, bw / 2, true}
	}
	// Stagger the windows around the target. Each can slide to an outer
	// corner away from the other without crossing the target.
	corners := func(w, h int32) []rect {
		var out []rect
		for _, x := range []int32{monitor.Left, monitor.Right - w} {
			for _, y := range []int32{monitor.Top, monitor.Bottom - h} {
				if target.w() > 0 && target.h() > 0 && x < target.Right && x+w > target.Left && y < target.Bottom && y+h > target.Top {
					continue
				}
				out = append(out, rect{x, y, x + w, y + h})
			}
		}
		return out
	}
	spots := corners(mw, mh)
	for _, sz := range []size2D{{bw + tail, bh}, {bw, bh + tail}} {
		bw, bh := sz.CX, sz.CY
		first := placeCoachBar(target, monitor, sz)
		if first.w() == 0 {
			continue
		}
		for _, b := range append([]rect{first}, corners(bw, bh)...) {
			for _, m := range spots {
				side := tailNone
				offset := max(0, min(bh, m.Top+mh/2-b.Top))
				switch {
				case m.Right+gap <= b.Left:
					side = tailLeft
				case b.Right+gap <= m.Left:
					side = tailRight
				case m.Bottom+gap <= b.Top:
					side = tailTop
				case b.Bottom+gap <= m.Top:
					side = tailBottom
				default:
					continue
				}
				vertical := side == tailTop || side == tailBottom
				if tail > 0 && vertical != (bh > barSize.CY) {
					continue
				}
				if vertical {
					offset = max(0, min(bw, m.Left+mw/2-b.Left))
				}
				return coachPairPlacement{b, point{m.Left, m.Top}, side, offset, true}
			}
		}
	}
	return solo
}

func (b *coachBar) freeFonts() {
	for _, h := range b.fonts {
		if h != 0 {
			procDeleteObject.Call(h)
		}
	}
	b.fonts = [3]uintptr{}
}

type coachBar struct {
	fonts             [3]uintptr
	fontDPI, fontSize int32
	fontFace          string
	hwnd              uintptr
	buttons           [5]rect
	closeBtn          rect
	hovered           int
	placement         coachPairPlacement
	info              coachStepInfo
	dpi               int32
	largeText         bool
	mascotSize        size2D
	pressed           coachAction
	focus             int
	keyboard          bool
	hotkeys           bool
}

var coachProc uintptr

func init() {
	coachProc = syscall.NewCallback(func(h uintptr, msg uint32, w, l uintptr) uintptr {
		if owner, ok := playOwners.Load(h); ok {
			c := owner.(*chatWindow)
			if msg == wmChar && (w == vkTab || w == vkReturn || w == vkEscape) {
				return 0
			}
			if msg == wmHotkey {
				if w == 1 {
					postMsg(c.hwnd, wmPlay, h, uintptr(coachStop))
				}
				if w == 2 {
					procSetForegroundWindow.Call(h)
					setFocus(h)
					c.playBar.keyboard = true
					c.renderCoach()
				}
				return 0
			}
			if msg == wmKeyDown && (coachRepeatedAction(w, l) || c.coachKey(w)) {
				return 0
			}
			if msg == wmMouseMove || msg == wmMouseLeave {
				b := &c.playBar
				hover := -1
				if msg == wmMouseMove {
					trackLeave(h)
					hover = b.hit(l)
				}
				if b.hovered != hover {
					b.hovered = hover
					_ = b.create(b.info, b.dpi, b.largeText)
				}
				return 0
			}
			if msg == wmLButtonDown || msg == wmLButtonUp {
				b := &c.playBar
				prevPressed := b.pressed
				a := b.click(wmsg{Message: msg, LParam: l})
				if b.pressed != prevPressed {
					_ = b.create(b.info, b.dpi, b.largeText)
				}
				if a != coachDismiss {
					postMsg(c.hwnd, wmPlay, h, uintptr(a))
				}
				return 0
			}
			if msg == 0x0020 { // WM_SETCURSOR
				cur := loadCursor(idcArrow)
				if c.playBar.hovered >= 0 {
					cur = loadCursor(idcHand)
				}
				procSetCursor.Call(cur)
				return 1
			}
			if msg == wmClose {
				postMsg(c.hwnd, wmPlay, h, uintptr(coachStop))
				return 0
			}
		}
		if msg == 0x21 {
			return 3
		} // WM_MOUSEACTIVATE, MA_NOACTIVATE
		v, _, _ := procDefWindowProcW.Call(h, uintptr(msg), w, l)
		return v
	})
}

func coachHint(info coachStepInfo) string {
	hint := info.Hint
	if info.Warning {
		if hint != T("overlay.warning") {
			hint = T("overlay.warning") + " " + hint
		}
	} else if hint == "" {
		hint = T("overlay.click_here")
	}
	if info.TotalSteps > 0 {
		hint = T("coach.step", info.StepIndex, info.TotalSteps, hint)
	}
	return hint
}

func (b *coachBar) create(info coachStepInfo, dpi int32, largeText bool) error {
	var surface layeredSurface
	defer surface.free()
	if err := b.paint(info, dpi, largeText, &surface); err != nil {
		return err
	}
	pos := b.placement.BarRect
	return surface.commit(b.hwnd, pos.Left, pos.Top)
}

func (b *coachBar) paint(info coachStepInfo, dpi int32, largeText bool, surface *layeredSurface) error {
	p := func(v int32) int32 { return (v*dpi + 48) / 96 }
	body := info
	body.TotalSteps = 0
	hint := coachHint(body)
	badge := T("app.name")
	if info.TotalSteps > 0 {
		badge = strings.TrimRight(T("coach.step", info.StepIndex, info.TotalSteps, ""), " :：")
	}
	titleInk, muted := uiPalette.ink, uiPalette.inkSecondary
	cardFill, cardBorder := uiPalette.surfaceBase, uiPalette.borderWarm
	blue, line, ink := uiPalette.surfaceSoft, uiPalette.surfaceHoverAccent, uiPalette.accentText
	badgeFill, badgeLine, badgeInk := blue, line, ink
	if info.Warning {
		cardBorder = uiPalette.borderInput
		badgeFill, badgeLine, badgeInk = uiPalette.surfaceTinted, cardBorder, uiPalette.warning
	}
	metrics := chatWindow{dpi: dpi, largeText: largeText}
	pt := metrics.fontTenthsPt()
	small10 := max(int32(85), pt-8)
	face := metrics.uiFontFace()
	if b.fontDPI != dpi || b.fontSize != pt || b.fontFace != face || b.fonts[0] == 0 {
		b.freeFonts()
		b.fontDPI, b.fontSize, b.fontFace = dpi, pt, face
		b.fonts = [3]uintptr{createFontTenths(dpi, pt, true, false, face), createFontTenths(dpi, small10, false, false, face), createFontTenths(dpi, small10, true, false, face)}
		for _, h := range b.fonts {
			if h == 0 {
				b.freeFonts()
				return errUIAUnavailable
			}
		}
	}
	defer func() {
		if b.hwnd == 0 {
			b.freeFonts()
		}
	}()
	fontTitle, fontSub, fontBtnBold := b.fonts[0], b.fonts[1], b.fonts[2]
	labels := []string{T("coach.done"), T("coach.different"), T("coach.open"), T("coach.stop")}
	if info.Confirming {
		labels[0], labels[1] = T("coach.yes"), T("coach.no")
	}
	dc, _, _ := procGetDC.Call(0)
	lineStep := max(fontLineHeight(dc, fontTitle), fontLineHeight(dc, fontBtnBold))
	headerH := max(p(22), fontLineHeight(dc, fontSub)+p(4))
	procReleaseDC.Call(0, dc)
	metrics.font, metrics.fontSmall, metrics.lineH = fontTitle, fontSub, lineStep
	padLeft, padRight := p(14), p(12)
	padTop, padBottom := p(9), p(10)
	btnGap, btnH := p(6), p(hChipBtn)

	var btnW [4]int32
	rowW := int32(0)
	for i, s := range labels {
		f := fontSub
		if i == 0 {
			f = fontBtnBold
		}
		btnW[i] = max(p(52), metrics.measureTextW(f, s)+p(22))
		rowW += btnW[i]
		if i > 0 {
			rowW += btnGap
		}
	}
	baseWidth := int32(364)
	if largeText {
		baseWidth = 394
	}
	w := max(p(baseWidth), padLeft+rowW+padRight)
	limit := info.MonitorRect.w() - p(12)
	grid := w > min(limit, p(580)) || (largeText && limit <= p(440))
	if grid {
		w = max(p(364), padLeft+padRight+btnGap+2*max(btnW[0], btnW[1], btnW[2], btnW[3]))
	}
	if info.Fix != "" {
		labels = append(labels, info.Fix)
		w = max(w, padLeft+padRight+metrics.measureTextW(fontSub, info.Fix)+p(14))
	}
	w = min(w, limit)
	if w <= padLeft+padRight {
		return errUIAUnavailable
	}
	cell := (w - padLeft - padRight - btnGap) / 2
	if grid {
		for i, label := range labels {
			font := fontSub
			if i == 0 {
				font = fontBtnBold
			}
			width := cell
			if i == 4 {
				width = w - padLeft - padRight
			}
			wrapped, _, _ := metrics.wrapWelcomeTextFont(font, label, 0, 0, max(1, width-p(8)))
			btnH = max(btnH, int32(len(wrapped))*lineStep+p(8))
		}
	}
	lines, _, _ := metrics.wrapWelcomeTextFont(fontTitle, hint, 0, 0, w-padLeft-padRight)
	if len(lines) == 0 {
		lines = []welcomeSpan{{text: hint}}
	}
	divider := padTop + headerH + p(6)
	hintY := divider + p(7)
	btnTop := hintY + int32(len(lines))*lineStep + p(9)
	h := btnTop + btnH + padBottom
	if grid {
		h += btnH + btnGap
	}
	if info.Fix != "" {
		h += btnH + btnGap
	}

	// Reserve the tail inside the client bounds, only along its own axis.
	tail := p(9)
	placement := placeCoachPairWithTail(info.TargetRect, info.MonitorRect, b.mascotSize, size2D{w, h}, tail)
	dx, dy := int32(0), int32(0)
	switch placement.TailSide {
	case tailLeft:
		dx = tail
	case tailTop:
		dy = tail
	}
	pos := placement.BarRect
	if pos.w() == 0 {
		return errUIAUnavailable
	}
	if b.hwnd == 0 {
		b.hovered = -1
		wc := wndClassExW{LpfnWndProc: coachProc, HInstance: hInstance(), HCursor: loadCursor(idcArrow), LpszClassName: u16ptr("KitChanCoach")}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		b.hwnd, _, _ = procCreateWindowExW.Call(wsExTopmost|wsExToolWindow|wsExLayered, uintptr(unsafe.Pointer(wc.LpszClassName)), 0, wsPopup, 0, 0, 1, 1, 0, 0, wc.HInstance, 0)
		if b.hwnd == 0 {
			return errUIAUnavailable
		}
		if !nativeOverlayHooks.SetDisplayAffinity(b.hwnd, 0x11) {
			procDestroyWindow.Call(b.hwnd)
			b.hwnd = 0
			return errOverlayAffinityFailed
		}
	}
	if b.info != info || b.placement != placement {
		b.hovered = -1
		b.pressed = coachDismiss
	}
	b.info, b.dpi, b.largeText, b.placement = info, dpi, largeText, placement
	if err := surface.ensure(pos.w(), pos.h()); err != nil {
		return err
	}

	scale := float64(max(dpi, 96)) / 96.0
	cv := aaCanvas{int(pos.w()), int(pos.h()), surface.bits}
	local := func(r rect) rect { return rect{r.Left + dx, r.Top + dy, r.Right + dx, r.Bottom + dy} }
	card := local(rect{0, 0, w, h})
	alpha := drawCoachCard(&cv, card, placement.TailSide, placement.TailOffset, tail, p(int32(uiMetrics.R10)), cardFill, cardBorder)
	pill := func(r rect, radius float64, fill, border uint32, hasBorder bool) {
		cv.fillRoundRect(float64(r.Left), float64(r.Top), float64(r.w()), float64(r.h()), radius, colorFromRef(fill), hasBorder, scale, colorFromRef(border))
	}
	right := w - padRight
	b.closeBtn = local(rect{right - headerH, padTop, right, padTop + headerH})
	badgeR := local(rect{padLeft, padTop, min(right-headerH-p(8), padLeft+metrics.measureTextW(fontBtnBold, badge)+p(16)), padTop + headerH})
	pill(badgeR, float64(uiMetrics.R6)*scale, badgeFill, badgeLine, true)
	btnRad := float64(uiMetrics.R10) * scale // 1:1 with bubble_windows.go dialog buttons
	if b.hovered == 5 {
		closeFill := uiPalette.surfaceTinted
		if b.pressed == coachStop {
			closeFill = uiPalette.surfaceHover
		}
		pill(b.closeBtn, btnRad, closeFill, closeFill, false)
	}
	rule := uiPalette.headDiv
	cv.fillRoundRect(float64(local(rect{padLeft, divider, right, divider + p(1)}).Left), float64(local(rect{padLeft, divider, right, divider + p(1)}).Top), float64(right-padLeft), float64(max(int32(1), p(1))), 0, colorFromRef(rule), false, 0, aaColor{})
	b.buttons = [5]rect{}
	x := padLeft
	for i := 0; i < 4; i++ {
		y := btnTop
		if grid {
			x = padLeft + int32(i%2)*(cell+btnGap)
			y += int32(i/2) * (btnH + btnGap)
			btnW[i] = cell
		}
		b.buttons[i] = local(rect{x, y, x + btnW[i], y + btnH})
		x += btnW[i] + btnGap
	}
	if info.Fix != "" {
		b.buttons[4] = local(rect{padLeft, h - padBottom - btnH, w - padRight, h - padBottom})
	}
	var inks [5]uint32
	for i, r := range b.buttons[:len(labels)] {
		hover := b.hovered == i
		pressed := b.pressed == coachAction(i+1) && hover
		fill, border, hasBorder := chipFill, chipBorder, true
		inks[i] = chipTextClr
		switch {
		case i == 0 && info.Warning:
			fill, border, inks[i] = badgeFill, badgeLine, badgeInk
			if pressed {
				fill = uiPalette.borderWarm
			} else if hover {
				fill = uiPalette.surfaceHover
			}
		case i == 0:
			fill, hasBorder, inks[i] = uiPalette.accentStrong, false, uiPalette.surfaceRaised
			if pressed {
				fill = uiPalette.accentText
			} else if hover {
				fill = uiPalette.accentText
			}
		case pressed:
			fill = uiPalette.surfaceHoverAccent
		case hover:
			fill = uiPalette.surfaceHoverAccent
		}
		pill(r, btnRad, fill, border, hasBorder)
		if b.keyboard && i == b.focus {
			ring := func(inset float64, color uint32) {
				cv.strokeRoundRect(float64(r.Left)+inset, float64(r.Top)+inset, float64(r.w())-2*inset, float64(r.h())-2*inset, btnRad-inset, 2*scale, colorFromRef(color))
			}
			if !hasBorder {
				ring(2*scale, uiPalette.surfaceRaised)
			}
			ring(0, compFocus)
		}
	}

	old, _, _ := procSelectObject.Call(surface.dc, fontTitle)
	defer procSelectObject.Call(surface.dc, old)
	bubbleSetBkMode.Call(surface.dc, transparentBk)
	draw := func(r rect, s string, ink uint32, flags uintptr) {
		bubbleSetTextColor.Call(surface.dc, uintptr(ink))
		procDrawTextW.Call(surface.dc, uintptr(unsafe.Pointer(u16ptr(s))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
	}
	const center = dtCenter | dtSingleLine | dtVCenter | dtNoPrefix | dtEndEllipsis
	closeInk := muted
	if b.hovered == 5 {
		closeInk = titleInk
	}
	draw(b.closeBtn, "×", closeInk, center)
	for i, line := range lines {
		y := hintY + int32(i)*lineStep
		draw(local(rect{padLeft, y, right, y + lineStep}), line.text, titleInk, dtLeft|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	}
	procSelectObject.Call(surface.dc, fontBtnBold)
	draw(badgeR, badge, badgeInk, center)
	procSelectObject.Call(surface.dc, fontSub)
	title := info.WindowTitle
	if title == "" {
		title = T("coach.keyboard")
	}
	titleR := rect{badgeR.Right + p(8), badgeR.Top, b.closeBtn.Left - p(8), badgeR.Bottom}
	if titleR.w() > 0 {
		draw(titleR, title, muted, dtLeft|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	}
	for i, s := range labels {
		ink := inks[i]
		f := fontSub
		if i == 0 {
			f = fontBtnBold
		}
		procSelectObject.Call(surface.dc, f)
		r := b.buttons[i]
		if grid {
			wrap, _, _ := metrics.wrapWelcomeTextFont(f, s, 0, 0, r.w()-p(8))
			y := r.Top + (r.h()-int32(len(wrap))*lineStep)/2
			for _, line := range wrap {
				draw(rect{r.Left, y, r.Right, y + lineStep}, line.text, ink, dtSingleLine|dtCenter|dtVCenter|dtNoPrefix)
				y += lineStep
			}
		} else {
			draw(r, s, ink, dtSingleLine|dtCenter|dtVCenter|dtNoPrefix)
		}
	}
	gdi32.NewProc("GdiFlush").Call()
	// DrawTextW writes RGB on opaque pixels but clears their alpha byte.
	for i, a := range alpha {
		cv.bits[i*4+3] = a
	}
	return nil
}

// Union the rounded card and a rotated rounded square before stroking.
// This leaves no interior border across the base of the tail.
func drawCoachCard(cv *aaCanvas, r rect, side coachTailSide, offset, tail, radius int32, fill, border uint32) []byte {
	alpha := make([]byte, cv.w*cv.h)
	cx, cy := float64(r.Left+r.Right)/2, float64(r.Top+r.Bottom)/2
	tx, ty := r.Left, r.Top
	along := func(n int32) int32 { margin := min(n/2, radius+tail); return max(margin, min(n-margin, offset)) }
	switch side {
	case tailLeft, tailRight:
		ty += along(r.h())
		if side == tailRight {
			tx = r.Right
		}
	case tailTop, tailBottom:
		tx += along(r.w())
		if side == tailBottom {
			ty = r.Bottom
		}
	}
	half := float64(tail) * math.Sqrt(.5)
	stroke := float64(radius) / 10
	for y := 0; y < cv.h; y++ {
		for x := 0; x < cv.w; x++ {
			fx, fy := float64(x)+.5, float64(y)+.5
			d := sdRoundBox(fx, fy, cx, cy, float64(r.w())/2, float64(r.h())/2, float64(radius))
			u, v := fx-float64(tx), fy-float64(ty)
			if side != tailNone && math.Abs(u) <= float64(tail) && math.Abs(v) <= float64(tail) {
				d = min(d, sdRoundBox((u+v)*math.Sqrt(.5), (u-v)*math.Sqrt(.5), 0, 0, half, half, stroke*1.5))
			}
			coverage := clamp01(.5 - d)
			alpha[y*cv.w+x] = byte(math.Round(255 * coverage))
			cv.blendPixel(x, y, colorFromRef(border), coverage)
			cv.blendPixel(x, y, colorFromRef(fill), clamp01(.5-d-stroke))
		}
	}
	return alpha
}

func (b *coachBar) hit(l uintptr) int {
	x, y := int32(int16(loword(l))), int32(int16(hiword(l)))
	r := b.closeBtn
	dx, dy := 2*x-r.Left-r.Right, 2*y-r.Top-r.Bottom
	if ptInRect(r, x, y) && dx*dx+dy*dy <= r.w()*r.w() {
		return 5
	}
	for i, r := range b.buttons {
		if ptInRect(r, x, y) {
			return i
		}
	}
	return -1
}

func (b *coachBar) click(m wmsg) coachAction {
	i := b.hit(m.LParam)
	action := coachAction(i + 1)
	if i == 5 {
		action = coachStop
	}
	if m.Message == wmLButtonDown {
		b.pressed = action
		procSetCapture.Call(b.hwnd)
	}
	if m.Message == wmLButtonUp {
		procReleaseCapture.Call()
		pressed := b.pressed
		b.pressed = 0
		if pressed == action {
			return action
		}
	}
	return coachDismiss
}

func (c *chatWindow) coachChanged(active bool, action coachAction) {
	if active {
		if isWindowVisible(c.hwnd) {
			c.coachHidden = true
			showWindow(c.hwnd, swHide)
		}
		return
	}
	if c.coachHidden || action != coachDismiss {
		showWindow(c.hwnd, 4)
	}
	c.coachHidden = false
	c.fitWindow()
	if action == coachOpen || action == coachDifferent {
		procSetForegroundWindow.Call(c.hwnd)
		c.focusActiveControl()
	}
	if action == coachDone || action == coachDifferent {
		key := "coach.done"
		if action == coachDifferent {
			key = "coach.different"
		}
		c.coachFeedback = T(key)
		// addEntry closes an active stream. Wait for the final reply first.
		if c.busy {
			c.pendingCoachNote = c.coachFeedback
		} else {
			c.appendMeta(c.coachFeedback)
			c.fitWindow()
		}
	}
}

// F6 brings the guide into keyboard focus without taking Tab or Enter away
// from Settings. Escape remains available even with another app in front.
func (c *chatWindow) coachKey(key uintptr) bool {
	b := &c.playBar
	if b.hwnd == 0 || c.coach == nil {
		return false
	}
	switch key {
	case vkEscape:
		postMsg(c.hwnd, wmPlay, b.hwnd, uintptr(coachStop))
	case vkTab:
		n := 4
		if b.buttons[4].w() > 0 {
			n++
		}
		delta := 1
		if getKeyState(vkShift) < 0 {
			delta = -1
		}
		b.keyboard = true
		b.focus = (b.focus + n + delta) % n
		c.renderCoach()
	case vkReturn, 0x20:
		postMsg(c.hwnd, wmPlay, b.hwnd, uintptr(b.focus+1))
	default:
		return false
	}
	return true
}

func coachRepeatedAction(key, l uintptr) bool {
	return l&(1<<30) != 0 && (key == vkReturn || key == vkEscape || key == 0x20)
}
