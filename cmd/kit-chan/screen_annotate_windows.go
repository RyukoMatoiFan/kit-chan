//go:build windows

package main

import (
	"context"
	"errors"
	"image"
	"math"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	idcCross = 32515
	vkBack   = 0x08
)

type pointOverlayBtnID int

const pointBtnNone pointOverlayBtnID = -1

const (
	pointBtnClear pointOverlayBtnID = iota
	pointBtnFull
	pointBtnDone
	pointBtnCancel
)

type pointBarState struct {
	bounds              rect
	dpi                 int32
	hovered, pressed    pointOverlayBtnID
	hasMarks, largeText bool
}

type screenPointOverlay struct {
	barState   pointBarState
	barPixels  []byte
	hwnd       uintptr
	owner      uintptr
	mr         rect
	dpi        int32
	largeText  bool
	srcRGBA    *image.RGBA
	dimmedBGRA []byte // pre-dimmed 32bpp top-down BGRA of srcRGBA
	layerBGRA  []byte // dimmedBGRA + marks + floating top bar

	marks    []screenMark
	active   []image.Point
	dragging bool

	barRect rect
	btns    [4]rect
	btnLbls [4]string
	hovered pointOverlayBtnID
	pressed pointOverlayBtnID
	closed  bool

	fontTitle   uintptr
	fontBtn     uintptr
	fontBtnBold uintptr

	onDone func(rgba *image.RGBA, marks []screenMark, fullScreen bool, cancelled bool)
}

var (
	pointOverlayMu     sync.Mutex
	pointOverlays      = map[uintptr]*screenPointOverlay{}
	pointOverlayClass  sync.Once
	pointOverlayProcCB uintptr
)

// captureFrozenMonitorRGBA captures the target monitor into an RGBA image with
// all sensitive windows and password fields already redacted before display.
func captureFrozenMonitorRGBA(targetHWND, fallbackHWND uintptr) (*image.RGBA, rect, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restore, err := physicalPixels()
	if err != nil {
		return nil, rect{}, err
	}
	defer restore()

	mr := targetMonitorRect(targetHWND)
	if mr.w() <= 0 || mr.h() <= 0 {
		mr = targetMonitorRect(fallbackHWND)
	}
	if mr.w() <= 0 || mr.h() <= 0 {
		w := getSystemMetrics(0)
		h := getSystemMetrics(1)
		if w <= 0 || h <= 0 {
			return nil, rect{}, errNoTargetWindow
		}
		mr = rect{0, 0, w, h}
	}

	var snap *uiSnapshot
	if targetHWND != 0 && isWindow(targetHWND) {
		if s, sErr := screenWorkers.SnapshotForScreen(context.Background(), targetHWND); sErr == nil && s != nil {
			if gErr := guardSnapshot(s, mr); errors.Is(gErr, errPrivacyBlocked) {
				return nil, rect{}, gErr
			} else if gErr == nil {
				snap = s
			}
		} else if errors.Is(sErr, errPrivacyBlocked) {
			return nil, rect{}, sErr
		}
	}

	beforeMasks, err := collectSensitiveMonitorRects(mr)
	if err != nil {
		return nil, rect{}, err
	}
	rgba, err := readMonitorRGBA(mr)
	if err != nil {
		return nil, rect{}, err
	}
	if snap != nil {
		if err := guardSnapshot(snap, mr); err != nil {
			return nil, rect{}, err
		}
	}
	afterMasks, err := collectSensitiveMonitorRects(mr)
	if err != nil {
		return nil, rect{}, err
	}
	if allMasks := append(beforeMasks, afterMasks...); len(allMasks) > 0 {
		maskPasswordRectsRGBA(rgba, int(mr.Left), int(mr.Top), allMasks)
	}
	if snap != nil {
		maskPasswordRectsRGBA(rgba, int(mr.Left), int(mr.Top), snap.PasswordRects)
		for _, el := range snap.Elements {
			if el.IsPassword && el.Rect.w() > 0 && el.Rect.h() > 0 {
				maskPasswordRectsRGBA(rgba, int(mr.Left), int(mr.Top), []rect{el.Rect})
			}
		}
	}
	return rgba, mr, nil
}

