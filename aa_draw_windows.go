//go:build windows

package main

import (
	"math"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// Pure-Go analytical SDF anti-aliased surface renderer, DWM Windows 11 rounded
// card styling, and native Win32 tooltips. Uses only integer/pointer Win32 ABI
// calls (zero float-register ABI risk on amd64, zero GDI handle leaks).

var (
	dwmapiDLL              = syscall.NewLazyDLL("dwmapi.dll")
	procDwmSetWindowAttr   = dwmapiDLL.NewProc("DwmSetWindowAttribute")
	comctl32DLL            = syscall.NewLazyDLL("comctl32.dll")
	procInitCommonControls = comctl32DLL.NewProc("InitCommonControlsEx")
	initCommonControlsOnce sync.Once
)

const (
	csDropShadow          = 0x00020000
	dwmwaWindowCornerPref = 33
	dwmwaBorderColor      = 34
	dwmwcpRound           = 2

	iccWin95Classes = 0x000000FF
	ttsAlwaysTip    = 0x01
	ttsNoPrefix     = 0x02
	ttfIDIsHWND     = 0x0001
	ttfSubclass     = 0x0010
	ttmSetDelayTime = 0x0403
	ttmAddToolW     = 0x0432
	ttmUpdateTipW   = 0x0439
	ttdtInitial     = 3
)

type initCommonControlsExStruct struct {
	DwSize uint32
	DwICC  uint32
}

type toolInfoW struct {
	CbSize   uint32
	UFlags   uint32
	Hwnd     uintptr
	UID      uintptr
	Rect     rect
	HInst    uintptr
	LpszText *uint16
	LParam   uintptr
	LpRes    uintptr
}

// applyDWMCardStyle requests Windows 11 native anti-aliased rounded corners and
// soft border color. Returns true when DWM rounded corners were accepted.
func applyDWMCardStyle(hwnd uintptr, borderColorRef uint32) bool {
	if hwnd == 0 || procDwmSetWindowAttr.Find() != nil {
		return false
	}
	pref := uint32(dwmwcpRound)
	hr, _, _ := procDwmSetWindowAttr.Call(
		hwnd,
		uintptr(dwmwaWindowCornerPref),
		uintptr(unsafe.Pointer(&pref)),
		4,
	)
	clr := borderColorRef
	_, _, _ = procDwmSetWindowAttr.Call(
		hwnd,
		uintptr(dwmwaBorderColor),
		uintptr(unsafe.Pointer(&clr)),
		4,
	)
	return int32(hr) == 0
}

// tooltipCtrl wraps a single native Win32 tooltips_class32 window for a dialog.
type tooltipCtrl struct {
	hwnd  uintptr
	owner uintptr
	texts map[uintptr][]uint16 // keep UTF-16 buffers alive if referenced
}

func newTooltipCtrl(owner uintptr) *tooltipCtrl {
	initCommonControlsOnce.Do(func() {
		if procInitCommonControls.Find() != nil {
			return
		}
		icc := initCommonControlsExStruct{
			DwSize: uint32(unsafe.Sizeof(initCommonControlsExStruct{})),
			DwICC:  iccWin95Classes,
		}
		procInitCommonControls.Call(uintptr(unsafe.Pointer(&icc)))
	})
	hwnd, _, _ := procCreateWindowExW.Call(
		uintptr(wsExTopmost),
		uintptr(unsafe.Pointer(u16ptr("tooltips_class32"))),
		0,
		uintptr(wsPopup|ttsAlwaysTip|ttsNoPrefix),
		0, 0, 0, 0,
		owner, 0, hInstance(), 0,
	)
	if hwnd == 0 {
		return nil
	}
	sendMsg(hwnd, ttmSetDelayTime, ttdtInitial, 400)
	return &tooltipCtrl{
		hwnd:  hwnd,
		owner: owner,
		texts: map[uintptr][]uint16{},
	}
}

func (t *tooltipCtrl) set(ctl uintptr, text string) {
	if t == nil || t.hwnd == 0 || ctl == 0 {
		return
	}
	buf := u16buf(text)
	_, exists := t.texts[ctl]
	t.texts[ctl] = buf
	ti := toolInfoW{
		CbSize:   uint32(unsafe.Sizeof(toolInfoW{})),
		UFlags:   ttfIDIsHWND | ttfSubclass,
		Hwnd:     t.owner,
		UID:      ctl,
		LpszText: &buf[0],
	}
	msg := uint32(ttmAddToolW)
	if exists {
		msg = ttmUpdateTipW
	}
	// Keep the pointer conversion at the syscall boundary so a stack move
	// cannot invalidate the address before SendMessageW reads the structure.
	procSendMessageW.Call(t.hwnd, uintptr(msg), 0, uintptr(unsafe.Pointer(&ti)))
}

func (t *tooltipCtrl) destroy() {
	if t != nil && t.hwnd != 0 {
		procDestroyWindow.Call(t.hwnd)
		t.hwnd = 0
		t.texts = nil
	}
}

// ---------------------------------------------------------------------------
// Analytical SDF Anti-Aliased Canvas (32bpp top-down BGRA, zero GDI handles)
// ---------------------------------------------------------------------------

type aaColor struct {
	r, g, b uint8
}

func colorFromRef(c uint32) aaColor {
	return aaColor{
		r: uint8(c & 0xFF),
		g: uint8((c >> 8) & 0xFF),
		b: uint8((c >> 16) & 0xFF),
	}
}

type aaCanvas struct {
	w, h int
	bits []byte // top-down 32bpp BGRA
}

func newAACanvas(w, h int, bg aaColor) *aaCanvas {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	bits := make([]byte, w*h*4)
	for i := 0; i < len(bits); i += 4 {
		bits[i+0] = bg.b
		bits[i+1] = bg.g
		bits[i+2] = bg.r
		bits[i+3] = 255
	}
	return &aaCanvas{w: w, h: h, bits: bits}
}

func (c *aaCanvas) blendPixel(x, y int, col aaColor, cov float64) {
	if x < 0 || y < 0 || x >= c.w || y >= c.h || cov <= 0 {
		return
	}
	if cov > 1 {
		cov = 1
	}
	i := (y*c.w + x) * 4
	inv := 1.0 - cov
	c.bits[i+0] = uint8(math.Round(float64(c.bits[i+0])*inv + float64(col.b)*cov))
	c.bits[i+1] = uint8(math.Round(float64(c.bits[i+1])*inv + float64(col.g)*cov))
	c.bits[i+2] = uint8(math.Round(float64(c.bits[i+2])*inv + float64(col.r)*cov))
}

func (c *aaCanvas) blitTo(hdc uintptr, dstX, dstY int32) {
	var bi bitmapInfo
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.BiWidth = int32(c.w)
	bi.Header.BiHeight = -int32(c.h) // top-down
	bi.Header.BiPlanes = 1
	bi.Header.BiBitCount = 32
	bi.Header.BiCompression = biRGB
	procStretchDIBits.Call(
		hdc,
		uintptr(dstX), uintptr(dstY), uintptr(c.w), uintptr(c.h),
		0, 0, uintptr(c.w), uintptr(c.h),
		uintptr(unsafe.Pointer(&c.bits[0])),
		uintptr(unsafe.Pointer(&bi)),
		uintptr(dibRGBColors),
		uintptr(srcCopy),
	)
}

func sdRoundBox(px, py, cx, cy, halfW, halfH, rad float64) float64 {
	if rad > halfW {
		rad = halfW
	}
	if rad > halfH {
		rad = halfH
	}
	qx := math.Abs(px-cx) - (halfW - rad)
	qy := math.Abs(py-cy) - (halfH - rad)
	mx := math.Max(qx, 0)
	my := math.Max(qy, 0)
	return math.Hypot(mx, my) + math.Min(math.Max(qx, qy), 0) - rad
}

func sdSegment(px, py, ax, ay, bx, by float64) float64 {
	pax, pay := px-ax, py-ay
	bax, bay := bx-ax, by-ay
	den := bax*bax + bay*bay
	h := 0.0
	if den > 1e-9 {
		h = (pax*bax + pay*bay) / den
		if h < 0 {
			h = 0
		} else if h > 1 {
			h = 1
		}
	}
	return math.Hypot(pax-bax*h, pay-bay*h)
}

func (c *aaCanvas) fillRoundRect(x, y, w, h, r float64, fill aaColor, hasBorder bool, borderW float64, border aaColor) {
	c.fillRoundRectCorners(x, y, w, h, r, r, r, r, fill, hasBorder, borderW, border)
}

func (c *aaCanvas) fillRoundRectCorners(x, y, w, h, rTL, rTR, rBR, rBL float64, fill aaColor, hasBorder bool, borderW float64, border aaColor) {
	cx := x + w*0.5
	cy := y + h*0.5
	hw := w * 0.5
	hh := h * 0.5
	minX := maxInt(0, int(math.Floor(x-2)))
	maxX := minInt(c.w-1, int(math.Ceil(x+w+2)))
	minY := maxInt(0, int(math.Floor(y-2)))
	maxY := minInt(c.h-1, int(math.Ceil(y+h+2)))
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			r := rTL
			if fy >= cy {
				r = rBL
				if fx >= cx {
					r = rBR
				}
			} else if fx >= cx {
				r = rTR
			}
			d := sdRoundBox(fx, fy, cx, cy, hw, hh, min(hw, hh, r))
			outerCov := clamp01(0.5 - d)
			if outerCov <= 0 {
				continue
			}
			if !hasBorder || borderW <= 0 {
				c.blendPixel(px, py, fill, outerCov)
				continue
			}
			innerCov := clamp01(0.5 - (d + borderW))
			if innerCov >= 1.0 {
				c.blendPixel(px, py, fill, 1.0)
			} else {
				// Exact disjoint coverage: (1-outerCov)*bg + innerCov*fill + (outerCov-innerCov)*border.
				ringCov := outerCov - innerCov
				i := (py*c.w + px) * 4
				inv := 1.0 - outerCov
				c.bits[i+0] = uint8(math.Round(float64(c.bits[i+0])*inv + float64(fill.b)*innerCov + float64(border.b)*ringCov))
				c.bits[i+1] = uint8(math.Round(float64(c.bits[i+1])*inv + float64(fill.g)*innerCov + float64(border.g)*ringCov))
				c.bits[i+2] = uint8(math.Round(float64(c.bits[i+2])*inv + float64(fill.r)*innerCov + float64(border.r)*ringCov))
			}
		}
	}
}

