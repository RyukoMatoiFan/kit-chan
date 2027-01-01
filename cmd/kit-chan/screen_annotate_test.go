package main

import (
	"context"
	"image"
	"image/color"
	"net/http"
	"strings"
	"testing"
)

func testBlankRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fillSolidRectRGBA(img, img.Bounds(), c)
	return img
}

func hasCoralPixel(img *image.RGBA, area image.Rectangle) bool {
	area = area.Intersect(img.Bounds())
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			i := y*img.Stride + x*4
			if img.Pix[i+0] > 190 && img.Pix[i+1] < 95 && img.Pix[i+2] < 95 {
				return true
			}
		}
	}
	return false
}

func TestComposeAnnotatedFrameEmpty(t *testing.T) {
	src := testBlankRGBA(800, 600, color.RGBA{220, 230, 240, 255})
	out, annotated := composeAnnotatedFrame(src, nil)
	if annotated {
		t.Fatal("expected annotated=false when marks are empty")
	}
	if out == src {
		t.Fatal("expected cloned RGBA, not aliased source")
	}
	if hasCoralPixel(out, out.Bounds()) {
		t.Fatal("unexpected coral pixels on empty annotation")
	}
}

func TestComposeAnnotatedFrameDotAndAutoZoomInset(t *testing.T) {
	src := testBlankRGBA(1280, 720, color.RGBA{235, 240, 246, 255})
	// Paint a tiny distinct blue square near top-left where the user clicks.
	fillSolidRectRGBA(src, image.Rect(180, 140, 210, 170), color.RGBA{40, 110, 220, 255})

	out, annotated := composeAnnotatedFrame(src, []screenMark{
		{IsDot: true, Points: []image.Point{{X: 195, Y: 155}}},
	})
	if !annotated {
		t.Fatal("expected annotated=true for dot mark")
	}
	if !hasCoralPixel(out, image.Rect(150, 110, 240, 200)) {
		t.Fatal("expected coral target circle around clicked point")
	}
	// Mark is near top-left -> farthest corner is bottom-right, so zoomed inset border must appear there.
	if !hasCoralPixel(out, image.Rect(900, 420, 1280, 720)) {
		t.Fatal("expected auto-zoom inset with coral border in farthest bottom-right corner")
	}
	// Source image must remain untouched.
	if hasCoralPixel(src, src.Bounds()) {
		t.Fatal("composeAnnotatedFrame must not mutate source RGBA")
	}
}

func TestComposeAnnotatedFrameLargeStrokeSkipsZoomInset(t *testing.T) {
	src := testBlankRGBA(1000, 600, color.RGBA{240, 240, 240, 255})
	// Large freehand circle spanning >50% of screen -> no redundant zoom inset in corners.
	pts := []image.Point{{180, 120}, {760, 120}, {760, 460}, {180, 460}, {180, 120}}
	out, annotated := composeAnnotatedFrame(src, []screenMark{{IsDot: false, Points: pts}})
	if !annotated {
		t.Fatal("expected annotated=true for freehand stroke")
	}
	if !hasCoralPixel(out, image.Rect(400, 110, 500, 130)) {
		t.Fatal("expected coral pixels along freehand stroke")
	}
	// Extreme bottom-right corner outside the stroke should stay clean (no inset frame).
	if hasCoralPixel(out, image.Rect(940, 540, 1000, 600)) {
		t.Fatal("large stroke should not trigger redundant corner inset")
	}
}

func TestAgentAnnotatedScreenAddsModelHintAndKeepsTainted(t *testing.T) {
	var seenPrompt string
	c, _ := localModel(t, func(int) (int, string) {
		return 200, okReply("Это кнопка настроек.")
	})
	origTransport := c.hc.Transport
	_ = origTransport
	// Inspect actual user message via runner with localModel hook.
	var captured []string
	c2, _ := localModel(t, func(int) (int, string) {
		return 200, okReply("Это кнопка настроек.")
	})
	r := agentRunner{
		Client: c2,
		search: offlineSearch(t, func(http.ResponseWriter, *http.Request) {
			t.Error("tainted annotated screen must block raw web_search")
		}),
	}
	req := evalRequest("Что это?")
	req.ScreenJPEG = []byte("fake-jpeg")
	req.ScreenAnnotated = true
	out, err := r.Run(context.Background(), req)
	mustOK(t, err)
	for _, m := range out.UpdatedHistory {
		if m.Role == "user" {
			captured = append(captured, m.Content)
		}
	}
	seenPrompt = strings.Join(captured, "\n")
	if !strings.Contains(seenPrompt, T("prompt.annotated_screen")) {
		t.Fatalf("expected annotated screen hint in model history, got %q", seenPrompt)
	}
}
