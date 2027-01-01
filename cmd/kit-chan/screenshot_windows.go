//go:build windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"
)

const (
	screenshotMaxDimension = 2048
	screenshotMaxPixels    = 64 * 1024 * 1024
	screenshotMaxJPEGBytes = 4 * 1024 * 1024

	screenshotSRCCOPY    = 0x00CC0020
	screenshotCAPTUREBLT = 0x40000000

	eventSystemForeground = 0x0003
	winEventOutOfContext  = 0x0000
	winEventSkipOwnProc   = 0x0002
)

var (
	screenshotSetThreadDPIAwarenessContext = user32.NewProc("SetThreadDpiAwarenessContext")
	fgGetAncestor                          = user32.NewProc("GetAncestor")
	fgIsIconic                             = user32.NewProc("IsIconic")
	fgGetClassNameW                        = user32.NewProc("GetClassNameW")
	fgEnumWindows                          = user32.NewProc("EnumWindows")

	lastExternalHwnd atomic.Uintptr
	fgHookCallback   uintptr
)

const (
	gaRoot       = 2
	fgGwlExStyle = -20
)

func isIgnoredShellClass(cls string) bool {
	switch cls {
	case "", "Shell_TrayWnd", "Shell_SecondaryTrayWnd", "NotifyIconOverflowWindow",
		"TopLevelWindowForOverflowXamlIsland", "Progman", "WorkerW",
		"TaskListThumbnailWnd", "MultitaskingViewFrame", "Windows.UI.Core.CoreWindow",
		"Xaml_WindowedPopupClass", "ForegroundStaging", "ApplicationManager_DesktopShellWindow",
		"IME", "MSCTFIME UI", "tooltips_class32", "SysShadow", "Ghost":
		return true
	}
	return false
}

func isIgnoredOverlayProcess(procBase string) bool {
	switch strings.ToLower(procBase) {
	case "textinputhost.exe", "searchhost.exe", "startmenuexperiencehost.exe",
		"shellexperiencehost.exe", "lockapp.exe", "powertoys.quickaccess.exe",
		"microsoft.cmdpal.ui.exe":
		return true
	}
	return false
}

func rootWindow(hwnd uintptr) uintptr {
	if hwnd == 0 || fgGetAncestor.Find() != nil {
		return hwnd
	}
	if root, _, _ := fgGetAncestor.Call(hwnd, gaRoot); root != 0 {
		return root
	}
	return hwnd
}