func (c *aaCanvas) fillCircle(cx, cy, rad float64, col aaColor) {
	minX := maxInt(0, int(math.Floor(cx-rad-2)))
	maxX := minInt(c.w-1, int(math.Ceil(cx+rad+2)))
	minY := maxInt(0, int(math.Floor(cy-rad-2)))
	maxY := minInt(c.h-1, int(math.Ceil(cy+rad+2)))
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d := math.Hypot(fx-cx, fy-cy) - rad
			cov := clamp01(0.5 - d)
			if cov > 0 {
				c.blendPixel(px, py, col, cov)
			}
		}
	}
}

func (c *aaCanvas) strokeRoundRect(x, y, w, h, r, strokeW float64, col aaColor) {
	cx := x + w*0.5
	cy := y + h*0.5
	hw := w * 0.5
	hh := h * 0.5
	halfS := strokeW * 0.5
	minX := maxInt(0, int(math.Floor(x-strokeW-2)))
	maxX := minInt(c.w-1, int(math.Ceil(x+w+strokeW+2)))
	minY := maxInt(0, int(math.Floor(y-strokeW-2)))
	maxY := minInt(c.h-1, int(math.Ceil(y+h+strokeW+2)))
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d := math.Abs(sdRoundBox(fx, fy, cx, cy, hw, hh, r)) - halfS
			cov := clamp01(0.5 - d)
			if cov > 0 {
				c.blendPixel(px, py, col, cov)
			}
		}
	}
}

