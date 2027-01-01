//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"

	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

// isSupportedImageExt reports whether ext (lowercase, with dot) is a supported image format.
func isSupportedImageExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".png", ".jpg", ".jpeg", ".bmp", ".gif", ".webp":
		return true
	}
	return false
}

// loadImageFileAsJPEG decodes a local image file (.png/.jpg/.jpeg/.bmp/.gif/.webp)
// and scales/re-encodes it into a bounded JPEG (<=2048px, <=4 MiB).
func loadImageFileAsJPEG(path string) ([]byte, error) {
	raw, err := limitedFile(path, maxDocument)
	if err != nil {
		return nil, fmt.Errorf("cannot open %q: %w", filepath.Base(path), err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("%q is empty", filepath.Base(path))
	}
	if len(raw) > 25*1024*1024 {
		return nil, fmt.Errorf("%q is too large", filepath.Base(path))
	}
	img, err := decodeImageBytes(raw, filepath.Ext(path))
	if err != nil {
		return nil, err
	}
	return normalizeImageToJPEG(img)
}

func decodeImageBytes(raw []byte, ext string) (image.Image, error) {
	switch strings.ToLower(ext) {
	case ".webp":
		return decodeWebP(raw)
	case ".bmp":
		return decodeBMP(raw)
	case ".png":
		return png.Decode(bytes.NewReader(raw))
	case ".jpg", ".jpeg":
		return jpeg.Decode(bytes.NewReader(raw))
	case ".gif":
		return gif.Decode(bytes.NewReader(raw))
	default:
		if len(raw) >= 2 && raw[0] == 'B' && raw[1] == 'M' {
			return decodeBMP(raw)
		}
		img, _, err := image.Decode(bytes.NewReader(raw))
		return img, err
	}
}

func normalizeImageToJPEG(src image.Image) ([]byte, error) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("empty image")
	}
	outW, outH := screenshotDimensions(w, h)
	dst := image.NewRGBA(image.Rect(0, 0, outW, outH))
	for y := 0; y < outH; y++ {
		sy := b.Min.Y + y*h/outH
		for x := 0; x < outW; x++ {
			sx := b.Min.X + x*w/outW
			r, g, bl, a := src.At(sx, sy).RGBA()
			// Composite over white background so transparent PNGs stay readable in JPEG.
			a8 := uint32(a >> 8)
			inv := 255 - a8
			rr := uint8((uint32(r>>8) + 255*inv/255))
			gg := uint8((uint32(g>>8) + 255*inv/255))
			bb := uint8((uint32(bl>>8) + 255*inv/255))
			if a8 == 255 {
				rr, gg, bb = uint8(r>>8), uint8(g>>8), uint8(bl>>8)
			}
			dst.SetRGBA(x, y, color.RGBA{R: rr, G: gg, B: bb, A: 255})
		}
	}
	return screenshotEncodeJPEG(dst)
}

// decodeBMP decodes uncompressed 24bpp or 32bpp Windows BMP files.
func decodeBMP(raw []byte) (image.Image, error) {
	if len(raw) < 54 || raw[0] != 'B' || raw[1] != 'M' {
		return nil, errors.New("invalid BMP header")
	}
	pixOff := int(binary.LittleEndian.Uint32(raw[10:14]))
	dib := raw[14:]
	return decodeDIB(dib, pixOff-14)
}

