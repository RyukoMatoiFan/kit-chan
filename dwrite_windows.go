package main

import (
	"math"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// Slots from dwrite.h and d2d1.h, including IUnknown. Windows amd64
// passes D2D1_POINT_2F by value in one register (origin zero here).
type dwObject struct{ vt *[64]uintptr }

//go:uintptrescapes
func (o *dwObject) call(slot int, args ...uintptr) bool {
	hr, _, _ := syscall.SyscallN(o.vt[slot], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return int32(hr) >= 0
}
func (o *dwObject) release() {
	if o != nil {
		o.call(2)
	}
}

var (
	dwCreate      = syscall.NewLazyDLL("dwrite.dll").NewProc("DWriteCreateFactory")
	d2Create      = syscall.NewLazyDLL("d2d1.dll").NewProc("D2D1CreateFactory")
	dwFont        = gdi32.NewProc("GetObjectW")
	colorRenderer dwRenderer
)

type dwRenderer struct {
	sync.Mutex
	write, factory, target *dwObject
}

func (d *dwRenderer) Close() {
	d.Lock()
	defer d.Unlock()
	d.target.release()
	d.factory.release()
	d.write.release()
	d.target, d.factory, d.write = nil, nil, nil
}
func dwFloat(n int32) uintptr { return uintptr(math.Float32bits(float32(n))) }

func (d *dwRenderer) init() bool {
	if d.target != nil {
		return true
	}
	if unsafe.Sizeof(uintptr(0)) != 8 || dwCreate.Find() != nil || d2Create.Find() != nil {
		return false
	}
	if d.write == nil {
		iid := syscall.GUID{Data1: 0xb859ee5a, Data2: 0xd838, Data3: 0x4b5b, Data4: [8]byte{0xa2, 0xe8, 0x1a, 0xdc, 0x7d, 0x93, 0xdb, 0x48}}
		hr, _, _ := dwCreate.Call(0, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&d.write)))
		if int32(hr) < 0 {
			return false
		}
	}
	if d.factory == nil {
		iid := syscall.GUID{Data1: 0x06152247, Data2: 0x6f50, Data3: 0x465a, Data4: [8]byte{0x92, 0x45, 0x11, 0x8b, 0xfd, 0x3b, 0x60, 0x07}}
		hr, _, _ := d2Create.Call(1, uintptr(unsafe.Pointer(&iid)), 0, uintptr(unsafe.Pointer(&d.factory)))
		if int32(hr) < 0 {
			return false
		}
	}
	// Opaque BGRA DC, ignore alpha. All coordinates are physical pixels.
	// Use software for small DC transfers to avoid a GPU readback per run.
	props := [7]uint32{1, 87, 3, math.Float32bits(96), math.Float32bits(96)}
	if !d.factory.call(16, uintptr(unsafe.Pointer(&props)), uintptr(unsafe.Pointer(&d.target))) {
		return false
	}
	d.target.call(51, dwFloat(96), dwFloat(96))
	return true
}

type dwLogFont struct {
	height, width, esc, orientation, weight                       int32
	italic, underline, strike, charset, out, clip, quality, pitch byte
	face                                                          [32]uint16
}

func (d *dwRenderer) layout(font uintptr, style int, u []uint16, w, h int32, flags uintptr) *dwObject {
	var lf dwLogFont
	if len(u) == 0 || font == 0 || !d.init() {
		return nil
	}
	if n, _, _ := dwFont.Call(font, unsafe.Sizeof(lf), uintptr(unsafe.Pointer(&lf))); n == 0 {
		return nil
	}
	size := max(lf.height, -lf.height)
	if style == boldStyle || style == boldItalicStyle || style == headingStyle {
		lf.weight = 700
	}
	if style == italicStyle || style == boldItalicStyle {
		lf.italic = 1
	}
	if style == codeStyle {
		copy(lf.face[:], utf16.Encode([]rune("Consolas\x00")))
	}
	var format, layout *dwObject
	if !d.write.call(15, uintptr(unsafe.Pointer(&lf.face)), 0, uintptr(lf.weight), uintptr(lf.italic)*2, 5, dwFloat(size), uintptr(unsafe.Pointer(u16ptr("en-us"))), uintptr(unsafe.Pointer(&format))) {
		return nil
	}
	defer format.release()
	format.call(5, 1) // no wrapping: transcript owns line breaks
	if flags&dtCenter != 0 {
		format.call(3, 2)
	} else if flags&2 != 0 {
		format.call(3, 1)
	}
	if flags&dtVCenter != 0 {
		format.call(4, 2)
	}
	if flags&dtEndEllipsis != 0 {
		var sign *dwObject
		if d.write.call(20, uintptr(unsafe.Pointer(format)), uintptr(unsafe.Pointer(&sign))) {
			defer sign.release()
			trim := [3]uint32{1}
			format.call(9, uintptr(unsafe.Pointer(&trim)), uintptr(unsafe.Pointer(sign)))
		}
	}
	if !d.write.call(18, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)), uintptr(unsafe.Pointer(format)), dwFloat(w), dwFloat(h), uintptr(unsafe.Pointer(&layout))) {
		return nil
	}
	return layout
}