func windowClassName(hwnd uintptr) string {
	if hwnd == 0 || fgGetClassNameW.Find() != nil {
		return ""
	}
	var buf [128]uint16
	n, _, _ := fgGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func isTrackableExternalWindow(hwnd uintptr) bool {
	hwnd = rootWindow(hwnd)
	if hwnd == 0 || !isWindow(hwnd) || !isWindowVisible(hwnd) || isWindowCloaked(hwnd) {
		return false
	}
	if fgIsIconic.Find() == nil {
		if iconic, _, _ := fgIsIconic.Call(hwnd); iconic != 0 {
			return false
		}
	}
	var pid uint32
	procGetWindowThreadProcId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 || int(pid) == os.Getpid() {
		return false
	}
	r := getWindowRect(hwnd)
	if r.w() < 120 || r.h() < 80 {
		return false
	}
	if isIgnoredShellClass(windowClassName(hwnd)) {
		return false
	}
	exStyle := getWindowLongPtr(hwnd, fgGwlExStyle)
	if exStyle&wsExToolWindow != 0 {
		return false
	}
	info := inspectWindow(hwnd, "Default")
	if info.Process != "" && isIgnoredOverlayProcess(filepath.Base(info.Process)) {
		return false
	}
	return true
}

func topExternalWindow() uintptr {
	if fgEnumWindows.Find() != nil {
		return 0
	}
	var found uintptr
	cb := syscall.NewCallback(func(h, _ uintptr) uintptr {
		if isTrackableExternalWindow(h) {
			found = rootWindow(h)
			return 0
		}
		return 1
	})
	fgEnumWindows.Call(cb, 0)
	return found
}

func fgWinEventProc(hHook uintptr, event uint32, hwnd uintptr, idObject, idChild int32, idThread, timeMs uint32) uintptr {
	if hwnd == 0 || idObject != 0 {
		return 0
	}
	root := rootWindow(hwnd)
	if isTrackableExternalWindow(root) {
		lastExternalHwnd.Store(root)
	}
	return 0
}

// startForegroundTracker installs a lightweight WinEventHook on the UI thread
// to remember the last active non-Kit-chan window so screenshots and Visual Coach
// always target the exact app window the user was working in.
func startForegroundTracker() func() {
	if procSetWinEventHook.Find() != nil {
		return func() {}
	}
	if fgHookCallback == 0 {
		fgHookCallback = syscall.NewCallback(fgWinEventProc)
	}
	// Only actual focus belongs in the last-focus cache.
	if fg, _, _ := procGetForegroundWindow.Call(); isTrackableExternalWindow(fg) {
		lastExternalHwnd.Store(rootWindow(fg))
	}
	hook, _, _ := procSetWinEventHook.Call(
		uintptr(eventSystemForeground),
		uintptr(eventSystemForeground),
		0,
		fgHookCallback,
		0, 0,
		uintptr(winEventOutOfContext|winEventSkipOwnProc),
	)
	if hook == 0 {
		return func() {}
	}
	return func() {
		procUnhookWinEvent.Call(hook)
	}
}

func lastExternalForegroundWindow() (uintptr, bool) {
	h := lastExternalHwnd.Load()
	if isTrackableExternalWindow(h) {
		return rootWindow(h), false
	}
	top := topExternalWindow()
	return top, top != 0
}

// screenshotBitmap owns a memory DC and its selected compatible bitmap.
type screenshotBitmap struct {
	dc       uintptr
	bitmap   uintptr
	previous uintptr
	selected bool
}

func screenshotNewBitmap(screenDC uintptr, width, height int) (*screenshotBitmap, error) {
	dc, _, _ := procCreateCompatibleDC.Call(screenDC)
	if dc == 0 {
		return nil, fmt.Errorf("create screenshot DC failed")
	}
	bmp, _, _ := procCreateCompatibleBmp.Call(screenDC, uintptr(width), uintptr(height))
	if bmp == 0 {
		procDeleteDC.Call(dc)
		return nil, fmt.Errorf("create screenshot bitmap failed")
	}
	previous, _, _ := procSelectObject.Call(dc, bmp)
	if previous == 0 || previous == ^uintptr(0) {
		procDeleteObject.Call(bmp)
		procDeleteDC.Call(dc)
		return nil, fmt.Errorf("select screenshot bitmap failed")
	}
	return &screenshotBitmap{dc: dc, bitmap: bmp, previous: previous, selected: true}, nil
}

func (b *screenshotBitmap) deselect() error {
	if !b.selected {
		return nil
	}
	previous, _, _ := procSelectObject.Call(b.dc, b.previous)
	if previous == 0 || previous == ^uintptr(0) {
		return fmt.Errorf("deselect screenshot bitmap failed")
	}
	b.selected = false
	return nil
}

func (b *screenshotBitmap) close() {
	if b.selected {
		_ = b.deselect()
	}
	if b.selected {
		procDeleteDC.Call(b.dc)
		procDeleteObject.Call(b.bitmap)
		return
	}
	procDeleteObject.Call(b.bitmap)
	procDeleteDC.Call(b.dc)
}

func targetMonitorRect(targetHwnd uintptr) rect {
	if targetHwnd != 0 && procMonitorFromWindow.Find() == nil && procGetMonitorInfoW.Find() == nil {
		hm, _, _ := procMonitorFromWindow.Call(targetHwnd, uintptr(monitorDefaultToNearest))
		if hm != 0 {
			var mi monitorInfo
			mi.CbSize = uint32(unsafe.Sizeof(mi))
			if ok, _, _ := procGetMonitorInfoW.Call(hm, uintptr(unsafe.Pointer(&mi))); ok != 0 {
				if mi.RcMonitor.w() > 0 && mi.RcMonitor.h() > 0 {
					return mi.RcMonitor
				}
			}
		}
	}
	return rect{}
}

var screenWorkers uiaWorkerPool

func capturePrimaryScreen() ([]byte, error) {
	return captureMonitorOfWindow(coachTargetHWND())
}

func captureMonitorOfWindow(h uintptr) (data []byte, err error) {
	if h == 0 || !isWindow(h) {
		return nil, errNoTargetWindow
	}
	defer func() {
		if err != nil && !isWindow(h) {
			err = errWindowGone
		}
	}()
	snap, err := screenWorkers.SnapshotForScreen(context.Background(), h)
	if err != nil {
		return nil, err
	}
	return captureSafeWindowScreen(h, snap, false)
}

// UIA reports physical pixels. All geometry and capture operations must
// run on a pinned thread in the same DPI context.
func physicalPixels() (func(), error) {
	if screenshotSetThreadDPIAwarenessContext.Find() == nil {
		for _, mode := range []uintptr{^uintptr(3), ^uintptr(2)} {
			prev, _, _ := screenshotSetThreadDPIAwarenessContext.Call(mode)
			if prev != 0 {
				return func() { screenshotSetThreadDPIAwarenessContext.Call(prev) }, nil
			}
		}
	}
	return nil, errUIAUnavailable
}

func captureSafeWindowScreen(targetHWND uintptr, snap *uiSnapshot, drawSoM bool) ([]byte, error) {
	if snap == nil || targetHWND == 0 || targetHWND != snap.TargetHWND {
		return nil, errUIAUnavailable
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restore, err := physicalPixels()
	if err != nil {
		return nil, err
	}
	defer restore()
	mr := targetMonitorRect(targetHWND)
	if err := guardSnapshot(snap, mr); err != nil {
		return nil, err
	}
	return captureWindowFrame(snap, mr, drawSoM, readMonitorRGBA, collectSensitiveMonitorRects, guardSnapshot)
}
func captureWindowFrame(snap *uiSnapshot, mr rect, drawSoM bool, read func(rect) (*image.RGBA, error), masks func(rect) ([]rect, error), guard func(*uiSnapshot, rect) error) ([]byte, error) {
	frame := intersectRect(snap.WindowRect, mr)
	if frame == (rect{}) {
		return nil, errUIAUnavailable
	}
	beforeMasks, err := masks(frame)
	if err != nil {
		return nil, err
	}
	rgba, err := read(frame)
	if err != nil {
		return nil, err
	}
	if err := guard(snap, mr); err != nil {
		return nil, err
	}
	afterMasks, err := masks(frame)
	if err != nil {
		return nil, err
	}
	if allMasks := append(beforeMasks, afterMasks...); len(allMasks) > 0 {
		maskPasswordRectsRGBA(rgba, int(frame.Left), int(frame.Top), allMasks)
	}
	return encodeSafeFrame(rgba, frame, snap, drawSoM)
}

func readMonitorRGBA(mr rect) (*image.RGBA, error) {
	width, height := int(mr.w()), int(mr.h())
	if width <= 0 || height <= 0 || uint64(width)*uint64(height) > screenshotMaxPixels {
		return nil, fmt.Errorf("unsupported display dimensions: %d x %d", width, height)
	}

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, fmt.Errorf("get display DC failed")
	}
	defer procReleaseDC.Call(0, screenDC)

	full, err := screenshotNewBitmap(screenDC, width, height)
	if err != nil {
		return nil, err
	}
	defer full.close()
	if ok, _, _ := procBitBlt.Call(full.dc, 0, 0, uintptr(width), uintptr(height),
		screenDC, uintptr(mr.Left), uintptr(mr.Top), screenshotSRCCOPY|screenshotCAPTUREBLT); ok == 0 {
		return nil, fmt.Errorf("capture display failed")
	}

	if err := full.deselect(); err != nil {
		return nil, err
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	info := bitmapInfo{Header: bitmapInfoHeader{
		BiSize:     uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		BiWidth:    int32(width),
		BiHeight:   -int32(height), // top-down
		BiPlanes:   1,
		BiBitCount: 32,
	}}
	rows, _, _ := procGetDIBits.Call(full.dc, full.bitmap, 0, uintptr(height),
		uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&info)), 0)
	runtime.KeepAlive(img)
	runtime.KeepAlive(&info)
	if int(rows) != height {
		return nil, fmt.Errorf("read screenshot pixels failed")
	}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2] = img.Pix[i+2], img.Pix[i]
		img.Pix[i+3] = 255
	}
	return img, nil
}