type aaSeg struct {
	x1, y1, x2, y2 float64
}

// strokeSegments renders a unified anti-aliased multi-segment vector icon
// (taking the minimum SDF across all segments so joins never double-darken!).
func (c *aaCanvas) strokeSegments(segs []aaSeg, strokeW float64, col aaColor) {
	if len(segs) == 0 {
		return
	}
	halfS := strokeW * 0.5
	minX, minY := c.w, c.h
	maxX, maxY := 0, 0
	pad := int(math.Ceil(halfS + 2))
	for _, s := range segs {
		x0 := int(math.Floor(math.Min(s.x1, s.x2))) - pad
		x1 := int(math.Ceil(math.Max(s.x1, s.x2))) + pad
		y0 := int(math.Floor(math.Min(s.y1, s.y2))) - pad
		y1 := int(math.Ceil(math.Max(s.y1, s.y2))) + pad
		if x0 < minX {
			minX = x0
		}
		if y0 < minY {
			minY = y0
		}
		if x1 > maxX {
			maxX = x1
		}
		if y1 > maxY {
			maxY = y1
		}
	}
	minX = maxInt(0, minX)
	minY = maxInt(0, minY)
	maxX = minInt(c.w-1, maxX)
	maxY = minInt(c.h-1, maxY)
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			minD := 1e9
			for _, s := range segs {
				d := sdSegment(fx, fy, s.x1, s.y1, s.x2, s.y2)
				if d < minD {
					minD = d
				}
			}
			cov := clamp01(0.5 - (minD - halfS))
			if cov > 0 {
				c.blendPixel(px, py, col, cov)
			}
		}
	}
}

