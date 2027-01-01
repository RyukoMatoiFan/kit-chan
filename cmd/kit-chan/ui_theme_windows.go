package main

import (
	"bytes"
	"image/png"
	"math"
	"unsafe"
)

var uiMetrics = struct{ R6, R8, R10 int }{6, 8, 10}

var uiPalette = struct {
	surfaceBase, surfaceRaised, surfaceTinted, surfaceSoft, surfaceHover, surfaceHoverAccent, borderWarm, headDiv, borderInput, borderFocus, ink, inkSecondary, accentText, accentStrong, blushFill, blushRing, blushInk, success, warning, danger uint32
}{
	surfaceBase:        rgb(255, 253, 249),
	surfaceRaised:      rgb(255, 255, 255),
	surfaceTinted:      rgb(245, 241, 234),
	surfaceSoft:        rgb(243, 248, 255),
	surfaceHover:       rgb(236, 229, 218),
	surfaceHoverAccent: rgb(223, 237, 255),
	borderWarm:         rgb(230, 223, 212),
	headDiv:            rgb(241, 236, 228),
	borderInput:        rgb(213, 203, 191),
	borderFocus:        rgb(40, 93, 168),
	ink:                rgb(35, 54, 82),
	inkSecondary:       rgb(83, 107, 137),
	accentText:         rgb(40, 93, 168),
	accentStrong:       rgb(48, 104, 189),
	blushFill:          rgb(253, 238, 232),
	blushRing:          rgb(242, 168, 147),
	blushInk:           rgb(138, 69, 50),
	success:            rgb(40, 117, 82),
	warning:            rgb(137, 83, 18),
	danger:             rgb(188, 44, 44),
}
var (
	bgClr       = uiPalette.surfaceBase
	borderClr   = uiPalette.borderWarm
	headDivClr  = uiPalette.headDiv
	inkClr      = uiPalette.ink
	mutedClr    = uiPalette.inkSecondary
	metaClr     = uiPalette.inkSecondary
	kitClr      = uiPalette.accentText
	errClr      = uiPalette.danger
	linkClr     = uiPalette.accentText
	compBorder  = uiPalette.borderInput
	compFocus   = uiPalette.borderFocus
	chipFill    = uiPalette.surfaceTinted
	chipBorder  = uiPalette.borderWarm
	chipTextClr = uiPalette.ink
	shotFill    = uiPalette.surfaceTinted
	shotBorder  = uiPalette.borderWarm
	txtClr      = uiPalette.ink
	phClr       = uiPalette.inkSecondary
)

func wcagContrast(fg, bg uint32) float64 {
	linear := func(n uint32) float64 {
		x := float64(n&255) / 255
		if x <= .04045 {
			return x / 12.92
		}
		return math.Pow((x+.055)/1.055, 2.4)
	}
	lum := func(c uint32) float64 { return .2126*linear(c) + .7152*linear(c>>8) + .0722*linear(c>>16) }
	a, b := lum(fg), lum(bg)
	return (max(a, b) + .05) / (min(a, b) + .05)
}

func fontLineHeight(dc, font uintptr) int32 {
	old, _, _ := procSelectObject.Call(dc, font)
	var tm textMetricW
	procGetTextMetricsW.Call(dc, uintptr(unsafe.Pointer(&tm)))
	procSelectObject.Call(dc, old)
	return tm.Height + tm.ExternalLeading
}

func (c *chatWindow) rebuildChrome() {
	if c.chromeDPI == c.dpi && c.compPen != 0 {
		return
	}
	c.chromeDPI = c.dpi
	for _, p := range []struct {
		dst   *uintptr
		color uint32
		width int
	}{
		{&c.headDivPen, headDivClr, 1}, {&c.compPen, compBorder, 1}, {&c.focusPen, compFocus, 2}, {&c.innerPen, uiPalette.surfaceRaised, 2},
	} {
		if *p.dst != 0 {
			procDeleteObject.Call(*p.dst)
		}
		*p.dst, _, _ = procCreatePen.Call(psSolid, uintptr(max(1, c.px(p.width))), uintptr(p.color))
	}
	c.avatar = makeAvatar(int(c.px(26)), float64(c.dpi)/96)
}