func pointMonitorDPI(mr rect) int32 {
	monitor, _, _ := user32.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&mr)), monitorDefaultToNearest)
	getDPI := syscall.NewLazyDLL("shcore.dll").NewProc("GetDpiForMonitor")
	if monitor != 0 && getDPI.Find() == nil {
		var x, y uint32
		if hr, _, _ := getDPI.Call(monitor, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); hr == 0 && x >= 96 {
			return int32(x)
		}
	}
	return 96
}

func openScreenPointOverlay(owner uintptr, src *image.RGBA, mr rect, largeText bool, onDone func(rgba *image.RGBA, marks []screenMark, fullScreen bool, cancelled bool)) (*screenPointOverlay, error) {
	if src == nil || mr.w() <= 0 || mr.h() <= 0 {
		return nil, errUIAUnavailable
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dimmed := make([]byte, w*h*4)
	// Premultiply soft 14% slate dim (#0F172A) directly into top-down BGRA so
	// the user immediately feels the screen is frozen while keeping details crisp.
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			si := y*src.Stride + x*4
			di := (y*w + x) * 4
			r := int(src.Pix[si+0])
			g := int(src.Pix[si+1])
			b := int(src.Pix[si+2])
			dimmed[di+0] = uint8((b*86 + 42*14) / 100)
			dimmed[di+1] = uint8((g*86 + 23*14) / 100)
			dimmed[di+2] = uint8((r*86 + 15*14) / 100)
			dimmed[di+3] = 255
		}
	}

	dpi := pointMonitorDPI(mr)
	o := &screenPointOverlay{
		owner:      owner,
		mr:         mr,
		dpi:        dpi,
		largeText:  largeText,
		srcRGBA:    src,
		dimmedBGRA: dimmed,
		layerBGRA:  make([]byte, len(dimmed)),
		hovered:    pointBtnNone,
		pressed:    pointBtnNone,
		onDone:     onDone,
	}
	o.initFonts()
	o.layoutBar()
	o.rebuildSurface()

	pointOverlayClass.Do(func() {
		pointOverlayProcCB = syscall.NewCallback(screenPointOverlayProc)
		wc := wndClassExW{
			LpfnWndProc:   pointOverlayProcCB,
			HInstance:     hInstance(),
			HCursor:       loadCursor(idcCross),
			LpszClassName: u16ptr("KitChanPointOverlay"),
		}
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})

	hwnd, _, _ := procCreateWindowExW.Call(
		uintptr(wsExTopmost|wsExToolWindow),
		uintptr(unsafe.Pointer(u16ptr("KitChanPointOverlay"))),
		0,
		uintptr(wsPopup|wsVisible),
		uintptr(mr.Left), uintptr(mr.Top), uintptr(mr.w()), uintptr(mr.h()),
		0, 0, hInstance(), 0,
	)
	if hwnd == 0 {
		o.freeFonts()
		return nil, errUIAUnavailable
	}
	o.hwnd = hwnd
	pointOverlayMu.Lock()
	pointOverlays[hwnd] = o
	pointOverlayMu.Unlock()

	procSetForegroundWindow.Call(hwnd)
	setFocus(hwnd)
	invalidate(hwnd)
	return o, nil
}

func (o *screenPointOverlay) px(dip int32) int32 {
	return dip * o.dpi / 96
}

func (o *screenPointOverlay) initFonts() {
	pt := int32(95)
	if o.largeText {
		pt = 112
	}
	o.fontTitle = createFontTenths(o.dpi, pt, true, false, "Segoe UI")
	o.fontBtn = createFontTenths(o.dpi, max(85, pt-8), false, false, "Segoe UI")
	o.fontBtnBold = createFontTenths(o.dpi, max(85, pt-8), true, false, "Segoe UI")
}

func (o *screenPointOverlay) freeFonts() {
	for _, f := range []*uintptr{&o.fontTitle, &o.fontBtn, &o.fontBtnBold} {
		if *f != 0 {
			procDeleteObject.Call(*f)
			*f = 0
		}
	}
}