func appendArcSegs(segs []aaSeg, cx, cy, rad, a0Deg, a1Deg float64, steps int) []aaSeg {
	if steps < 4 {
		steps = 4
	}
	a0 := a0Deg * math.Pi / 180.0
	a1 := a1Deg * math.Pi / 180.0
	px := cx + rad*math.Cos(a0)
	py := cy + rad*math.Sin(a0)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		a := a0 + (a1-a0)*t
		nx := cx + rad*math.Cos(a)
		ny := cy + rad*math.Sin(a)
		segs = append(segs, aaSeg{px, py, nx, ny})
		px, py = nx, ny
	}
	return segs
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// Crisp 24x24 Vector Icon Library (clean round-cap strokes, zero emoji)
// ---------------------------------------------------------------------------

type vectorIcon int

const (
	icoNone vectorIcon = iota
	icoClose
	icoAttach
	icoScreen
	icoSend
	icoStop
	icoCopy
	icoSliders
	icoShield
	icoChevronDown
	icoChevronUp
	icoChevronRight
	icoCheck
	icoKey
	icoMenu
	icoActionArrow
)

// drawVectorIcon paints a crisp anti-aliased icon centered at (cx, cy) with
// nominal size sz (in pixels).
func (c *aaCanvas) drawVectorIcon(kind vectorIcon, cx, cy, sz float64, col aaColor) {
	s := sz / 24.0
	ox := cx - sz*0.5
	oy := cy - sz*0.5
	pt := func(x, y float64) (float64, float64) { return ox + x*s, oy + y*s }
	seg := func(x1, y1, x2, y2 float64) aaSeg {
		ax, ay := pt(x1, y1)
		bx, by := pt(x2, y2)
		return aaSeg{ax, ay, bx, by}
	}

	switch kind {
	case icoClose:
		c.strokeSegments([]aaSeg{
			seg(6.2, 6.2, 17.8, 17.8),
			seg(17.8, 6.2, 6.2, 17.8),
		}, math.Max(1.6, 2.15*s), col)

	case icoMenu:
		c.strokeSegments([]aaSeg{
			seg(4.8, 7.0, 19.2, 7.0),
			seg(4.8, 12.0, 19.2, 12.0),
			seg(4.8, 17.0, 19.2, 17.0),
		}, math.Max(1.6, 2.05*s), col)

	case icoActionArrow:
		// Crisp diagonal action arrow (↗) for safe PC action chips
		c.strokeSegments([]aaSeg{
			seg(6.8, 17.2, 17.2, 6.8),
			seg(9.8, 6.8, 17.2, 6.8),
			seg(17.2, 6.8, 17.2, 14.2),
		}, math.Max(1.45, 2.2*s), col)

	case icoAttach:
		// Classic minimalist 45-degree tilted paperclip
		var segs []aaSeg
		segs = append(segs,
			seg(18.6, 10.6, 11.4, 17.8),
			seg(6.6, 13.0, 14.4, 5.2),
			seg(18.0, 8.8, 11.2, 15.6),
			seg(9.4, 13.8, 15.2, 8.0),
		)
		// Bottom-left outer arc (center 9.0, 15.4, radius 3.4)
		segs = appendArcSegs(segs, ox+9.0*s, oy+15.4*s, 3.4*s, 45, 225, 10)
		// Top-right outer arc (center 16.2, 7.0, radius 2.55)
		segs = appendArcSegs(segs, ox+16.2*s, oy+7.0*s, 2.55*s, -135, 45, 10)
		// Inner small bottom-left turn (center 10.3, 14.7, radius 1.28)
		segs = appendArcSegs(segs, ox+10.3*s, oy+14.7*s, 1.28*s, 45, 225, 8)
		c.strokeSegments(segs, math.Max(1.5, 1.85*s), col)

	case icoScreen:
		// Rounded monitor frame + clean stand
		c.strokeRoundRect(ox+3.0*s, oy+4.0*s, 18.0*s, 12.5*s, 2.4*s, math.Max(1.5, 1.85*s), col)
		c.strokeSegments([]aaSeg{
			seg(12.0, 16.5, 12.0, 20.0),
			seg(8.2, 20.0, 15.8, 20.0),
		}, math.Max(1.5, 1.85*s), col)

	case icoSend:
		// Crisp upward arrow (ChatGPT / Apple Messages style)
		c.strokeSegments([]aaSeg{
			seg(12.0, 17.6, 12.0, 6.4),
			seg(7.2, 11.2, 12.0, 6.4),
			seg(16.8, 11.2, 12.0, 6.4),
		}, math.Max(1.8, 2.35*s), col)

	case icoStop:
		// Clean rounded square stop icon
		c.fillRoundRect(ox+7.2*s, oy+7.2*s, 9.6*s, 9.6*s, 2.2*s, col, false, 0, col)

	case icoCopy:
		// Two overlapping rounded sheets
		c.strokeRoundRect(ox+9.0*s, oy+8.5*s, 10.5*s, 11.5*s, 2.0*s, math.Max(1.4, 1.8*s), col)
		var segs []aaSeg
		segs = append(segs,
			seg(6.8, 15.2, 6.0, 15.2),
			seg(4.5, 13.7, 4.5, 6.0),
			seg(6.0, 4.5, 13.5, 4.5),
			seg(15.0, 6.0, 15.0, 6.6),
		)
		segs = appendArcSegs(segs, ox+6.0*s, oy+6.0*s, 1.5*s, 180, 270, 5)
		segs = appendArcSegs(segs, ox+6.0*s, oy+13.7*s, 1.5*s, 90, 180, 5)
		segs = appendArcSegs(segs, ox+13.5*s, oy+6.0*s, 1.5*s, 270, 360, 5)
		c.strokeSegments(segs, math.Max(1.4, 1.8*s), col)

	case icoSliders:
		// Minimalist PC-help sliders icon (friendly & ultra-clean at 16px)
		sw := math.Max(1.4, 1.8*s)
		c.strokeSegments([]aaSeg{
			seg(4.2, 7.0, 7.8, 7.0), seg(12.2, 7.0, 19.8, 7.0),
			seg(4.2, 12.0, 12.2, 12.0), seg(16.6, 12.0, 19.8, 12.0),
			seg(4.2, 17.0, 8.8, 17.0), seg(13.2, 17.0, 19.8, 17.0),
		}, sw, col)
		c.fillCircle(ox+10.0*s, oy+7.0*s, 2.1*s, col)
		c.fillCircle(ox+14.4*s, oy+12.0*s, 2.1*s, col)
		c.fillCircle(ox+11.0*s, oy+17.0*s, 2.1*s, col)

	case icoShield:
		// Crisp shield with small checkmark inside
		c.strokeSegments([]aaSeg{
			seg(12.0, 3.4, 18.8, 6.0),
			seg(18.8, 6.0, 18.8, 12.0),
			seg(18.8, 12.0, 16.5, 16.8),
			seg(16.5, 16.8, 12.0, 20.4),
			seg(12.0, 20.4, 7.5, 16.8),
			seg(7.5, 16.8, 5.2, 12.0),
			seg(5.2, 12.0, 5.2, 6.0),
			seg(5.2, 6.0, 12.0, 3.4),
			// Inner check
			seg(9.0, 11.8, 11.1, 13.9),
			seg(11.1, 13.9, 15.2, 9.6),
		}, math.Max(1.4, 1.75*s), col)

	case icoChevronDown:
		c.strokeSegments([]aaSeg{
			seg(6.8, 9.6, 12.0, 14.8),
			seg(12.0, 14.8, 17.2, 9.6),
		}, math.Max(1.3, 1.75*s), col)

	case icoChevronUp:
		c.strokeSegments([]aaSeg{
			seg(6.8, 14.6, 12.0, 9.4),
			seg(12.0, 9.4, 17.2, 14.6),
		}, math.Max(1.3, 1.75*s), col)

	case icoChevronRight:
		c.strokeSegments([]aaSeg{
			seg(9.4, 6.8, 14.6, 12.0),
			seg(14.6, 12.0, 9.4, 17.2),
		}, math.Max(1.3, 1.75*s), col)

	case icoCheck:
		c.strokeSegments([]aaSeg{
			seg(5.6, 12.4, 10.0, 16.8),
			seg(10.0, 16.8, 18.6, 7.6),
		}, math.Max(1.8, 2.3*s), col)

	case icoKey:
		// Minimalist crisp key icon: ring on left, shaft + two teeth on right.
		sw := math.Max(1.35, 1.85*s)
		ring := appendArcSegs(nil, ox+7.8*s, oy+12.0*s, 3.8*s, 0, 360, 14)
		ring = append(ring,
			seg(11.6, 12.0, 20.4, 12.0),
			seg(17.0, 12.0, 17.0, 15.2),
			seg(19.8, 12.0, 19.8, 14.4),
		)
		c.strokeSegments(ring, sw, col)
	}
}

