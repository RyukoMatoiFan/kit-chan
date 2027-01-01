//go:build windows

package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/png"
	"math"
	"unsafe"
)

//go:embed assets/kit-chan-chibi.png
var artworkPNG []byte

const (
	mascotBaseDIP = 210
	mascotPadDIP  = 10
)

// dib holds a top-down 32bpp BGRA pixel buffer plus its BITMAPINFO.
// For layered windows, pixels are premultiplied BGRA.
type dib struct {
	info bitmapInfo
	bits []byte
	W    int32
	H    int32
	// Optional tight opaque bounding box (alpha > 0) for fast resampling skip.
	MinX, MinY, MaxX, MaxY int
}

func (d *dib) drawTo(hdc uintptr, dstW, dstH int32) {
	procSetStretchBltMode.Call(hdc, uintptr(colorOnColor))
	procStretchDIBits.Call(hdc,
		0, 0, uintptr(dstW), uintptr(dstH),
		0, 0, uintptr(d.W), uintptr(d.H),
		uintptr(unsafe.Pointer(&d.bits[0])),
		uintptr(unsafe.Pointer(&d.info)),
		uintptr(dibRGBColors), uintptr(srcCopy))
}

// loadArtwork decodes the embedded chibi PNG at 96 DPI (used by tests and default startup).
func loadArtwork() (*dib, error) {
	return loadMascotDIBForDPI(artworkPNG, 96)
}

// mascotDimensionsForDPI returns the logical content size and hit-test padding
// in physical pixels for the given monitor DPI.
func mascotDimensionsForDPI(dpi int32) (contentPx, padPx int) {
	if dpi <= 0 {
		dpi = 96
	}
	contentPx = int((int64(mascotBaseDIP)*int64(dpi) + 48) / 96)
	padPx = int((int64(mascotPadDIP)*int64(dpi) + 48) / 96)
	if contentPx < 32 {
		contentPx = 32
	}
	if padPx < 4 {
		padPx = 4
	}
	return contentPx, padPx
}

// loadMascotDIBForDPI decodes pngData and scales it to the mascot size for dpi,
// adding an invisible alpha=1 hit-test padding around the silhouette.
func loadMascotDIBForDPI(pngData []byte, dpi int32) (*dib, error) {
	src, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("decode embedded artwork: %w", err)
	}
	contentPx, padPx := mascotDimensionsForDPI(dpi)
	return buildPremultipliedSprite(src, contentPx, padPx), nil
}

// loadRawSpriteDIB decodes pngData 1:1 into a premultiplied BGRA DIB without
// resampling or hit-test padding so animations can render in a single pass.
func loadRawSpriteDIB(pngData []byte) (*dib, error) {
	src, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("decode embedded sprite: %w", err)
	}
	return decodePremultipliedRawDIB(src), nil
}