func (o *screenPointOverlay) measureText(font uintptr, s string) int32 {
	if s == "" || font == 0 {
		return 0
	}
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		return int32(len([]rune(s))) * o.px(7)
	}
	defer procReleaseDC.Call(0, dc)
	old, _, _ := procSelectObject.Call(dc, font)
	var r rect
	procDrawTextW.Call(dc, uintptr(unsafe.Pointer(u16ptr(s))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), dtCalcRect|dtSingleLine|dtNoPrefix)
	procSelectObject.Call(dc, old)
	return r.w()
}

func (o *screenPointOverlay) layoutBar() {
	o.btnLbls = [4]string{
		T("point.clear"),
		T("point.full_screen"),
		T("point.done"),
		"×",
	}
	hintW := o.measureText(o.fontTitle, T("point.hint"))
	padX := o.px(14)
	padY := o.px(9)
	gap := o.px(6)
	btnH := o.px(hChipBtn)

	var btnW [4]int32
	for i := 0; i < 3; i++ {
		f := o.fontBtn
		if pointOverlayBtnID(i) == pointBtnDone {
			f = o.fontBtnBold
		}
		btnW[i] = max(o.px(56), o.measureText(f, o.btnLbls[i])+o.px(22))
	}
	btnW[3] = btnH

	totalBtnsW := btnW[0] + btnW[1] + btnW[2] + btnW[3] + gap*3
	totalW := padX + hintW + o.px(12) + totalBtnsW + padX
	maxW := o.mr.w() - o.px(24)
	twoRow := totalW > maxW
	barW := min(totalW, maxW)
	barH := padY*2 + btnH
	if twoRow {
		barW = min(maxW, max(hintW+padX*2, totalBtnsW+padX*2))
		barH = padY*2 + o.px(22) + gap + btnH
	}
	left := (o.mr.w() - barW) / 2
	top := o.px(14)
	o.barRect = rect{left, top, left + barW, top + barH}

	btnY := top + padY
	x := left + barW - padX - totalBtnsW
	if twoRow {
		btnY = top + padY + o.px(22) + gap
		x = left + (barW-totalBtnsW)/2
	}
	for i := 0; i < 4; i++ {
		o.btns[i] = rect{x, btnY, x + btnW[i], btnY + btnH}
		x += btnW[i] + gap
	}
}

func blendBGRAPixel(buf []byte, strideW, strideH, x, y int, r, g, b uint8, alpha float64) {
	if alpha <= 0 || x < 0 || y < 0 || x >= strideW || y >= strideH {
		return
	}
	if alpha > 1 {
		alpha = 1
	}
	i := (y*strideW + x) * 4
	inv := 1.0 - alpha
	buf[i+0] = uint8(math.Round(float64(buf[i+0])*inv + float64(b)*alpha))
	buf[i+1] = uint8(math.Round(float64(buf[i+1])*inv + float64(g)*alpha))
	buf[i+2] = uint8(math.Round(float64(buf[i+2])*inv + float64(r)*alpha))
	buf[i+3] = 255
}

func (o *screenPointOverlay) drawSegmentBGRA(ax, ay, bx, by, width float64, r, g, b uint8, opacity float64) image.Rectangle {
	w, h := o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy()
	half := width * 0.5
	pad := int(math.Ceil(half + 2))
	minX := max(0, int(math.Floor(min(ax, bx)))-pad)
	maxX := min(w-1, int(math.Ceil(max(ax, bx)))+pad)
	minY := max(0, int(math.Floor(min(ay, by)))-pad)
	maxY := min(h-1, int(math.Ceil(max(ay, by)))+pad)
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d := segDistRGBA(fx, fy, ax, ay, bx, by) - half
			cov := 0.5 - d
			if cov > 0 {
				if cov > 1 {
					cov = 1
				}
				blendBGRAPixel(o.layerBGRA, w, h, px, py, r, g, b, cov*opacity)
			}
		}
	}
	return image.Rect(minX, minY, maxX+1, maxY+1)
}

