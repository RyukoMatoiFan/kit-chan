package main

import (
	"image"
	"image/color"
	"math"
)

// screenMark represents a single user annotation made on a frozen screen:
// either a one-click target circle (IsDot == true) or a freehand marker stroke.
type screenMark struct {
	IsDot  bool
	Points []image.Point
}

const (
	markerOuter     = 8.6
	markerInner     = 4.4
	markerRadius    = 22
	markerRingOuter = 7.0
	markerRingInner = 3.6
)

func markerScale(w, h int) float64 { return math.Max(1, float64(max(w, h))/1440) }

func cloneRGBA(src *image.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		sOff := (y+b.Min.Y-src.Rect.Min.Y)*src.Stride + (b.Min.X-src.Rect.Min.X)*4
		dOff := y * dst.Stride
		copy(dst.Pix[dOff:dOff+b.Dx()*4], src.Pix[sOff:sOff+b.Dx()*4])
	}
	return dst
}

func blendRGBAPixel(dst *image.RGBA, x, y int, r, g, b uint8, alpha float64) {
	if alpha <= 0 || x < 0 || y < 0 || x >= dst.Rect.Dx() || y >= dst.Rect.Dy() {
		return
	}
	if alpha > 1 {
		alpha = 1
	}
	i := y*dst.Stride + x*4
	inv := 1.0 - alpha
	dst.Pix[i+0] = uint8(math.Round(float64(dst.Pix[i+0])*inv + float64(r)*alpha))
	dst.Pix[i+1] = uint8(math.Round(float64(dst.Pix[i+1])*inv + float64(g)*alpha))
	dst.Pix[i+2] = uint8(math.Round(float64(dst.Pix[i+2])*inv + float64(b)*alpha))
	dst.Pix[i+3] = 255
}

func segDistRGBA(px, py, ax, ay, bx, by float64) float64 {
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

func drawSegmentRGBA(dst *image.RGBA, ax, ay, bx, by, width float64, col color.RGBA, opacity float64) {
	half := width * 0.5
	pad := int(math.Ceil(half + 2))
	minX := max(0, int(math.Floor(min(ax, bx)))-pad)
	maxX := min(dst.Rect.Dx()-1, int(math.Ceil(max(ax, bx)))+pad)
	minY := max(0, int(math.Floor(min(ay, by)))-pad)
	maxY := min(dst.Rect.Dy()-1, int(math.Ceil(max(ay, by)))+pad)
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
				blendRGBAPixel(dst, px, py, col.R, col.G, col.B, cov*opacity)
			}
		}
	}
}

func drawCircleRingRGBA(dst *image.RGBA, cx, cy, rad, strokeW float64, col color.RGBA, opacity float64) {
	half := strokeW * 0.5
	pad := int(math.Ceil(rad + half + 2))
	minX := max(0, int(math.Floor(cx))-pad)
	maxX := min(dst.Rect.Dx()-1, int(math.Ceil(cx))+pad)
	minY := max(0, int(math.Floor(cy))-pad)
	maxY := min(dst.Rect.Dy()-1, int(math.Ceil(cy))+pad)
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d := math.Abs(math.Hypot(fx-cx, fy-cy)-rad) - half
			cov := 0.5 - d
			if cov > 0 {
				if cov > 1 {
					cov = 1
				}
				blendRGBAPixel(dst, px, py, col.R, col.G, col.B, cov*opacity)
			}
		}
	}
}

func fillDiscRGBA(dst *image.RGBA, cx, cy, rad float64, col color.RGBA, opacity float64) {
	pad := int(math.Ceil(rad + 2))
	minX := max(0, int(math.Floor(cx))-pad)
	maxX := min(dst.Rect.Dx()-1, int(math.Ceil(cx))+pad)
	minY := max(0, int(math.Floor(cy))-pad)
	maxY := min(dst.Rect.Dy()-1, int(math.Ceil(cy))+pad)
	for py := minY; py <= maxY; py++ {
		fy := float64(py) + 0.5
		for px := minX; px <= maxX; px++ {
			fx := float64(px) + 0.5
			d := math.Hypot(fx-cx, fy-cy) - rad
			cov := 0.5 - d
			if cov > 0 {
				if cov > 1 {
					cov = 1
				}
				blendRGBAPixel(dst, px, py, col.R, col.G, col.B, cov*opacity)
			}
		}
	}
}