type dwCluster struct {
	width        float32
	units, flags uint16
}

func (d *dwRenderer) measure(font uintptr, style int, text string) ([]int32, int32) {
	d.Lock()
	defer d.Unlock()
	u := utf16.Encode([]rune(text))
	layout := d.layout(font, style, u, 1<<20, 1<<20, 0)
	if layout == nil {
		return nil, 0
	}
	defer layout.release()
	var metrics struct {
		left, top, width, trailing, height, w, h float32
		depth, lines                             uint32
	}
	clusters := make([]dwCluster, len(u))
	var count uint32
	if !layout.call(60, uintptr(unsafe.Pointer(&metrics))) || !layout.call(62, uintptr(unsafe.Pointer(&clusters[0])), uintptr(len(u)), uintptr(unsafe.Pointer(&count))) {
		return nil, 0
	}
	xs := make([]int32, 1, len(u)+1)
	var x float32
	pos := 0
	for _, c := range clusters[:count] {
		end := pos + int(c.units)
		for pos < end {
			if !utf16.IsSurrogate(rune(u[pos])) || u[pos] < 0xdc00 {
				xs = append(xs, xs[len(xs)-1])
			}
			pos++
		}
		x += c.width
		xs[len(xs)-1] = int32(x + 0.5)
	}
	if pos != len(u) {
		return nil, 0
	}
	if len(xs) > 1 {
		full := max(x, max(metrics.width, metrics.trailing))
		xs[len(xs)-1] = max(xs[len(xs)-1], int32(math.Ceil(float64(full))))
	}
	return xs, int32(math.Ceil(float64(metrics.height)))
}

func (d *dwRenderer) draw(dc uintptr, r rect, text string, font uintptr, style int, color uint32, flags uintptr) bool {
	d.Lock()
	defer d.Unlock()
	layout := d.layout(font, style, utf16.Encode([]rune(text)), r.w(), r.h(), flags)
	if layout == nil {
		return false
	}
	defer layout.release()
	rt := d.target
	if !rt.call(57, dc, uintptr(unsafe.Pointer(&r))) {
		return false
	}
	rgba := [4]float32{float32(color&255) / 255, float32(color>>8&255) / 255, float32(color>>16&255) / 255, 1}
	var brush *dwObject
	if !rt.call(8, uintptr(unsafe.Pointer(&rgba)), 0, uintptr(unsafe.Pointer(&brush))) {
		return false
	}
	defer brush.release()
	rt.call(48)
	rt.call(28, 0, uintptr(unsafe.Pointer(layout)), uintptr(unsafe.Pointer(brush)), 4) // ENABLE_COLOR_FONT
	if !rt.call(49, 0, 0) {
		rt.release()
		d.target = nil
		return false
	}
	return true
}

func drawColorText(dc uintptr, r rect, text string, font uintptr, style int, color uint32, flags uintptr) {
	if text == "" || r.w() <= 0 || r.h() <= 0 {
		return
	}
	if colorRenderer.draw(dc, r, text, font, style, color, flags) {
		return
	}
	old, _, _ := procSelectObject.Call(dc, font)
	bubbleSetBkMode.Call(dc, transparentBk)
	bubbleSetTextColor.Call(dc, uintptr(color))
	procDrawTextW.Call(dc, uintptr(unsafe.Pointer(u16ptr(text))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags)
	procSelectObject.Call(dc, old)
}