func (o *screenPointOverlay) drawMarkBGRA(m screenMark) {
	w, h := o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy()
	scale := markerScale(o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy())
	if m.IsDot || len(m.Points) == 1 {
		p := m.Points[0]
		cx, cy := float64(p.X), float64(p.Y)
		rad := markerRadius * scale
		pad := int(math.Ceil(rad + 6*scale))
		minX, maxX := max(0, p.X-pad), min(w-1, p.X+pad)
		minY, maxY := max(0, p.Y-pad), min(h-1, p.Y+pad)
		for py := minY; py <= maxY; py++ {
			fy := float64(py) + 0.5
			for px := minX; px <= maxX; px++ {
				fx := float64(px) + 0.5
				dist := math.Hypot(fx-cx, fy-cy)
				if cov := clamp01(0.5 - (dist - rad)); cov > 0 {
					blendBGRAPixel(o.layerBGRA, w, h, px, py, 229, 57, 53, cov*0.16)
				}
				if cov := clamp01(0.5 - (math.Abs(dist-rad) - markerRingOuter*scale/2)); cov > 0 {
					blendBGRAPixel(o.layerBGRA, w, h, px, py, 255, 255, 255, cov*0.92)
				}
				if cov := clamp01(0.5 - (math.Abs(dist-rad) - markerRingInner*scale/2)); cov > 0 {
					blendBGRAPixel(o.layerBGRA, w, h, px, py, 229, 57, 53, cov)
				}
				if cov := clamp01(0.5 - (dist - 4.2*scale)); cov > 0 {
					blendBGRAPixel(o.layerBGRA, w, h, px, py, 255, 255, 255, cov*0.95)
				}
				if cov := clamp01(0.5 - (dist - 2.8*scale)); cov > 0 {
					blendBGRAPixel(o.layerBGRA, w, h, px, py, 229, 57, 53, cov)
				}
			}
		}
		return
	}
	for i := 1; i < len(m.Points); i++ {
		a, b := m.Points[i-1], m.Points[i]
		o.drawSegmentBGRA(float64(a.X), float64(a.Y), float64(b.X), float64(b.Y), markerOuter*scale, 255, 255, 255, 0.90)
	}
	for i := 1; i < len(m.Points); i++ {
		a, b := m.Points[i-1], m.Points[i]
		o.drawSegmentBGRA(float64(a.X), float64(a.Y), float64(b.X), float64(b.Y), markerInner*scale, 229, 57, 53, 1.0)
	}
}

func (o *screenPointOverlay) rebuildSurface() {
	copy(o.layerBGRA, o.dimmedBGRA)
	for _, m := range o.marks {
		o.drawMarkBGRA(m)
	}
	if len(o.active) > 1 {
		o.drawMarkBGRA(screenMark{IsDot: false, Points: o.active})
	}
	o.paintBarIntoLayer()
}

func (o *screenPointOverlay) paintBarIntoLayer() {
	bw, bh := int(o.barRect.w()), int(o.barRect.h())
	if bw <= 0 || bh <= 0 {
		return
	}
	state := pointBarState{o.barRect, o.dpi, o.hovered, o.pressed, len(o.marks) > 0, o.largeText}
	if o.barPixels == nil || state != o.barState {
		o.barPixels = o.renderBar(bw, bh)
		o.barState = state
	}
	sw, sh := o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy()
	left, right := max(0, int(o.barRect.Left)), min(sw, int(o.barRect.Right))
	if right <= left {
		return
	}
	for y := max(0, int(o.barRect.Top)); y < min(sh, int(o.barRect.Bottom)); y++ {
		src := ((y-int(o.barRect.Top))*bw + left - int(o.barRect.Left)) * 4
		copy(o.layerBGRA[(y*sw+left)*4:(y*sw+right)*4], o.barPixels[src:src+(right-left)*4])
	}
}