func (c *chatWindow) drawFocusRing(dc uintptr, r rect, radiusDIP float64, dpi int32, filled bool) {
	scale := float64(dpi) / 96
	width := max(1, int32(math.Round(2*scale)))
	hollow, _, _ := procGetStockObject.Call(5)
	oldB, _, _ := procSelectObject.Call(dc, hollow)
	defer procSelectObject.Call(dc, oldB)
	stroke := func(pen uintptr, inset int32) {
		d := max(1, int32(math.Round(2*radiusDIP*scale))-2*inset)
		old, _, _ := procSelectObject.Call(dc, pen)
		procRoundRect.Call(dc, uintptr(r.Left+inset), uintptr(r.Top+inset), uintptr(r.Right-inset), uintptr(r.Bottom-inset), uintptr(d), uintptr(d))
		procSelectObject.Call(dc, old)
	}
	if filled {
		stroke(c.innerPen, width+width/2)
	}
	stroke(c.focusPen, width/2)
}

// Average premultiplied samples across each pixel of the circular face crop.
func makeAvatar(n int, scale float64) *aaCanvas {
	img, err := png.Decode(bytes.NewReader(artworkPNG))
	if err != nil {
		return nil
	}
	cv := newAACanvas(n, n, colorFromRef(bgClr))
	mid := float64(n) / 2
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			var red, green, blue uint32
			const samples = 6
			for j := 0; j < samples; j++ {
				for i := 0; i < samples; i++ {
					u := (float64(x) + (float64(i)+.5)/samples) / float64(n)
					v := (float64(y) + (float64(j)+.5)/samples) / float64(n)
					r, g, b, a := img.At(60+int(126*u), 32+int(126*v)).RGBA()
					red += r + 65535 - a
					green += g + 65535 - a
					blue += b + 65535 - a
				}
			}
			const div = samples * samples * 257
			cv.blendPixel(x, y, aaColor{byte(red / div), byte(green / div), byte(blue / div)}, mid-math.Hypot(float64(x)+.5-mid, float64(y)+.5-mid))
		}
	}
	cv.strokeRoundRect(0, 0, 2*mid, 2*mid, mid, max(1, scale), colorFromRef(uiPalette.blushRing))
	return cv
}

func (c *chatWindow) paintHeader(dc uintptr) {
	if c.inPanel() {
		return
	}
	m, h := c.px(uiMargin), c.px(hHeadBar)
	if c.avatar != nil {
		c.avatar.blitTo(dc, m, (h-int32(c.avatar.h))/2)
	}
	status := "chat.online"
	if c.busy {
		status = "chat.thinking_short"
	} else if c.offline.Load() {
		status = "chat.offline"
	} else if c.topics.active && c.topics.updated {
		status = "topic.updated"
	}
	split := (h + c.lineH - c.smallH) / 2
	r := c.headerText
	r.Bottom = split
	if c.topics.active {
		arrow := r
		arrow.Left = min(r.Right-c.px(18), r.Left+c.measureTextW(c.fontBold, c.topics.label)+c.px(3))
		arrow.Right = arrow.Left + c.px(18)
		r.Right = arrow.Left
		drawPanelText(dc, c.fontBold, c.topics.label, r, uiPalette.blushInk, dtLeft)
		drawPanelText(dc, c.fontBold, "▾", arrow, uiPalette.blushInk, dtCenter)
		r.Right = c.headerText.Right
	} else {
		drawPanelText(dc, c.fontBold, T("app.name"), r, inkClr, dtLeft)
	}
	r.Top, r.Bottom = split, h
	drawPanelText(dc, c.fontSmall, T(status), r, mutedClr, dtLeft)
}