// stripLeadingEmoji trims leading decorative emoji symbols (e.g. "📷 ", "🛠️ ",
// "🛡️ ") from localized starter labels because icons are now vector-drawn.
func stripLeadingEmoji(s string) string {
	s = strings.TrimSpace(s)
	for _, pref := range []string{"📷", "🛠️", "🛠", "🛡️", "🛡", "🖨️", "🖨", "📶", "🔊", "🌐", "📂"} {
		if strings.HasPrefix(s, pref) {
			return strings.TrimSpace(strings.TrimPrefix(s, pref))
		}
	}
	return s
}

// Only the lower edge is visible beneath the opaque card.
func (c *aaCanvas) bottomShadow(x, y, w, h, left, right, offset float64) {
	bottom := y + h + offset
	for py := max(0, int(bottom-max(left, right)-2)); py < min(c.h, int(bottom+3)); py++ {
		for px := max(0, int(x)-2); px < min(c.w, int(x+w)+2); px++ {
			r := left
			if float64(px)+.5 > x+w/2 {
				r = right
			}
			d := sdRoundBox(float64(px)+.5, float64(py)+.5, x+w/2, bottom-h/2, w/2, h/2, r)
			c.blendPixel(px, py, aaColor{15, 23, 42}, clamp01(.5-d/3)*11/255)
		}
	}
}