func (o *screenPointOverlay) renderBar(bw, bh int) []byte {
	scale := float64(o.dpi) / 96.0
	cv := newAACanvas(bw, bh, colorFromRef(rgb(15, 23, 42)))
	// Copy frozen background pixels into bar canvas so rounded corners blend cleanly.
	sw, sh := o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy()
	for y := 0; y < bh; y++ {
		sy := int(o.barRect.Top) + y
		if sy < 0 || sy >= sh {
			continue
		}
		for x := 0; x < bw; x++ {
			sx := int(o.barRect.Left) + x
			if sx < 0 || sx >= sw {
				continue
			}
			si := (sy*sw + sx) * 4
			di := (y*bw + x) * 4
			copy(cv.bits[di:di+4], o.dimmedBGRA[si:si+4])
		}
	}

	// Warm Speech Card panel matching Kit-chan chat & CoachBar (#FFFDF9 / #D5E3F5).
	cv.fillRoundRect(0, 0, float64(bw), float64(bh), 12*scale, colorFromRef(rgb(255, 253, 249)), true, 1.0, colorFromRef(rgb(213, 227, 245)))

	hasMarks := len(o.marks) > 0
	for i := 0; i < 4; i++ {
		id := pointOverlayBtnID(i)
		br := o.btns[i]
		bx := float64(br.Left - o.barRect.Left)
		by := float64(br.Top - o.barRect.Top)
		w := float64(br.w())
		h := float64(br.h())
		rad := 10.0 * scale
		hover := o.hovered == id
		pressed := o.pressed == id
		switch id {
		case pointBtnDone:
			fill := kitClr
			if pressed {
				fill = rgb(36, 83, 158)
			} else if hover {
				fill = rgb(46, 101, 188)
			}
			cv.fillRoundRect(bx, by, w, h, rad, colorFromRef(fill), false, 0, aaColor{})
		case pointBtnCancel:
			if hover || pressed {
				fill := rgb(241, 245, 249)
				if pressed {
					fill = rgb(226, 232, 240)
				}
				cv.fillRoundRect(bx, by, w, h, rad, colorFromRef(fill), false, 0, aaColor{})
			}
		default: // Clear / Full Screen (btnChip 1:1 with bubble_windows.go)
			disabled := id == pointBtnClear && !hasMarks
			fill := chipFill
			bClr := chipBorder
			switch {
			case disabled:
				fill = rgb(242, 244, 248)
				bClr = rgb(214, 220, 228)
			case pressed:
				fill = rgb(206, 226, 252)
			case hover:
				fill = rgb(220, 235, 255)
			}
			cv.fillRoundRect(bx, by, w, h, rad, colorFromRef(fill), true, 1.0, colorFromRef(bClr))
		}
	}

	// Render text onto bar DIB via temporary memory DC.
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC != 0 {
		defer procReleaseDC.Call(0, screenDC)
		memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
		if memDC != 0 {
			defer procDeleteDC.Call(memDC)
			var bi bitmapInfo
			bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
			bi.Header.BiWidth = int32(bw)
			bi.Header.BiHeight = -int32(bh)
			bi.Header.BiPlanes = 1
			bi.Header.BiBitCount = 32
			bi.Header.BiCompression = biRGB
			var ptr unsafe.Pointer
			hbmp, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bi)), dibRGBColors, uintptr(unsafe.Pointer(&ptr)), 0, 0)
			if hbmp != 0 && ptr != nil {
				defer procDeleteObject.Call(hbmp)
				oldBmp, _, _ := procSelectObject.Call(memDC, hbmp)
				buf := unsafe.Slice((*byte)(ptr), bw*bh*4)
				copy(buf, cv.bits)
				bubbleSetBkMode.Call(memDC, 1)

				// Hint text
				oldFont, _, _ := procSelectObject.Call(memDC, o.fontTitle)
				bubbleSetTextColor.Call(memDC, uintptr(inkClr))
				hintR := rect{o.px(14), o.px(9), o.btns[0].Left - o.barRect.Left - o.px(8), int32(bh) - o.px(9)}
				if o.btns[0].Top > o.barRect.Top+o.px(20) {
					hintR = rect{o.px(14), o.px(9), int32(bw) - o.px(14), o.px(31)}
				}
				procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(u16ptr(T("point.hint")))), ^uintptr(0), uintptr(unsafe.Pointer(&hintR)), dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis|dtNoPrefix)

				// Button labels
				for i := 0; i < 4; i++ {
					id := pointOverlayBtnID(i)
					f := o.fontBtn
					clr := chipTextClr
					switch id {
					case pointBtnDone:
						f = o.fontBtnBold
						clr = rgb(255, 255, 255)
					case pointBtnCancel:
						clr = inkClr
					case pointBtnClear:
						if !hasMarks {
							clr = rgb(150, 160, 174)
						}
					}
					procSelectObject.Call(memDC, f)
					bubbleSetTextColor.Call(memDC, uintptr(clr))
					br := o.btns[i]
					tr := rect{br.Left - o.barRect.Left, br.Top - o.barRect.Top, br.Right - o.barRect.Left, br.Bottom - o.barRect.Top}
					procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(u16ptr(o.btnLbls[i]))), ^uintptr(0), uintptr(unsafe.Pointer(&tr)), dtCenter|dtVCenter|dtSingleLine|dtNoPrefix)
				}
				procSelectObject.Call(memDC, oldFont)
				procSelectObject.Call(memDC, oldBmp)
				copy(cv.bits, buf)
			}
		}
	}

	return cv.bits
}