// decodeDIB decodes a Windows BITMAPINFOHEADER / BITMAPV5HEADER DIB buffer
// (as placed on the clipboard under CF_DIB / CF_DIBV5 or inside a BMP file).
func decodeDIB(dib []byte, explicitPixOff int) (image.Image, error) {
	if len(dib) < 40 {
		return nil, errors.New("DIB header too small")
	}
	hdrSize := int(binary.LittleEndian.Uint32(dib[0:4]))
	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	hRaw := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bpp := int(binary.LittleEndian.Uint16(dib[14:16]))
	comp := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := int(binary.LittleEndian.Uint32(dib[32:36]))

	topDown := hRaw < 0
	h := hRaw
	if h < 0 {
		h = -h
	}
	if w <= 0 || h <= 0 || uint64(w)*uint64(h) > screenshotMaxPixels {
		return nil, fmt.Errorf("unsupported DIB dimensions %dx%d", w, h)
	}
	if bpp != 24 && bpp != 32 {
		return nil, fmt.Errorf("unsupported DIB bit depth %d", bpp)
	}
	if comp != 0 && comp != 3 { // BI_RGB or BI_BITFIELDS
		return nil, fmt.Errorf("unsupported DIB compression %d", comp)
	}

	pixOff := explicitPixOff
	if pixOff <= 0 {
		pixOff = hdrSize + clrUsed*4
		if comp == 3 && hdrSize == 40 {
			pixOff += 12 // 3 color masks follow BITMAPINFOHEADER
		}
	}
	if pixOff < hdrSize || pixOff >= len(dib) {
		return nil, errors.New("DIB pixel offset out of range")
	}

	bytesPerPx := bpp / 8
	stride := ((w*bytesPerPx + 3) / 4) * 4
	if pixOff+stride*h > len(dib) {
		return nil, errors.New("DIB pixel buffer truncated")
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		srcY := y
		if !topDown {
			srcY = h - 1 - y
		}
		rowOff := pixOff + srcY*stride
		for x := 0; x < w; x++ {
			p := rowOff + x*bytesPerPx
			b, g, r := dib[p], dib[p+1], dib[p+2]
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	return img, nil
}

// clipboardHasImage reports whether the Windows clipboard currently holds an image.
func clipboardHasImage() bool {
	for _, fmtID := range []uintptr{cfDIBV5, cfDIB, cfBitmap} {
		if ok, _, _ := procIsClipboardFmtAvail.Call(fmtID); ok != 0 {
			return true
		}
	}
	return false
}

// readClipboardImage reads an image from the Windows clipboard (CF_DIBV5,
// CF_DIB, or CF_BITMAP) and encodes it as a bounded JPEG.
func readClipboardImage(hwnd uintptr) ([]byte, bool, error) {
	if !clipboardHasImage() {
		return nil, false, nil
	}
	if ok, _, _ := procOpenClipboard.Call(hwnd); ok == 0 {
		return nil, false, errors.New("cannot open clipboard")
	}
	defer procCloseClipboard.Call()

	for _, fmtID := range []uintptr{cfDIBV5, cfDIB} {
		hMem, _, _ := procGetClipboardData.Call(fmtID)
		if hMem == 0 {
			continue
		}
		sz, _, _ := procGlobalSize.Call(hMem)
		if sz < 40 || sz > 64*1024*1024 {
			continue
		}
		ptr, _, _ := procGlobalLock.Call(hMem)
		if ptr == 0 {
			continue
		}
		buf := make([]byte, sz)
		procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, sz)
		procGlobalUnlock.Call(hMem)
		img, err := decodeDIB(buf, 0)
		if err != nil {
			continue
		}
		jpegBytes, err := normalizeImageToJPEG(img)
		return jpegBytes, true, err
	}

	// Fallback: CF_BITMAP via GetDIBits.
	hBmp, _, _ := procGetClipboardData.Call(cfBitmap)
	if hBmp != 0 {
		img, err := readHBitmap(hBmp)
		if err != nil {
			return nil, true, err
		}
		jpegBytes, err := normalizeImageToJPEG(img)
		return jpegBytes, true, err
	}
	return nil, false, nil
}

func readHBitmap(hBmp uintptr) (image.Image, error) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, errors.New("GetDC failed")
	}
	defer procReleaseDC.Call(0, screenDC)

	var bi bitmapInfo
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	// Query dimensions first (lpvBits = 0).
	if r, _, _ := procGetDIBits.Call(screenDC, hBmp, 0, 0, 0, uintptr(unsafe.Pointer(&bi)), uintptr(dibRGBColors)); r == 0 {
		return nil, errors.New("GetDIBits header query failed")
	}
	w, h := int(bi.Header.BiWidth), int(bi.Header.BiHeight)
	if h < 0 {
		h = -h
	}
	if w <= 0 || h <= 0 || uint64(w)*uint64(h) > screenshotMaxPixels {
		return nil, fmt.Errorf("unsupported bitmap size %dx%d", w, h)
	}
	bi.Header.BiHeight = -int32(h)
	bi.Header.BiPlanes = 1
	bi.Header.BiBitCount = 32
	bi.Header.BiCompression = biRGB

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rows, _, _ := procGetDIBits.Call(screenDC, hBmp, 0, uintptr(h),
		uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&bi)), uintptr(dibRGBColors))
	if int(rows) != h {
		return nil, errors.New("GetDIBits pixel read failed")
	}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2] = img.Pix[i+2], img.Pix[i]
		img.Pix[i+3] = 255
	}
	return img, nil
}