func (c *aaCanvas) drawSpeakerIcon(cx, cy, size float64, col aaColor) {
	u := size / 24
	var path []aaSeg
	points := [][2]float64{{-10, -3.5}, {-6, -3.5}, {-1, -8}, {-1, 8}, {-6, 3.5}, {-10, 3.5}, {-10, -3.5}}
	for i, b := range points[1:] {
		a := points[i]
		path = append(path, aaSeg{cx + a[0]*u, cy + a[1]*u, cx + b[0]*u, cy + b[1]*u})
	}
	for _, r := range []float64{6, 11} {
		path = appendArcSegs(path, cx-u, cy, r*u, -42, 42, 12)
	}
	c.strokeSegments(path, 2*u, col)
}
func (c *aaCanvas) drawStopIcon(cx, cy, size float64, col aaColor) {
	d := size * .64
	c.fillRoundRect(cx-d/2, cy-d/2, d, d, d*.18, col, false, 0, aaColor{})
}

func (c *aaCanvas) drawReturnIcon(cx, cy, size float64, col aaColor) {
	u := size / 24
	var path []aaSeg
	// Left-pointing curved return arrow matching drawSpeakerIcon stroke weight.
	path = append(path,
		aaSeg{cx - 3.5*u, cy - 7.5*u, cx - 8.2*u, cy - 2.8*u},
		aaSeg{cx - 8.2*u, cy - 2.8*u, cx - 3.5*u, cy + 1.9*u},
		aaSeg{cx - 7.8*u, cy - 2.8*u, cx + 2.8*u, cy - 2.8*u},
	)
	path = appendArcSegs(path, cx+2.8*u, cy+2.2*u, 5*u, -90, 90, 12)
	path = append(path, aaSeg{cx + 2.8*u, cy + 7.2*u, cx - 3.2*u, cy + 7.2*u})
	c.strokeSegments(path, 2*u, col)
}

