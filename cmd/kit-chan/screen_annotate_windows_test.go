package main

import (
	"image"
	"testing"
)

func TestPointOverlayButtonMapping(t *testing.T) {
	for i, tc := range []struct {
		name                 string
		id                   pointOverlayBtnID
		closed, full, cancel bool
		marks                int
	}{
		{"clear", pointBtnClear, false, false, false, 0},
		{"full", pointBtnFull, true, true, false, 0},
		{"done", pointBtnDone, true, false, false, 1},
		{"cancel", pointBtnCancel, true, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &screenPointOverlay{marks: []screenMark{{IsDot: true}}, dpi: 96, mr: rect{0, 0, 1440, 900}}
			o.layoutBar()
			b := o.btns[i]
			id := o.hitButton((b.Left+b.Right)/2, (b.Top+b.Bottom)/2)
			if int(tc.id) != i || id != tc.id || o.hitButton(-1, -1) != pointBtnNone {
				t.Fatalf("index %d hit %d want %d", i, id, tc.id)
			}
			o.barRect = rect{}
			called := false
			o.onDone = func(_ *image.RGBA, m []screenMark, full, cancel bool) {
				called = true
				if full != tc.full || cancel != tc.cancel || len(m) != tc.marks {
					t.Errorf("full=%t cancel=%t marks=%d", full, cancel, len(m))
				}
			}
			o.handleButton(id)
			if o.closed != tc.closed || called != tc.closed || !called && len(o.marks) != 0 {
				t.Fatal("incorrect action")
			}
		})
	}
}

func TestPointOverlayMarkerAndUndo(t *testing.T) {
	for _, w := range []int{800, 2880} {
		src := image.NewRGBA(image.Rect(0, 0, w, 160))
		o := &screenPointOverlay{srcRGBA: src, dpi: 144, layerBGRA: make([]byte, len(src.Pix)), dimmedBGRA: make([]byte, len(src.Pix))}
		o.marks = []screenMark{{IsDot: true, Points: []image.Point{{80, 80}}}, {Points: []image.Point{{200, 80}, {300, 80}}}}
		o.rebuildSurface()
		for _, m := range o.marks {
			drawScreenMarkRGBA(src, m, markerScale(w, 160))
		}
		for i := 0; i < len(src.Pix); i += 4 {
			if src.Pix[i] != o.layerBGRA[i+2] || src.Pix[i+1] != o.layerBGRA[i+1] || src.Pix[i+2] != o.layerBGRA[i] {
				t.Fatalf("width=%d pixel=%d preview=%v final=%v", w, i/4, o.layerBGRA[i:i+4], src.Pix[i:i+4])
			}
		}
		o.undoMark()
		if len(o.marks) != 1 || !o.marks[0].IsDot || o.layerBGRA[(80*w+250)*4+2] != 0 {
			t.Fatal("last stroke not removed")
		}
		o.undoMark()
		o.undoMark()
		if len(o.marks) != 0 || o.closed {
			t.Fatal("empty undo must keep overlay open")
		}
	}
}

func TestPointCaptureLifecycle(t *testing.T) {
	c := &chatWindow{capturing: true, captureGen: 1, captureOverlay: &screenPointOverlay{}}
	o := c.captureOverlay
	if !c.occupied() {
		t.Fatal("capture must block restart")
	}
	c.cancelCapture(false)
	if c.captureGen == 1 || c.capturing || !o.closed || c.captureOverlay != nil {
		t.Fatal("capture was not invalidated")
	}
}

func TestPointBarCache(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1440, 180))
	o := &screenPointOverlay{srcRGBA: src, dpi: 96, mr: rect{0, 0, 1440, 180}, hovered: pointBtnNone, pressed: pointBtnNone, layerBGRA: make([]byte, len(src.Pix)), dimmedBGRA: make([]byte, len(src.Pix))}
	o.initFonts()
	defer o.freeFonts()
	o.layoutBar()
	o.paintBarIntoLayer()
	check := func(changed bool) {
		t.Helper()
		prev := &o.barPixels[0]
		o.paintBarIntoLayer()
		if (&o.barPixels[0] != prev) != changed {
			t.Fatalf("expected cache change=%t", changed)
		}
	}
	check(false)
	o.hovered = pointBtnClear
	check(true)
	o.pressed = pointBtnClear
	check(true)
	o.marks = []screenMark{{IsDot: true}}
	check(true)
	o.marks = append(o.marks, screenMark{})
	check(false)
	o.dpi = 120
	o.layoutBar()
	check(true)
}