func (o *screenPointOverlay) hitButton(x, y int32) pointOverlayBtnID {
	for i := 0; i < 4; i++ {
		r := o.btns[i]
		if x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom {
			return pointOverlayBtnID(i)
		}
	}
	return pointBtnNone
}

func (o *screenPointOverlay) inBar(x, y int32) bool {
	r := o.barRect
	return x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

func (o *screenPointOverlay) invalidateRect(r rect) {
	if o.hwnd != 0 {
		procInvalidateRect.Call(o.hwnd, uintptr(unsafe.Pointer(&r)), 0)
	}
}

func (o *screenPointOverlay) finish(fullScreen, cancelled bool) {
	if o.closed {
		return
	}
	o.closed = true
	if o.dragging {
		o.dragging = false
		procReleaseCapture.Call()
	}
	h := o.hwnd
	o.hwnd = 0
	if h != 0 {
		pointOverlayMu.Lock()
		delete(pointOverlays, h)
		pointOverlayMu.Unlock()
		procDestroyWindow.Call(h)
	}
	o.freeFonts()
	if o.onDone != nil {
		var marks []screenMark
		if !fullScreen && !cancelled && len(o.marks) > 0 {
			marks = append([]screenMark(nil), o.marks...)
		}
		o.onDone(o.srcRGBA, marks, fullScreen, cancelled)
	}
}

func (o *screenPointOverlay) undoMark() {
	if len(o.marks) == 0 {
		return
	}
	o.marks = o.marks[:len(o.marks)-1]
	o.rebuildSurface()
	if o.hwnd != 0 {
		invalidate(o.hwnd)
	}
}

func (o *screenPointOverlay) handleButton(id pointOverlayBtnID) {
	switch id {
	case pointBtnClear:
		if len(o.marks) > 0 {
			o.marks = nil
			o.rebuildSurface()
			if o.hwnd != 0 {
				invalidate(o.hwnd)
			}
		}
	case pointBtnFull:
		o.finish(true, false)
	case pointBtnDone:
		o.finish(len(o.marks) == 0, false)
	case pointBtnCancel:
		o.finish(false, true)
	}
}

func (o *screenPointOverlay) onPaint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	w, h := o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy()
	var bi bitmapInfo
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.BiWidth = int32(w)
	bi.Header.BiHeight = -int32(h)
	bi.Header.BiPlanes = 1
	bi.Header.BiBitCount = 32
	bi.Header.BiCompression = biRGB
	procStretchDIBits.Call(
		hdc,
		0, 0, uintptr(w), uintptr(h),
		0, 0, uintptr(w), uintptr(h),
		uintptr(unsafe.Pointer(&o.layerBGRA[0])),
		uintptr(unsafe.Pointer(&bi)),
		uintptr(dibRGBColors),
		uintptr(srcCopy),
	)
}

func lparamXY(lp uintptr) (int32, int32) {
	x := int32(int16(uint16(lp & 0xFFFF)))
	y := int32(int16(uint16((lp >> 16) & 0xFFFF)))
	return x, y
}

func screenPointOverlayProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	pointOverlayMu.Lock()
	o := pointOverlays[hwnd]
	pointOverlayMu.Unlock()
	if o == nil {
		v, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wp, lp)
		return v
	}
	switch msg {
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		o.onPaint(hwnd)
		return 0
	case wmSetCursor:
		if o.hovered != pointBtnNone {
			procSetCursor.Call(loadCursor(idcHand))
			return 1
		}
		procSetCursor.Call(loadCursor(idcCross))
		return 1
	case wmKeyDown:
		switch wp {
		case vkEscape:
			o.finish(false, true)
			return 0
		case vkReturn:
			o.finish(len(o.marks) == 0, false)
			return 0
		case vkBack:
			o.undoMark()
			return 0
		case 'Z':
			if getKeyState(0x11) < 0 {
				o.undoMark()
			}
			return 0
		}
	case wmRButtonUp:
		o.undoMark()
		return 0
	case wmLButtonDown:
		x, y := lparamXY(lp)
		if id := o.hitButton(x, y); id != pointBtnNone {
			if id == pointBtnClear && len(o.marks) == 0 {
				return 0
			}
			o.pressed = id
			o.paintBarIntoLayer()
			o.invalidateRect(o.barRect)
			procSetCapture.Call(hwnd)
			return 0
		}
		if o.inBar(x, y) {
			return 0
		}
		o.dragging = true
		o.active = []image.Point{{X: int(x), Y: int(y)}}
		procSetCapture.Call(hwnd)
		return 0
	case wmMouseMove:
		x, y := lparamXY(lp)
		if o.dragging {
			p := image.Point{X: int(x), Y: int(y)}
			last := o.active[len(o.active)-1]
			dx, dy := p.X-last.X, p.Y-last.Y
			if dx*dx+dy*dy >= 9 {
				o.active = append(o.active, p)
				scale := markerScale(o.srcRGBA.Rect.Dx(), o.srcRGBA.Rect.Dy())
				r1 := o.drawSegmentBGRA(float64(last.X), float64(last.Y), float64(p.X), float64(p.Y), markerOuter*scale, 255, 255, 255, 0.90)
				r2 := o.drawSegmentBGRA(float64(last.X), float64(last.Y), float64(p.X), float64(p.Y), markerInner*scale, 229, 57, 53, 1.0)
				u := r1.Union(r2)
				b := o.barRect
				if u.Overlaps(image.Rect(int(b.Left), int(b.Top), int(b.Right), int(b.Bottom))) {
					o.paintBarIntoLayer()
				}
				o.invalidateRect(rect{int32(u.Min.X), int32(u.Min.Y), int32(u.Max.X), int32(u.Max.Y)})
			}
			return 0
		}
		hov := o.hitButton(x, y)
		if hov != o.hovered {
			o.hovered = hov
			o.paintBarIntoLayer()
			o.invalidateRect(o.barRect)
		}
		return 0
	case wmLButtonUp:
		x, y := lparamXY(lp)
		if o.pressed != pointBtnNone {
			id := o.pressed
			o.pressed = pointBtnNone
			procReleaseCapture.Call()
			if o.hitButton(x, y) == id {
				o.handleButton(id)
				return 0
			}
			o.paintBarIntoLayer()
			o.invalidateRect(o.barRect)
			return 0
		}
		if o.dragging {
			pts := o.active // ReleaseCapture can synchronously send WM_CAPTURECHANGED.
			o.dragging = false
			procReleaseCapture.Call()
			o.active = nil
			if len(pts) > 0 {
				p0, p1 := pts[0], pts[len(pts)-1]
				maxDist := math.Hypot(float64(p1.X-p0.X), float64(p1.Y-p0.Y))
				for _, pt := range pts {
					if d := math.Hypot(float64(pt.X-p0.X), float64(pt.Y-p0.Y)); d > maxDist {
						maxDist = d
					}
				}
				clickThresh := 10.0 * math.Max(1.0, float64(o.dpi)/96.0)
				if maxDist < clickThresh {
					o.marks = append(o.marks, screenMark{IsDot: true, Points: []image.Point{p0}})
				} else {
					o.marks = append(o.marks, screenMark{IsDot: false, Points: pts})
				}
				o.rebuildSurface()
				invalidate(hwnd)
			}
			return 0
		}
		return 0
	case wmCaptureChanged:
		o.dragging = false
		o.active = nil
		o.pressed = pointBtnNone
		return 0
	case wmDestroy:
		if !o.closed {
			o.finish(false, true)
		}
		return 0
	}
	v, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wp, lp)
	return v
}