func encodeSafeFrame(rgba *image.RGBA, mr rect, snap *uiSnapshot, drawSoM bool) ([]byte, error) {
	if snap == nil || rgba == nil || rgba.Bounds() != image.Rect(0, 0, int(mr.w()), int(mr.h())) || mr.w() <= 0 || mr.h() <= 0 {
		return nil, errUIAUnavailable
	}
	for _, r := range snap.PasswordRects {
		if r.w() <= 0 || r.h() <= 0 {
			return nil, errUIAUnavailable
		}
	}
	for _, el := range snap.Elements {
		if el.IsPassword {
			if el.Rect.w() <= 0 || el.Rect.h() <= 0 {
				return nil, errUIAUnavailable
			}
			maskPasswordRectsRGBA(rgba, int(mr.Left), int(mr.Top), []rect{el.Rect})
		}
	}
	maskPasswordRectsRGBA(rgba, int(mr.Left), int(mr.Top), snap.PasswordRects)
	if drawSoM {
		drawSetOfMarks(rgba, mr, snap.Elements)
	}
	return screenshotEncodeJPEG(shrinkFrame(rgba))
}

// Average source pixels only after redaction, including at mask boundaries.
func shrinkFrame(src *image.RGBA) *image.RGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := screenshotDimensions(w, h)
	if w == dw && h == dh {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var r, g, b, n int
			for sy := y * h / dh; sy < (y+1)*h/dh; sy++ {
				for sx := x * w / dw; sx < (x+1)*w/dw; sx++ {
					i := sy*src.Stride + sx*4
					r += int(src.Pix[i])
					g += int(src.Pix[i+1])
					b += int(src.Pix[i+2])
					n++
				}
			}
			dst.SetRGBA(x, y, color.RGBA{uint8(r / n), uint8(g / n), uint8(b / n), 255})
		}
	}
	return dst
}