// drawThumbRounded blits a BGRA *dib into a rounded rectangle with smooth
// bilinear downsampling, anti-aliased corners, and a crisp 1px border.
func (c *aaCanvas) drawThumbRounded(dstX, dstY, dstW, dstH int, rad float64, src *dib, border aaColor) {
	if src == nil || src.W <= 0 || src.H <= 0 || len(src.bits) < int(src.W*src.H*4) || dstW <= 0 || dstH <= 0 {
		return
	}
	cx := float64(dstX) + float64(dstW)*0.5
	cy := float64(dstY) + float64(dstH)*0.5
	hw := float64(dstW) * 0.5
	hh := float64(dstH) * 0.5
	r := min(hw, hh, rad)
	minX := maxInt(0, dstX)
	maxX := minInt(c.w-1, dstX+dstW-1)
	minY := maxInt(0, dstY)
	maxY := minInt(c.h-1, dstY+dstH-1)
	sw, sh := int(src.W), int(src.H)
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		syF := (float64(py-dstY)+0.5)*float64(sh)/float64(dstH) - 0.5
		y0 := maxInt(0, minInt(sh-1, int(math.Floor(syF))))
		y1 := minInt(sh-1, y0+1)
		wy := clamp01(syF - float64(y0))
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d := sdRoundBox(fx, fy, cx, cy, hw, hh, r)
			outerCov := clamp01(0.5 - d)
			if outerCov <= 0 {
				continue
			}
			sxF := (float64(px-dstX)+0.5)*float64(sw)/float64(dstW) - 0.5
			x0 := maxInt(0, minInt(sw-1, int(math.Floor(sxF))))
			x1 := minInt(sw-1, x0+1)
			wx := clamp01(sxF - float64(x0))

			i00 := (y0*sw + x0) * 4
			i10 := (y0*sw + x1) * 4
			i01 := (y1*sw + x0) * 4
			i11 := (y1*sw + x1) * 4
			w00 := (1 - wx) * (1 - wy)
			w10 := wx * (1 - wy)
			w01 := (1 - wx) * wy
			w11 := wx * wy
			sb := float64(src.bits[i00+0])*w00 + float64(src.bits[i10+0])*w10 + float64(src.bits[i01+0])*w01 + float64(src.bits[i11+0])*w11
			sg := float64(src.bits[i00+1])*w00 + float64(src.bits[i10+1])*w10 + float64(src.bits[i01+1])*w01 + float64(src.bits[i11+1])*w11
			sr := float64(src.bits[i00+2])*w00 + float64(src.bits[i10+2])*w10 + float64(src.bits[i01+2])*w01 + float64(src.bits[i11+2])*w11

			innerCov := clamp01(0.5 - (d + 1.0))
			ringCov := outerCov - innerCov
			di := (py*c.w + px) * 4
			inv := 1.0 - outerCov
			c.bits[di+0] = uint8(math.Round(float64(c.bits[di+0])*inv + sb*innerCov + float64(border.b)*ringCov))
			c.bits[di+1] = uint8(math.Round(float64(c.bits[di+1])*inv + sg*innerCov + float64(border.g)*ringCov))
			c.bits[di+2] = uint8(math.Round(float64(c.bits[di+2])*inv + sr*innerCov + float64(border.r)*ringCov))
		}
	}
}
