package main

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var noOCRLanguages = errors.New("no installed OCR languages")
var rawString = pdfBase.NewProc("WindowsGetStringRawBuffer")

type ocrWord struct {
	Text string
	Rect rect
	Line int
}

func winFactory(class string, iid winGUID) *pdfCOM {
	var name uintptr
	hr, _, _ := pdfCreateString.Call(uintptr(unsafe.Pointer(u16ptr(class))), uintptr(len(class)), uintptr(unsafe.Pointer(&name)))
	if int32(hr) < 0 {
		return nil
	}
	defer pdfDeleteString.Call(name)
	var f *pdfCOM
	hr, _, _ = pdfFactory.Call(name, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&f)))
	if int32(hr) < 0 {
		return nil
	}
	return f
}

func vectorEach(obj *pdfCOM, slot int, visit func(*pdfCOM) bool) bool {
	var v *pdfCOM
	if !obj.call(slot, uintptr(unsafe.Pointer(&v))) || v == nil {
		return false
	}
	defer v.release()
	var n uint32
	if !v.call(7, uintptr(unsafe.Pointer(&n))) {
		return false
	}
	for i := uint32(0); i < n; i++ {
		var item *pdfCOM
		if !v.call(6, uintptr(i), uintptr(unsafe.Pointer(&item))) || item == nil {
			return false
		}
		ok := visit(item)
		item.release()
		if !ok {
			return false
		}
	}
	return true
}

// Input is the masked, in-memory window image. No screen access here.
func recognizeMasked(data []byte, language string) ([]ocrWord, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fail := errUIAUnavailable
	hr, _, _ := pdfInit.Call(1)
	if int32(hr) < 0 {
		return nil, fail
	}
	defer pdfUninit.Call()
	f := winFactory("Windows.Media.Ocr.OcrEngine", winGUID{0x5bffa85a, 0x3384, 0x3540, [8]byte{0x99, 0x40, 0x69, 0x91, 0x20, 0xd4, 0x28, 0xa8}})
	if f == nil {
		return nil, fail
	}
	defer f.release()
	var engine *pdfCOM
	if !f.call(10, uintptr(unsafe.Pointer(&engine))) {
		return nil, fail
	}
	if engine == nil || language != "" {
		var preferred *pdfCOM
		installed := 0
		if !vectorEach(f, 7, func(lang *pdfCOM) bool {
			installed++
			var h uintptr
			if !lang.call(6, uintptr(unsafe.Pointer(&h))) {
				return false
			}
			defer pdfDeleteString.Call(h)
			var n uint32
			p, _, _ := rawString.Call(h, uintptr(unsafe.Pointer(&n)))
			tag := strings.ToLower(syscall.UTF16ToString(unsafe.Slice(*(**uint16)(unsafe.Pointer(&p)), n)))
			if language != "" && strings.HasPrefix(tag, language) && preferred == nil {
				return f.call(9, uintptr(unsafe.Pointer(lang)), uintptr(unsafe.Pointer(&preferred)))
			}
			return engine != nil || f.call(9, uintptr(unsafe.Pointer(lang)), uintptr(unsafe.Pointer(&engine)))
		}) {
			if preferred != nil {
				preferred.release()
			}
			if engine != nil {
				engine.release()
			}
			return nil, fail
		}
		if preferred != nil {
			if engine != nil {
				engine.release()
			}
			engine = preferred
		}
		if engine == nil {
			if installed == 0 {
				return nil, noOCRLanguages
			}
			return nil, fail
		}
	}
	defer engine.release()
	dec := winFactory("Windows.Graphics.Imaging.BitmapDecoder", winGUID{0x438ccb26, 0xbcef, 0x4e95, [8]byte{0xba, 0xd6, 0x23, 0xa8, 0x22, 0xe5, 0x8d, 1}})
	if dec == nil {
		return nil, fail
	}
	defer dec.release()
	mem, stream, err := pdfStreams(data)
	if err != nil {
		return nil, err
	}
	defer mem.release()
	defer stream.release()
	var op, d, frame, bmp, res *pdfCOM
	if !dec.call(14, uintptr(unsafe.Pointer(stream)), uintptr(unsafe.Pointer(&op))) || op == nil || !op.await(&d) {
		return nil, errors.New("BitmapDecoder.CreateAsync")
	}
	defer d.release()
	iid := winGUID{0xfe287c9a, 0x420c, 0x4963, [8]byte{0x87, 0xad, 0x69, 0x14, 0x36, 0xe0, 0x83, 0x83}}
	if !d.call(0, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&frame))) || frame == nil {
		return nil, fail
	}
	defer frame.release()
	if !frame.call(7, 87, 2, uintptr(unsafe.Pointer(&op))) || op == nil || !op.await(&bmp) {
		return nil, errors.New("GetSoftwareBitmapConvertedAsync")
	}
	defer bmp.release()
	if !engine.call(6, uintptr(unsafe.Pointer(bmp)), uintptr(unsafe.Pointer(&op))) || op == nil || !op.await(&res) {
		return nil, errors.New("RecognizeAsync")
	}
	defer res.release()
	var words []ocrWord
	line := 0
	if !vectorEach(res, 6, func(l *pdfCOM) bool {
		line++
		return vectorEach(l, 6, func(w *pdfCOM) bool {
			var b [4]float32
			var h uintptr
			if !w.call(6, uintptr(unsafe.Pointer(&b))) || !w.call(7, uintptr(unsafe.Pointer(&h))) {
				return false
			}
			defer pdfDeleteString.Call(h)
			var n uint32
			p, _, _ := rawString.Call(h, uintptr(unsafe.Pointer(&n)))
			s := syscall.UTF16ToString(unsafe.Slice(*(**uint16)(unsafe.Pointer(&p)), n))
			words = append(words, ocrWord{s, rect{int32(b[0]), int32(b[1]), int32(math.Ceil(float64(b[0] + b[2]))), int32(math.Ceil(float64(b[1] + b[3])))}, line})
			return true
		})
	}) {
		return nil, fail
	}
	return words, nil
}
