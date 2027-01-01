//go:build windows

package main

import "testing"

func TestFillRoundRectCrisp1pxHairline(t *testing.T) {
	bg := aaColor{255, 253, 249}
	fill := aaColor{255, 255, 255}
	border := aaColor{220, 229, 241}

	cv := newAACanvas(40, 20, bg)
	cv.fillRoundRect(0, 0, 40, 20, 6, fill, true, 1.0, border)

	pixelAt := func(x, y int) aaColor {
		i := (y*cv.w + x) * 4
		return aaColor{r: cv.bits[i+2], g: cv.bits[i+1], b: cv.bits[i+0]}
	}

	// Straight top/bottom/left/right edges must be an exact 1px border with 0 bleed into row 1.
	for _, pt := range [][2]int{{20, 0}, {20, 19}, {0, 10}, {39, 10}} {
		if got := pixelAt(pt[0], pt[1]); got != border {
			t.Fatalf("edge (%d,%d) = %+v, want exact border %+v", pt[0], pt[1], got, border)
		}
	}
	for _, pt := range [][2]int{{20, 1}, {20, 18}, {1, 10}, {38, 10}} {
		if got := pixelAt(pt[0], pt[1]); got != fill {
			t.Fatalf("inner (%d,%d) = %+v, want pure fill %+v (no 2px blur)", pt[0], pt[1], got, fill)
		}
	}
	// Outer corner (0,0) must stay background.
	if got := pixelAt(0, 0); got != bg {
		t.Fatalf("corner (0,0) = %+v, want background %+v", got, bg)
	}
}

func TestActionArrowAndChoicePCPalette(t *testing.T) {
	bg := aaColor{232, 241, 254}
	cv := newAACanvas(20, 20, bg)
	cv.drawVectorIcon(icoActionArrow, 10, 10, 14, colorFromRef(kitClr))
	changed := 0
	for i := 0; i < len(cv.bits); i += 4 {
		if cv.bits[i+2] != bg.r || cv.bits[i+1] != bg.g || cv.bits[i+0] != bg.b {
			changed++
		}
	}
	if changed < 12 {
		t.Fatalf("icoActionArrow drew too few pixels: %d", changed)
	}

	// Verify choicePC uses the unified ocean-blue palette (no mint-green).
	pc := choiceColors[choicePC]
	for name, ref := range map[string]uint32{"fill": pc.fill, "hover": pc.hover, "border": pc.border, "text": pc.text} {
		c := colorFromRef(ref)
		if !(c.b > c.g && c.g >= c.r) {
			t.Fatalf("choicePC.%s = rgb(%d,%d,%d) is not in the ocean-blue family", name, c.r, c.g, c.b)
		}
	}

	// Verify choicePC reserves horizontal space for the leading action arrow.
	m := fixedTranscript(8)
	l := transcriptLayout{width: 360, dpi: 96}
	l.add(m, eKit, "Готово", "", "", "",
		replyChoice{Label: "Открыть Загрузки", Action: "open_folder:downloads"},
		replyChoice{Label: "Открыть Загрузки"},
	)
	if len(l.bubbles) != 1 || len(l.bubbles[0].choiceRects) != 2 {
		t.Fatalf("unexpected bubbles/choices: %+v", l.bubbles)
	}
	pcRect := l.bubbles[0].choiceRects[0]
	txtRect := l.bubbles[0].choiceRects[1]
	if pcRect.w() <= txtRect.w() {
		t.Fatalf("choicePC width %d must exceed plain text choice width %d for icon slot", pcRect.w(), txtRect.w())
	}
}
