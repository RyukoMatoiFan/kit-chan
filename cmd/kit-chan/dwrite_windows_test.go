package main

import (
	"runtime"
	"syscall"
	"testing"
	"unicode/utf8"
)

func TestDirectWriteColor(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var s layeredSurface
	if err := s.ensure(360, 64); err != nil {
		t.Fatal(err)
	}
	defer s.free()
	defer colorRenderer.Close()
	font := createFontTenths(96, 180, false, false, "Segoe UI")
	defer procDeleteObject.Call(font)
	const msg = "С Новым годом! 🎄"
	xs, h := colorRenderer.measure(font, bodyStyle, msg)
	n := utf8.RuneCountInString(msg)
	if len(xs) != n+1 || xs[n] <= xs[n-1] || h <= 0 {
		t.Fatal(xs, h)
	}
	draw := func() {
		for i := range s.bits {
			s.bits[i] = 255
		}
		if !colorRenderer.draw(s.dc, rect{0, 0, s.w, s.h}, msg, font, bodyStyle, 0, dtSingleLine) {
			t.Fatal("DirectWrite draw failed")
		}
		flushGDI.Call()
	}
	draw()
	colored := 0
	for i := 0; i < len(s.bits); i += 4 {
		b, g, r, a := s.bits[i], s.bits[i+1], s.bits[i+2], s.bits[i+3]
		if a != 255 {
			t.Fatalf("alpha %d at %d", a, i/4)
		}
		if int32(i/4)%s.w >= xs[n-1] && (r != g || g != b) {
			colored++
		}
	}
	if colored == 0 {
		t.Fatal("monochrome tree")
	}
	res := user32.NewProc("GetGuiResources")
	proc, _ := syscall.GetCurrentProcess()
	handles := func() [2]uintptr {
		g, _, _ := res.Call(uintptr(proc), 0)
		u, _, _ := res.Call(uintptr(proc), 1)
		return [2]uintptr{g, u}
	}
	before := handles()
	for i := 0; i < 200; i++ {
		draw()
	}
	after := handles()
	t.Log("emoji pixels", colored, "advance", xs[n]-xs[n-1], "GDI/USER", before, after)
	if before[0] == 0 || after[0] > before[0] || after[1] > before[1] {
		t.Fatal("GUI resource growth")
	}
}
func TestDirectWriteClusters(t *testing.T) {
	defer colorRenderer.Close()
	for _, dpi := range []int32{96, 144, 192} {
		font := createFontTenths(dpi, 110, false, false, "Segoe UI")
		defer procDeleteObject.Call(font)
		m := &gdiTranscript{fonts: [3]uintptr{font}, cache: make(map[runKey][]int32)}
		for _, emoji := range []string{"🎄", "✈️", "👩‍💻"} {
			xs, h := colorRenderer.measure(font, bodyStyle, emoji)
			n := utf8.RuneCountInString(emoji)
			if len(xs) != n+1 || xs[n] <= 0 || h <= 0 {
				t.Fatal(emoji, xs, h)
			}
			lines, _ := wrapTranscript(m, 0, emoji+emoji, bodyStyle, xs[n], 0, 0)
			if len(lines) != 2 || lines[0].text != emoji || lines[1].startRune != n {
				t.Fatal(dpi, emoji, lines)
			}
			l := transcriptLayout{lines: lines}
			for x := int32(0); x <= xs[n]; x++ {
				_, k, _ := l.hitTestText(x, 1)
				if k != 0 && k != n {
					t.Fatal(dpi, emoji, x, k, xs)
				}
			}
		}
	}
}