func decodePremultipliedRawDIB(src image.Image) *dib {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	bits := make([]byte, w*h*4)
	minX, minY := w, h
	maxX, maxY := -1, -1

	for y := 0; y < h; y++ {
		row := y * w
		for x := 0; x < w; x++ {
			r, g, bl, a := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a == 0 {
				continue
			}
			a8 := uint8((a + 128) / 257)
			if a8 == 0 {
				continue
			}
			pr := uint8((r + 128) / 257)
			pg := uint8((g + 128) / 257)
			pb := uint8((bl + 128) / 257)
			if pr > a8 {
				pr = a8
			}
			if pg > a8 {
				pg = a8
			}
			if pb > a8 {
				pb = a8
			}
			i := (row + x) * 4
			bits[i+0] = pb
			bits[i+1] = pg
			bits[i+2] = pr
			bits[i+3] = a8
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if maxX < minX {
		minX, minY, maxX, maxY = 0, 0, w-1, h-1
	}

	d := &dib{
		bits: bits,
		W:    int32(w),
		H:    int32(h),
		MinX: minX,
		MinY: minY,
		MaxX: maxX,
		MaxY: maxY,
	}
	d.info.Header.BiSize = uint32(unsafe.Sizeof(d.info.Header))
	d.info.Header.BiWidth = d.W
	d.info.Header.BiHeight = -d.H
	d.info.Header.BiPlanes = 1
	d.info.Header.BiBitCount = 32
	d.info.Header.BiCompression = biRGB
	return d
}

// sampleCatmullRomPremul performs sharp 4x4 Catmull-Rom bicubic sampling on a
// premultiplied BGRA pixel buffer, clamping alpha to [0,255] and RGB to [0,A]
// so line art stays crisp without negative-lobe halos or invalid premul pixels.
func sampleCatmullRomPremul(bits []byte, sw, sh int, fx, fy float64) (b, g, r, a float64) {
	if fx < -1.5 || fy < -1.5 || fx > float64(sw)+0.5 || fy > float64(sh)+0.5 {
		return 0, 0, 0, 0
	}
	x0 := int(math.Floor(fx))
	y0 := int(math.Floor(fy))
	tx := float32(fx - float64(x0))
	ty := float32(fy - float64(y0))

	tx2 := tx * tx
	tx3 := tx2 * tx
	wx0 := -0.5*tx3 + tx2 - 0.5*tx
	wx1 := 1.5*tx3 - 2.5*tx2 + 1.0
	wx2 := -1.5*tx3 + 2.0*tx2 + 0.5*tx
	wx3 := 0.5*tx3 - 0.5*tx2

	ty2 := ty * ty
	ty3 := ty2 * ty
	var wy [4]float32
	wy[0] = -0.5*ty3 + ty2 - 0.5*ty
	wy[1] = 1.5*ty3 - 2.5*ty2 + 1.0
	wy[2] = -1.5*ty3 + 2.0*ty2 + 0.5*ty
	wy[3] = 0.5*ty3 - 0.5*ty2

	var sb, sg, sr, sa float32
	fastX := x0 >= 1 && x0+2 < sw

	for ky := 0; ky < 4; ky++ {
		ry := y0 - 1 + ky
		if ry < 0 || ry >= sh {
			continue
		}
		wyk := wy[ky]
		rowOff := ry * sw
		if fastX {
			i0 := (rowOff + x0 - 1) * 4
			i1 := i0 + 4
			i2 := i0 + 8
			i3 := i0 + 12
			rb := float32(bits[i0+0])*wx0 + float32(bits[i1+0])*wx1 + float32(bits[i2+0])*wx2 + float32(bits[i3+0])*wx3
			rg := float32(bits[i0+1])*wx0 + float32(bits[i1+1])*wx1 + float32(bits[i2+1])*wx2 + float32(bits[i3+1])*wx3
			rr := float32(bits[i0+2])*wx0 + float32(bits[i1+2])*wx1 + float32(bits[i2+2])*wx2 + float32(bits[i3+2])*wx3
			ra := float32(bits[i0+3])*wx0 + float32(bits[i1+3])*wx1 + float32(bits[i2+3])*wx2 + float32(bits[i3+3])*wx3
			sb += rb * wyk
			sg += rg * wyk
			sr += rr * wyk
			sa += ra * wyk
			continue
		}
		var rb, rg, rr, ra float32
		wx := [4]float32{wx0, wx1, wx2, wx3}
		for kx := 0; kx < 4; kx++ {
			rx := x0 - 1 + kx
			if rx < 0 || rx >= sw {
				continue
			}
			i := (rowOff + rx) * 4
			w := wx[kx]
			rb += float32(bits[i+0]) * w
			rg += float32(bits[i+1]) * w
			rr += float32(bits[i+2]) * w
			ra += float32(bits[i+3]) * w
		}
		sb += rb * wyk
		sg += rg * wyk
		sr += rr * wyk
		sa += ra * wyk
	}

	if sa <= 0 {
		return 0, 0, 0, 0
	}
	if sa > 255 {
		sa = 255
	}
	if sb < 0 {
		sb = 0
	} else if sb > sa {
		sb = sa
	}
	if sg < 0 {
		sg = 0
	} else if sg > sa {
		sg = sa
	}
	if sr < 0 {
		sr = 0
	} else if sr > sa {
		sr = sa
	}
	return float64(sb), float64(sg), float64(sr), float64(sa)
}

// buildPremultipliedSprite resamples src into a (contentPx+2*padPx) square
// premultiplied BGRA DIB and applies an invisible alpha=1 hit-test pad of
// radius padPx around opaque silhouette pixels (A >= 20) so clicks near thin
// edges never fall through the layered window.
func buildPremultipliedSprite(src image.Image, contentPx, padPx int) *dib {
	b := src.Bounds()
	total := contentPx + 2*padPx
	bits := make([]byte, total*total*4)

	srcW, srcH := b.Dx(), b.Dy()
	if contentPx*2 > srcW && contentPx*2 > srcH {
		// Sharp Catmull-Rom premultiplied resampling preserves crisp line art
		// at fractional DPI ratios (e.g. 256 -> 210 at 100% or 256 -> 315 at 150%).
		raw := decodePremultipliedRawDIB(src)
		for y := 0; y < contentPx; y++ {
			fy := (float64(y)+0.5)*float64(srcH)/float64(contentPx) - 0.5
			if fy < float64(raw.MinY)-2 || fy > float64(raw.MaxY)+2 {
				continue
			}
			for x := 0; x < contentPx; x++ {
				fx := (float64(x)+0.5)*float64(srcW)/float64(contentPx) - 0.5
				if fx < float64(raw.MinX)-2 || fx > float64(raw.MaxX)+2 {
					continue
				}
				fb, fg, fr, fa := sampleCatmullRomPremul(raw.bits, srcW, srcH, fx, fy)
				if fa < 0.5 {
					continue
				}
				a8 := uint8(math.Min(255.0, math.Round(fa)))
				pb := uint8(math.Min(float64(a8), math.Round(fb)))
				pg := uint8(math.Min(float64(a8), math.Round(fg)))
				pr := uint8(math.Min(float64(a8), math.Round(fr)))
				i := ((y+padPx)*total + (x + padPx)) * 4
				bits[i+0] = pb
				bits[i+1] = pg
				bits[i+2] = pr
				bits[i+3] = a8
			}
		}
	} else {
		for y := 0; y < contentPx; y++ {
			top := b.Min.Y + y*srcH/contentPx
			bottom := b.Min.Y + (y+1)*srcH/contentPx
			if bottom <= top {
				bottom = top + 1
			}
			for x := 0; x < contentPx; x++ {
				left := b.Min.X + x*srcW/contentPx
				right := b.Min.X + (x+1)*srcW/contentPx
				if right <= left {
					right = left + 1
				}
				var rSum, gSum, bSum, aSum, count uint64
				for sy := top; sy < bottom; sy++ {
					for sx := left; sx < right; sx++ {
						r, g, bl, a := src.At(sx, sy).RGBA()
						rSum += uint64(r)
						gSum += uint64(g)
						bSum += uint64(bl)
						aSum += uint64(a)
						count++
					}
				}
				if aSum == 0 || count == 0 {
					continue
				}
				// RGBA() values are already alpha-premultiplied 16-bit [0..65535].
				// Divide by 257 (not >>8) so 65535 maps to 255 without uint8 overflow.
				a8 := uint8((aSum/count + 128) / 257)
				if a8 == 0 {
					continue
				}
				pr := uint8((rSum/count + 128) / 257)
				pg := uint8((gSum/count + 128) / 257)
				pb := uint8((bSum/count + 128) / 257)
				if pr > a8 {
					pr = a8
				}
				if pg > a8 {
					pg = a8
				}
				if pb > a8 {
					pb = a8
				}
				i := ((y+padPx)*total + (x + padPx)) * 4
				bits[i+0] = pb
				bits[i+1] = pg
				bits[i+2] = pr
				bits[i+3] = a8
			}
		}
	}

	applyHitPad(bits, total, total, padPx)

	d := &dib{bits: bits, W: int32(total), H: int32(total)}
	d.info.Header.BiSize = uint32(unsafe.Sizeof(d.info.Header))
	d.info.Header.BiWidth = d.W
	d.info.Header.BiHeight = -d.H // top-down
	d.info.Header.BiPlanes = 1
	d.info.Header.BiBitCount = 32
	d.info.Header.BiCompression = biRGB
	return d
}

// applyHitPad performs a fast separable box dilation of radius rad around all
// silhouette pixels (alpha >= 20), setting dilated fully-transparent pixels to
// premultiplied (0, 0, 0, 1) — visually invisible yet clickable in ULW_ALPHA.
func applyHitPad(bits []byte, w, h, rad int) {
	if rad <= 0 || w <= 0 || h <= 0 {
		return
	}
	mask := make([]bool, w*h)
	for i := 0; i < w*h; i++ {
		if bits[i*4+3] >= 20 {
			mask[i] = true
		}
	}
	horiz := make([]bool, w*h)
	for y := 0; y < h; y++ {
		row := y * w
		cnt := 0
		for x := 0; x <= rad && x < w; x++ {
			if mask[row+x] {
				cnt++
			}
		}
		for x := 0; x < w; x++ {
			if cnt > 0 {
				horiz[row+x] = true
			}
			if x-rad >= 0 && mask[row+x-rad] {
				cnt--
			}
			if x+rad+1 < w && mask[row+x+rad+1] {
				cnt++
			}
		}
	}
	for x := 0; x < w; x++ {
		cnt := 0
		for y := 0; y <= rad && y < h; y++ {
			if horiz[y*w+x] {
				cnt++
			}
		}
		for y := 0; y < h; y++ {
			idx := (y*w + x) * 4
			if cnt > 0 && bits[idx+3] == 0 {
				bits[idx+0] = 0
				bits[idx+1] = 0
				bits[idx+2] = 0
				bits[idx+3] = 1
			}
			if y-rad >= 0 && horiz[(y-rad)*w+x] {
				cnt--
			}
			if y+rad+1 < h && horiz[(y+rad+1)*w+x] {
				cnt++
			}
		}
	}
}

// layeredSurface owns a reusable Win32 memory DC + top-down 32bpp DIBSection
// for zero-allocation UpdateLayeredWindow updates.
type layeredSurface struct {
	dc     uintptr
	bmp    uintptr
	oldBmp uintptr
	bits   []byte
	w, h   int32
}

func (s *layeredSurface) ensure(w, h int32) error {
	if s.dc != 0 && s.w == w && s.h == h {
		return nil
	}
	s.free()
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return fmt.Errorf("GetDC(0) failed")
	}
	defer procReleaseDC.Call(0, screenDC)

	dc, _, _ := procCreateCompatibleDC.Call(screenDC)
	if dc == 0 {
		return fmt.Errorf("CreateCompatibleDC failed")
	}
	var bi bitmapInfo
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.BiWidth = w
	bi.Header.BiHeight = -h
	bi.Header.BiPlanes = 1
	bi.Header.BiBitCount = 32
	bi.Header.BiCompression = biRGB

	var pvBits unsafe.Pointer
	bmp, _, _ := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bi)),
		uintptr(dibRGBColors), uintptr(unsafe.Pointer(&pvBits)), 0, 0)
	if bmp == 0 || pvBits == nil {
		procDeleteDC.Call(dc)
		return fmt.Errorf("CreateDIBSection failed")
	}
	oldBmp, _, _ := procSelectObject.Call(dc, bmp)
	s.dc = dc
	s.bmp = bmp
	s.oldBmp = oldBmp
	s.w = w
	s.h = h
	s.bits = unsafe.Slice((*byte)(pvBits), int(w)*int(h)*4)
	return nil
}

