package main

import (
	"bytes"
	"crypto/sha256"
	"image/png"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

func scanAction(path string, b []byte) localAction {
	return localAction{label: T("doc.pages") + " 1–3 · " + displayLiteral(filepath.Base(path)), kind: "scan", path: path, digest: sha256.Sum256(b)}
}

func (a localAction) render(p policyOptions) ([]*dib, error) {
	b, err := documentBytes(p, a.path)
	if err != nil || sha256.Sum256(b) != a.digest {
		return nil, errPrivacyBlocked
	}
	return renderPDF(b)
}

// Windows SDK windows.data.pdf.h, asyncinfo.h and shcore.h, x64 ABI.
// SHCreateMemStream copies the input. No file paths or temporary files cross
// the WinRT boundary. All interface pointers stay on this MTA thread.
type pdfCOM struct{ vt *[16]uintptr }

func (o *pdfCOM) release() { syscall.SyscallN(o.vt[2], uintptr(unsafe.Pointer(o))) }

//go:uintptrescapes
func (o *pdfCOM) call(slot int, args ...uintptr) bool {
	hr, _, _ := syscall.SyscallN(o.vt[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return int32(hr) >= 0
}

var (
	pdfBase         = syscall.NewLazyDLL("combase.dll")
	pdfInit         = pdfBase.NewProc("RoInitialize")
	pdfUninit       = pdfBase.NewProc("RoUninitialize")
	pdfFactory      = pdfBase.NewProc("RoGetActivationFactory")
	pdfCreateString = pdfBase.NewProc("WindowsCreateString")
	pdfDeleteString = pdfBase.NewProc("WindowsDeleteString")
	pdfMem          = syscall.NewLazyDLL("shlwapi.dll").NewProc("SHCreateMemStream")
	pdfRandom       = syscall.NewLazyDLL("shcore.dll").NewProc("CreateRandomAccessStreamOverStream")
	pdfStaticsIID   = winGUID{0x433a0b5f, 0xc007, 0x4788, [8]byte{0x90, 0xf2, 8, 0x14, 0x3d, 0x92, 0x25, 0x99}}
	pdfStreamIID    = winGUID{0x905a0fe1, 0xbc53, 0x11df, [8]byte{0x8c, 0x49, 0, 0x1e, 0x4f, 0xc6, 0x86, 0xda}}
	pdfAsyncIID     = winGUID{0x36, 0, 0, [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
)

func pdfStreams(data []byte) (*pdfCOM, *pdfCOM, error) {
	var ptr *byte
	if len(data) > 0 {
		ptr = &data[0]
	}
	var mem, random *pdfCOM
	// Use an out pointer through the native call's return word.
	raw, _, _ := pdfMem.Call(uintptr(unsafe.Pointer(ptr)), uintptr(len(data)))
	if raw == 0 {
		return nil, nil, errUIAUnavailable
	}
	mem = *(**pdfCOM)(unsafe.Pointer(&raw))
	hr, _, _ := pdfRandom.Call(raw, 0, uintptr(unsafe.Pointer(&pdfStreamIID)), uintptr(unsafe.Pointer(&random)))
	if int32(hr) < 0 || random == nil {
		mem.release()
		return nil, nil, errUIAUnavailable
	}
	return mem, random, nil
}
func (op *pdfCOM) await(result **pdfCOM) bool {
	defer op.release()
	var info *pdfCOM
	if !op.call(0, uintptr(unsafe.Pointer(&pdfAsyncIID)), uintptr(unsafe.Pointer(&info))) || info == nil {
		return false
	}
	defer info.release()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var state int32
		if !info.call(7, uintptr(unsafe.Pointer(&state))) || state > 1 {
			return false
		}
		if state == 1 {
			if result == nil {
				return op.call(8)
			}
			return op.call(8, uintptr(unsafe.Pointer(result))) && *result != nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	info.call(9)
	return false
}

func renderPDF(data []byte) ([]*dib, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, p := range []*syscall.LazyProc{pdfInit, pdfUninit, pdfFactory, pdfCreateString, pdfDeleteString, pdfMem, pdfRandom} {
		if p.Find() != nil {
			return nil, errUIAUnavailable
		}
	}
	hr, _, _ := pdfInit.Call(1)
	if int32(hr) < 0 {
		return nil, errUIAUnavailable
	}
	defer pdfUninit.Call()
	const class = "Windows.Data.Pdf.PdfDocument"
	var name uintptr
	hr, _, _ = pdfCreateString.Call(uintptr(unsafe.Pointer(u16ptr(class))), uintptr(len(class)), uintptr(unsafe.Pointer(&name)))
	if int32(hr) < 0 {
		return nil, errUIAUnavailable
	}
	defer pdfDeleteString.Call(name)
	var factory, op, doc *pdfCOM
	hr, _, _ = pdfFactory.Call(name, uintptr(unsafe.Pointer(&pdfStaticsIID)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 || factory == nil {
		return nil, errUIAUnavailable
	}
	defer factory.release()
	mem, stream, err := pdfStreams(data)
	if err != nil {
		return nil, err
	}
	defer mem.release()
	defer stream.release()
	if !factory.call(8, uintptr(unsafe.Pointer(stream)), uintptr(unsafe.Pointer(&op))) || op == nil || !op.await(&doc) {
		return nil, errUIAUnavailable
	}
	defer doc.release()
	var count uint32
	if !doc.call(7, uintptr(unsafe.Pointer(&count))) || count == 0 {
		return nil, errUIAUnavailable
	}
	var pages []*dib
	for i := uint32(0); i < min(count, 3); i++ {
		page, err := doc.page(i)
		if err != nil {
			return nil, err
		}
		pages = append(pages, page)
	}
	return pages, nil
}

func (doc *pdfCOM) page(i uint32) (*dib, error) {
	var page, op *pdfCOM
	if !doc.call(6, uintptr(i), uintptr(unsafe.Pointer(&page))) || page == nil {
		return nil, errUIAUnavailable
	}
	defer page.release()
	var size [2]float32
	if !page.call(10, uintptr(unsafe.Pointer(&size))) || !(size[0] > 0 && size[1] > 0 && size[0] <= 4096 && size[1] <= 4096 && size[0]*size[1] <= 8e6) {
		return nil, errUIAUnavailable
	}
	mem, stream, err := pdfStreams(nil)
	if err != nil {
		return nil, err
	}
	defer mem.release()
	defer stream.release()
	if !page.call(6, uintptr(unsafe.Pointer(stream)), uintptr(unsafe.Pointer(&op))) || op == nil || !op.await(nil) {
		return nil, errUIAUnavailable
	}
	var n uint64
	if !stream.call(6, uintptr(unsafe.Pointer(&n))) || n == 0 || n > 32<<20 || !mem.call(5, 0, 0, 0) {
		return nil, errUIAUnavailable
	}
	b := make([]byte, n)
	var read uint32
	if !mem.call(3, uintptr(unsafe.Pointer(&b[0])), uintptr(n), uintptr(unsafe.Pointer(&read))) || uint64(read) != n {
		return nil, errUIAUnavailable
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	return decodePremultipliedRawDIB(img), nil
}

// Local-only viewer. Clicking advances pages. Escape or closing discards them.
type localPreview struct {
	pages []*dib
	index int
}

var previews = map[uintptr]*localPreview{}
var localPreviewProc = syscall.NewCallback(func(h uintptr, msg uint32, w, l uintptr) uintptr {
	if v := previews[h]; v != nil {
		switch msg {
		case wmDestroy:
			delete(previews, h)
		case wmLButtonUp, wmKeyDown:
			if msg == wmKeyDown && w == 27 {
				procDestroyWindow.Call(h)
				return 0
			}
			if msg == wmLButtonUp || w == 39 || w == 37 {
				delta := 1
				if w == 37 {
					delta = -1
				}
				v.index = (v.index + len(v.pages) + delta) % len(v.pages)
				invalidate(h)
			}
			return 0
		case wmPaint:
			var ps paintStruct
			dc, _, _ := procBeginPaint.Call(h, uintptr(unsafe.Pointer(&ps)))
			r := getClientRect(h)
			d := v.pages[v.index]
			width := min(r.w(), r.h()*d.W/d.H)
			procPatBltPreview.Call(dc, 0, 0, uintptr(r.w()), uintptr(r.h()), 0xff0062)
			d.drawTo(dc, width, width*d.H/d.W)
			procEndPaint.Call(h, uintptr(unsafe.Pointer(&ps)))
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(h, uintptr(msg), w, l)
	return r
})
var procPatBltPreview = gdi32.NewProc("PatBlt")

func (c *chatWindow) preview(pages []*dib) error {
	if len(pages) == 0 {
		return errUIAUnavailable
	}
	wc := wndClassExW{LpfnWndProc: localPreviewProc, HInstance: hInstance(), LpszClassName: u16ptr("KitChanLocalPreview")}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	area := targetMonitorRect(c.hwnd)
	h, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(wc.LpszClassName)), uintptr(unsafe.Pointer(u16ptr(T("doc.preview")))), 0xcf0000, uintptr(area.Left+area.w()/10), uintptr(area.Top+area.h()/12), uintptr(area.w()*4/5), uintptr(area.h()*5/6), c.hwnd, 0, wc.HInstance, 0)
	if h == 0 {
		return errUIAUnavailable
	}
	previews[h] = &localPreview{pages: pages}
	nativeOverlayHooks.SetDisplayAffinity(h, 0x11)
	showWindow(h, swShowNormal)
	return nil
}