func drawScreenMarkRGBA(dst *image.RGBA, m screenMark, scale float64) {
	if dst == nil || len(m.Points) == 0 {
		return
	}
	white := color.RGBA{255, 255, 255, 255}
	coral := color.RGBA{229, 57, 53, 255}
	if m.IsDot || len(m.Points) == 1 {
		p := m.Points[0]
		cx, cy := float64(p.X), float64(p.Y)
		fillDiscRGBA(dst, cx, cy, markerRadius*scale, coral, 0.16)
		drawCircleRingRGBA(dst, cx, cy, markerRadius*scale, markerRingOuter*scale, white, 0.92)
		drawCircleRingRGBA(dst, cx, cy, markerRadius*scale, markerRingInner*scale, coral, 1.0)
		fillDiscRGBA(dst, cx, cy, 4.2*scale, white, 0.95)
		fillDiscRGBA(dst, cx, cy, 2.8*scale, coral, 1.0)
		return
	}
	// Pass 1: seamless white halo under the whole stroke so it reads on dark & light UIs.
	for i := 1; i < len(m.Points); i++ {
		a, b := m.Points[i-1], m.Points[i]
		drawSegmentRGBA(dst, float64(a.X), float64(a.Y), float64(b.X), float64(b.Y), markerOuter*scale, white, 0.90)
	}
	// Pass 2: crisp coral-red marker core on top.
	for i := 1; i < len(m.Points); i++ {
		a, b := m.Points[i-1], m.Points[i]
		drawSegmentRGBA(dst, float64(a.X), float64(a.Y), float64(b.X), float64(b.Y), markerInner*scale, coral, 1.0)
	}
}

func marksBoundingBox(marks []screenMark, bounds image.Rectangle, dotPad int) image.Rectangle {
	var out image.Rectangle
	for _, m := range marks {
		for _, p := range m.Points {
			pad := 8
			if m.IsDot || len(m.Points) == 1 {
				pad = dotPad
			}
			r := image.Rect(p.X-pad, p.Y-pad, p.X+pad, p.Y+pad)
			if out.Empty() {
				out = r
			} else {
				out = out.Union(r)
			}
		}
	}
	return out.Intersect(bounds)
}

func upscaleBilinearRGBA(src *image.RGBA, crop image.Rectangle, dstW, dstH int) *image.RGBA {
	out := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	sw, sh := crop.Dx(), crop.Dy()
	if sw <= 0 || sh <= 0 || dstW <= 0 || dstH <= 0 {
		return out
	}
	for dy := 0; dy < dstH; dy++ {
		sy := float64(crop.Min.Y) + (float64(dy)+0.5)*float64(sh)/float64(dstH) - 0.5
		y0 := int(math.Floor(sy))
		fy := sy - float64(y0)
		y1 := min(crop.Max.Y-1, max(crop.Min.Y, y0+1))
		y0 = min(crop.Max.Y-1, max(crop.Min.Y, y0))
		for dx := 0; dx < dstW; dx++ {
			sx := float64(crop.Min.X) + (float64(dx)+0.5)*float64(sw)/float64(dstW) - 0.5
			x0 := int(math.Floor(sx))
			fx := sx - float64(x0)
			x1 := min(crop.Max.X-1, max(crop.Min.X, x0+1))
			x0 = min(crop.Max.X-1, max(crop.Min.X, x0))
			i00 := y0*src.Stride + x0*4
			i10 := y0*src.Stride + x1*4
			i01 := y1*src.Stride + x0*4
			i11 := y1*src.Stride + x1*4
			w00 := (1 - fx) * (1 - fy)
			w10 := fx * (1 - fy)
			w01 := (1 - fx) * fy
			w11 := fx * fy
			di := dy*out.Stride + dx*4
			for c := 0; c < 3; c++ {
				v := float64(src.Pix[i00+c])*w00 + float64(src.Pix[i10+c])*w10 + float64(src.Pix[i01+c])*w01 + float64(src.Pix[i11+c])*w11
				out.Pix[di+c] = uint8(math.Round(v))
			}
			out.Pix[di+3] = 255
		}
	}
	return out
}

func fillSolidRectRGBA(dst *image.RGBA, r image.Rectangle, col color.RGBA) {
	r = r.Intersect(dst.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := y*dst.Stride + x*4
			dst.Pix[i+0] = col.R
			dst.Pix[i+1] = col.G
			dst.Pix[i+2] = col.B
			dst.Pix[i+3] = 255
		}
	}
}