var markGlyphs = map[rune][5]byte{
	'[': {6, 4, 4, 4, 6}, ']': {3, 1, 1, 1, 3},
	'0': {7, 5, 5, 5, 7}, '1': {2, 6, 2, 2, 7}, '2': {7, 1, 7, 4, 7}, '3': {7, 1, 7, 1, 7}, '4': {5, 5, 7, 1, 1},
	'5': {7, 4, 7, 1, 7}, '6': {7, 4, 7, 5, 7}, '7': {7, 1, 2, 2, 2}, '8': {7, 5, 7, 5, 7}, '9': {7, 5, 7, 1, 7},
}

func drawSetOfMarks(img *image.RGBA, mr rect, elements []uiElement) {
	scale := max(2, (max(img.Rect.Dx(), img.Rect.Dy())+1023)/1024)
	origin := image.Pt(int(mr.Left), int(mr.Top))
	for _, el := range elements {
		if el.IsPassword || el.IsOffscreen || !el.IsEnabled || el.ID < 1 || el.ID > maxUIElements {
			continue
		}
		r := el.Rect
		area := image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom)).Sub(origin).Intersect(img.Bounds())
		if area.Empty() {
			continue
		}
		label := "[" + strconv.Itoa(el.ID) + "]"
		w, h := (4*len(label)+1)*scale, 7*scale
		x, y := max(0, min(area.Min.X, img.Rect.Dx()-w)), max(0, min(area.Min.Y, img.Rect.Dy()-h))
		draw.Draw(img, image.Rect(x, y, x+w, y+h), image.Black, image.Point{}, draw.Src)
		for i, ch := range label {
			for row, bits := range markGlyphs[ch] {
				for col := 0; col < 3; col++ {
					if bits&(4>>col) != 0 {
						a, b := x+(1+4*i+col)*scale, y+(1+row)*scale
						draw.Draw(img, image.Rect(a, b, a+scale, b+scale), image.White, image.Point{}, draw.Src)
					}
				}
			}
		}
	}
}

func screenshotDimensions(width, height int) (int, int) {
	longest := width
	if height > longest {
		longest = height
	}
	if longest <= screenshotMaxDimension {
		return width, height
	}
	w := (width*screenshotMaxDimension + longest/2) / longest
	h := (height*screenshotMaxDimension + longest/2) / longest
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return w, h
}

func screenshotEncodeJPEG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	for _, quality := range [...]int{85, 75, 65, 50, 35} {
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, fmt.Errorf("encode screenshot: %w", err)
		}
		if buf.Len() <= screenshotMaxJPEGBytes {
			// Return an exact-sized copy so large scratch buffers can be GC'd.
			out := make([]byte, buf.Len())
			copy(out, buf.Bytes())
			return out, nil
		}
	}
	return nil, fmt.Errorf("encoded screenshot exceeds %d bytes", screenshotMaxJPEGBytes)
}