// WIC uses the installed WebP codec. Decode from the same bounded memory buffer.
func decodeWebP(raw []byte) (image.Image, error) {
	unavailable := errors.New(T("err.webp"))
	if len(raw) < 12 || string(raw[:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		return nil, unavailable
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 2)
	if int32(hr) >= 0 {
		defer procCoUninitialize.Call()
	} else if uint32(hr) != 0x80010106 {
		return nil, unavailable
	}
	cls := winGUID{0xcacaf262, 0x9370, 0x4615, [8]byte{0xa1, 0x3b, 0x9f, 0x55, 0x39, 0xda, 0x4c, 0x0a}}
	iid := winGUID{0xec5ec8a9, 0xc395, 0x4314, [8]byte{0x9c, 0x77, 0x54, 0xd7, 0xa9, 0x35, 0xff, 0x70}}
	factory := probeCOM(cls, iid)
	if factory == nil {
		return nil, unavailable
	}
	defer factory.release()
	ptr, _, _ := pdfMem.Call(uintptr(unsafe.Pointer(&raw[0])), uintptr(len(raw)))
	if ptr == 0 {
		return nil, unavailable
	}
	stream := *(**pdfCOM)(unsafe.Pointer(&ptr))
	defer stream.release()
	var decoder, frame, source *pdfCOM
	if !factory.call(4, ptr, 0, 0, uintptr(unsafe.Pointer(&decoder))) || decoder == nil {
		return nil, unavailable
	}
	defer decoder.release()
	if !decoder.call(13, 0, uintptr(unsafe.Pointer(&frame))) || frame == nil {
		return nil, unavailable
	}
	defer frame.release()
	var w, h uint32
	if !frame.call(3, uintptr(unsafe.Pointer(&w)), uintptr(unsafe.Pointer(&h))) || w == 0 || h == 0 || uint64(w)*uint64(h) > 32<<20 {
		return nil, unavailable
	}
	rgba := winGUID{0xf5c7ad2d, 0x6a8d, 0x43dd, [8]byte{0xa7, 0xa8, 0xa2, 0x99, 0x35, 0x26, 0x1a, 0xe9}}
	convert := syscall.NewLazyDLL("windowscodecs.dll").NewProc("WICConvertBitmapSource")
	if convert.Find() != nil {
		return nil, unavailable
	}
	hr, _, _ = convert.Call(uintptr(unsafe.Pointer(&rgba)), uintptr(unsafe.Pointer(frame)), uintptr(unsafe.Pointer(&source)))
	if int32(hr) < 0 || source == nil {
		return nil, unavailable
	}
	defer source.release()
	dst := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	if !source.call(7, 0, uintptr(dst.Stride), uintptr(len(dst.Pix)), uintptr(unsafe.Pointer(&dst.Pix[0]))) {
		return nil, unavailable
	}
	return dst, nil
}