// composeAnnotatedFrame returns a new RGBA frame with user marks painted on top.
// When the marked detail is small relative to the screen, it automatically adds a
// crisp 2x zoomed inset in the corner farthest from the mark so tiny UI elements
// remain legible after JPEG compression.
func composeAnnotatedFrame(src *image.RGBA, marks []screenMark) (*image.RGBA, bool) {
	out := cloneRGBA(src)
	if out == nil || len(marks) == 0 {
		return out, false
	}
	w, h := out.Rect.Dx(), out.Rect.Dy()
	scale := markerScale(w, h)
	for _, m := range marks {
		drawScreenMarkRGBA(out, m, scale)
	}

	mb := marksBoundingBox(marks, out.Bounds(), int(math.Round(28*scale)))
	if w >= 640 && h >= 400 && !mb.Empty() && mb.Dx()*100 < w*34 && mb.Dy()*100 < h*34 {
		pad := max(int(math.Round(48*scale)), max(mb.Dx(), mb.Dy())/2)
		crop := image.Rect(mb.Min.X-pad, mb.Min.Y-pad, mb.Max.X+pad, mb.Max.Y+pad).Intersect(out.Bounds())
		// Ensure reasonable minimum crop dimensions for context.
		minW, minH := min(w/3, int(math.Round(160*scale))), min(h/3, int(math.Round(120*scale)))
		if crop.Dx() < minW {
			cx := (crop.Min.X + crop.Max.X) / 2
			crop.Min.X = max(0, cx-minW/2)
			crop.Max.X = min(w, crop.Min.X+minW)
		}
		if crop.Dy() < minH {
			cy := (crop.Min.Y + crop.Max.Y) / 2
			crop.Min.Y = max(0, cy-minH/2)
			crop.Max.Y = min(h, crop.Min.Y+minH)
		}
		maxInsetW := min(w*36/100, int(math.Round(560*scale)))
		maxInsetH := min(h*36/100, int(math.Round(420*scale)))
		zoom := 2.0
		if float64(crop.Dx())*zoom > float64(maxInsetW) {
			zoom = float64(maxInsetW) / float64(crop.Dx())
		}
		if float64(crop.Dy())*zoom > float64(maxInsetH) {
			zoom = min(zoom, float64(maxInsetH)/float64(crop.Dy()))
		}
		if zoom >= 1.25 {
			iw := max(1, int(math.Round(float64(crop.Dx())*zoom)))
			ih := max(1, int(math.Round(float64(crop.Dy())*zoom)))
			inset := upscaleBilinearRGBA(out, crop, iw, ih)
			margin := int(math.Round(18 * scale))
			mcx, mcy := float64(mb.Min.X+mb.Max.X)*0.5, float64(mb.Min.Y+mb.Max.Y)*0.5
			corners := []image.Point{
				{margin, margin},
				{w - margin - iw, margin},
				{margin, h - margin - ih},
				{w - margin - iw, h - margin - ih},
			}
			bestPos := corners[0]
			bestDist := -1.0
			for _, pos := range corners {
				r := image.Rect(pos.X, pos.Y, pos.X+iw, pos.Y+ih)
				if !r.Intersect(mb).Empty() {
					continue
				}
				ccx, ccy := float64(pos.X)+float64(iw)*0.5, float64(pos.Y)+float64(ih)*0.5
				d := math.Hypot(ccx-mcx, ccy-mcy)
				if d > bestDist {
					bestDist = d
					bestPos = pos
				}
			}
			if bestDist >= 0 {
				borderOuter := max(3, int(math.Round(4*scale)))
				borderInner := max(2, int(math.Round(2.5*scale)))
				outer := image.Rect(bestPos.X-borderOuter-borderInner, bestPos.Y-borderOuter-borderInner, bestPos.X+iw+borderOuter+borderInner, bestPos.Y+ih+borderOuter+borderInner)
				inner := image.Rect(bestPos.X-borderInner, bestPos.Y-borderInner, bestPos.X+iw+borderInner, bestPos.Y+ih+borderInner)
				fillSolidRectRGBA(out, outer, color.RGBA{255, 255, 255, 255})
				fillSolidRectRGBA(out, inner, color.RGBA{229, 57, 53, 255})
				for y := 0; y < ih; y++ {
					dy := bestPos.Y + y
					if dy < 0 || dy >= h {
						continue
					}
					for x := 0; x < iw; x++ {
						dx := bestPos.X + x
						if dx < 0 || dx >= w {
							continue
						}
						si := y*inset.Stride + x*4
						di := dy*out.Stride + dx*4
						copy(out.Pix[di:di+4], inset.Pix[si:si+4])
					}
				}
			}
		}
	}
	return out, true
}