func (s *layeredSurface) present(hwnd uintptr, x, y int32, src *dib) error {
	if err := s.ensure(src.W, src.H); err != nil {
		return err
	}
	copy(s.bits, src.bits)
	return s.commit(hwnd, x, y)
}

func (s *layeredSurface) commit(hwnd uintptr, x, y int32) error {
	return s.commitAlpha(hwnd, x, y, 255)
}

func (s *layeredSurface) commitAlpha(hwnd uintptr, x, y int32, alpha byte) error {
	if s.dc == 0 {
		return nil
	}
	ptDst := point{X: x, Y: y}
	sz := size2D{CX: s.w, CY: s.h}
	ptSrc := point{X: 0, Y: 0}
	bf := blendFunction{
		BlendOp:             acSrcOver,
		BlendFlags:          0,
		SourceConstantAlpha: alpha,
		AlphaFormat:         acSrcAlpha,
	}
	ok, _, err := procUpdateLayeredWindow.Call(
		hwnd, 0,
		uintptr(unsafe.Pointer(&ptDst)),
		uintptr(unsafe.Pointer(&sz)),
		s.dc,
		uintptr(unsafe.Pointer(&ptSrc)),
		0,
		uintptr(unsafe.Pointer(&bf)),
		uintptr(ulwAlpha),
	)
	if ok == 0 {
		return fmt.Errorf("UpdateLayeredWindow failed: %w", err)
	}
	return nil
}

func (s *layeredSurface) free() {
	if s.dc != 0 {
		if s.oldBmp != 0 {
			procSelectObject.Call(s.dc, s.oldBmp)
			s.oldBmp = 0
		}
		if s.bmp != 0 {
			procDeleteObject.Call(s.bmp)
			s.bmp = 0
		}
		procDeleteDC.Call(s.dc)
		s.dc = 0
	}
	s.bits = nil
	s.w = 0
	s.h = 0
}
