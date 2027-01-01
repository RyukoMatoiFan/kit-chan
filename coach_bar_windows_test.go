package main

import (
	"runtime"
	"testing"
	"time"
)

func intersectsCoach(a, b rect) bool {
	return a.Left < b.Right && a.Right > b.Left && a.Top < b.Bottom && a.Bottom > b.Top
}
func TestPlaceCoachBar(t *testing.T) {
	m := rect{-1600, 0, 0, 900}
	for _, target := range []rect{{-1600, 20, -1540, 70}, {-80, 300, 0, 340}, {-900, 0, -710, 40}, {-880, 820, -800, 900}, {-800, 400, -650, 490}, {-1550, 20, -40, 700}, {-1150, 40, -430, 890}, {-1590, 10, -10, 718}} {
		r := placeCoachBar(target, m, size2D{420, 180})
		if r.w() != 420 || r.h() != 180 || r.Left < m.Left || r.Right > m.Right || r.Top < m.Top || r.Bottom > m.Bottom || intersectsCoach(r, target) {
			t.Fatal(target, r)
		}
	}
	if placeCoachBar(m, m, size2D{420, 180}) != (rect{}) {
		t.Fatal("no safe space")
	}
}
func TestCoachTransitions(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.appendKit("context")
	showWindow(c.hwnd, 4)
	c.busy = true
	c.appendStream("partial")
	stream := c.streamEntryID
	c.coachChanged(false, coachDone)
	if stream == 0 || c.streamEntryID != stream {
		t.Fatal("feedback interrupted stream")
	}
	c.onResult(apiResult{reply: "context"})
	if c.pendingCoachNote != "" || c.entries[len(c.entries)-1].text != T("coach.done") {
		t.Fatal("missing feedback")
	}
	var b coachBar
	defer b.freeFonts()
	defer func() {
		if b.hwnd != 0 {
			procDestroyWindow.Call(b.hwnd)
		}
	}()
	mustOK(t, b.create(coachStepInfo{StepIndex: 1, TotalSteps: 2, Hint: "Next", WindowTitle: "Window", TargetRect: rect{100, 100, 240, 150}, MonitorRect: rect{0, 0, 1366, 768}}, 96, false))
	for _, a := range []coachAction{coachDismiss, coachDone, coachDifferent, coachOpen, coachStop} {
		c.coachFeedback = ""
		c.coachChanged(true, 0)
		if isWindowVisible(c.hwnd) {
			t.Fatal("chat still visible")
		}
		if a != 0 {
			r := b.buttons[a-1]
			if r.h() < 26 {
				t.Fatal(r)
			}
			m := wmsg{Message: wmLButtonDown, LParam: uintptr(r.Left+1) | uintptr(r.Top+1)<<16}
			b.click(m)
			m.Message = wmLButtonUp
			if b.click(m) != a {
				t.Fatal("wrong button", a)
			}
		}
		c.coachChanged(false, a)
		if !isWindowVisible(c.hwnd) || c.coachHidden || c.lastKitReply() != "context" {
			t.Fatal(a)
		}
		if (c.coachFeedback != "") != (a == coachDone || a == coachDifferent) {
			t.Fatal("feedback", a)
		}
	}
}

func TestCoachButtonMetrics(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	old := i18n.Language()
	i18n.SetLanguage("ru")
	defer i18n.SetLanguage(old)
	for _, dpi := range []int32{96, 120, 144, 192} {
		for _, large := range []bool{false, true} {
			for _, warning := range []bool{false, true} {
				func() {
					var b coachBar
					defer b.freeFonts()
					info := coachStepInfo{Hint: "Далее", Warning: warning, TargetRect: rect{100, 100, 240, 150}, MonitorRect: rect{0, 0, 2560, 1440}}
					if !warning {
						info.WindowTitle = "Проводник"
					}
					mustOK(t, b.create(info, dpi, large))
					defer procDestroyWindow.Call(b.hwnd)
					bounds := getClientRect(b.hwnd)
					metrics := chatWindow{dpi: dpi, largeText: large}
					isGrid := b.buttons[2].Top > b.buttons[0].Bottom
					for i, key := range []string{"coach.done", "coach.different", "coach.open", "coach.stop"} {
						font := createFontTenths(dpi, metrics.fontTenthsPt()-8, i == 0, false, metrics.uiFontFace())
						width := metrics.measureTextW(font, T(key))
						procDeleteObject.Call(font)
						r := b.buttons[i]
						if r.Left < 0 || r.Right > bounds.Right || r.Bottom > bounds.Bottom || (!isGrid || i < 2) && r.Top != b.buttons[0].Top || isGrid && i >= 2 && r.Top <= b.buttons[0].Bottom || r.h() < metrics.px(29) || r.w() < width+metrics.px(8) || i > 0 && (!isGrid || i != 2) && b.buttons[i-1].Right >= r.Left {
							t.Fatal(dpi, large, warning, bounds, b.buttons, width)
						}
					}
				}()
			}
		}
	}
}

func TestPlaceCoachPair(t *testing.T) {
	wide := rect{0, 0, 1200, 800}
	narrow := rect{0, 0, 440, 700}
	mascotSize, barSize := size2D{120, 140}, size2D{420, 160}
	for _, tc := range []struct {
		name            string
		monitor, target rect
		side            coachTailSide
	}{
		{"center", wide, rect{550, 370, 650, 430}, tailLeft},
		{"top left", wide, rect{0, 0, 90, 40}, tailRight},
		{"top right", wide, rect{1100, 0, 1200, 40}, tailLeft},
		{"bottom left", wide, rect{0, 760, 90, 800}, tailRight},
		{"bottom right", wide, rect{1100, 760, 1200, 800}, tailLeft},
		{"left edge", wide, rect{0, 0, 500, 800}, tailRight},
		{"right edge", wide, rect{700, 0, 1200, 800}, tailLeft},
		{"wide target", wide, rect{0, 10, 1200, 640}, tailLeft},
		{"negative", rect{-1600, -900, 0, 0}, rect{-120, -510, 0, -410}, tailLeft},
		{"above", narrow, rect{0, 610, 440, 700}, tailTop},
		{"below", narrow, rect{0, 0, 440, 110}, tailBottom},
		{"staggered", rect{0, 0, 440, 500}, rect{0, 160, 440, 360}, tailBottom},
		{"solo", rect{0, 0, 440, 320}, rect{0, 0, 440, 160}, tailNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.monitor
			check := func(r rect) {
				if r.Left < m.Left || r.Top < m.Top || r.Right > m.Right || r.Bottom > m.Bottom || intersectsCoach(r, tc.target) {
					t.Fatal(r, tc)
				}
			}
			p := placeCoachPair(tc.target, m, mascotSize, barSize)
			b := p.BarRect
			check(b)
			if b.w() != barSize.CX || b.h() != barSize.CY || p.TailSide != tc.side || p.MascotPlaced != (tc.side != tailNone) {
				t.Fatal(p)
			}
			if !p.MascotPlaced {
				if b != placeCoachBar(tc.target, m, barSize) {
					t.Fatal(p)
				}
				return
			}
			a := p.MascotPos
			r := rect{a.X, a.Y, a.X + mascotSize.CX, a.Y + mascotSize.CY}
			check(r)
			if intersectsCoach(r, b) || p.TailOffset <= 0 {
				t.Fatal(p)
			}
			switch p.TailSide {
			case tailLeft:
				if r.Right+4 > b.Left {
					t.Fatal(p)
				}
			case tailRight:
				if b.Right+4 > r.Left {
					t.Fatal(p)
				}
			case tailTop:
				if r.Bottom+4 > b.Top {
					t.Fatal(p)
				}
			case tailBottom:
				if b.Bottom+4 > r.Top {
					t.Fatal(p)
				}
			}
		})
	}
}

func TestMascotGlideReturnAndDragOverride(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if cubicEaseOut(-1) != 0 || cubicEaseOut(.5) != .875 || cubicEaseOut(2) != 1 {
		t.Fatal("easing")
	}
	var saves int
	m := mascot{x: 32, y: 48, onPositionChanged: func(x, y int32) { saves++ }}
	m.flyForCoach(120, 240)
	m.flyForCoach(180, 300)
	if !m.coachAway || m.homePos != (point{32, 48}) || m.x != 180 || m.y != 300 {
		t.Fatal("lost home")
	}
	m.returnHome()
	if m.coachAway || m.x != 32 || m.y != 48 || saves != 0 {
		t.Fatal("return")
	}
	m.hidden10m = true
	m.flyForCoach(120, 240)
	if m.coachAway || m.x != 32 {
		t.Fatal("hidden")
	}
	m.hidden10m = false
	// A real, hidden HWND exercises SetTimer without depending on wall time.
	var b coachBar
	defer b.freeFonts()
	mustOK(t, b.create(coachStepInfo{MonitorRect: rect{0, 0, 1200, 800}}, 96, false))
	defer procDestroyWindow.Call(b.hwnd)
	m.hwnd = b.hwnd
	m.instantGlideFn = func() bool { return false }
	m.flyForCoach(112, 208)
	start := m.glideStart
	m.tickGlide(start.Add(150 * time.Millisecond))
	m.flyForCoach(112, 208)
	if !m.glideActive || m.glideStart != start || m.x != 102 || m.y != 188 {
		t.Fatal("midpoint or restart")
	}
	m.tickGlide(start.Add(300 * time.Millisecond))
	if m.glideActive || m.x != 112 || m.y != 208 {
		t.Fatal("landing")
	}
	m.returnHome()
	m.instantGlideFn = func() bool { return true }
	m.flyForCoach(220, 320)
	if m.glideActive || m.x != 220 || m.y != 320 || m.homePos != (point{32, 48}) || saves != 0 {
		t.Fatal("instant flight")
	}
	m.instantGlideFn = func() bool { return false }
	m.flyForCoach(310, 420)
	m.wndProc(m.hwnd, wmLButtonDown, 0, 0)
	if m.glideActive {
		t.Fatal("drag failed to cancel timer")
	}
	m.didDrag = true
	m.moveTo(50, 90)
	m.wndProc(m.hwnd, wmLButtonUp, 0, 0)
	if !m.userMovedDuringCoach || m.homePos != (point{50, 90}) || saves != 1 {
		t.Fatal("drag")
	}
	m.flyForCoach(200, 330)
	m.returnHome()
	if m.userMovedDuringCoach || m.coachAway || m.glideActive || m.x != 50 || m.y != 90 || saves != 1 {
		t.Fatal("drag override")
	}
}

func TestCoachHoverAndClose(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c := &chatWindow{}
	b := &c.playBar
	mustOK(t, b.create(coachStepInfo{MonitorRect: rect{0, 0, 1200, 800}, Fix: "Fix"}, 96, false))
	h := b.hwnd
	defer procDestroyWindow.Call(h)
	playOwners.Store(h, c)
	defer playOwners.Delete(h)
	focus := getFocus()
	if sendMsg(h, 0x21, 0, 0) != 3 || b.hovered != -1 {
		t.Fatal("activation")
	}
	for i, r := range append(b.buttons[:], b.closeBtn) {
		l := uintptr((r.Left+r.Right)/2) | uintptr((r.Top+r.Bottom)/2)<<16
		sendMsg(h, wmMouseMove, 0, l)
		if b.hovered != i || getFocus() != focus {
			t.Fatal(i, b.hovered)
		}
		if i == 5 {
			b.click(wmsg{Message: wmLButtonDown, LParam: l})
			sendMsg(h, wmMouseLeave, 0, 0)
			if b.hovered != -1 || b.click(wmsg{Message: wmLButtonUp, LParam: l}) != coachStop {
				t.Fatal("close")
			}
		}
	}
}

func TestCoachTailAlpha(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var b coachBar
	defer b.freeFonts()
	defer func() {
		if b.hwnd != 0 {
			procDestroyWindow.Call(b.hwnd)
		}
	}()
	for _, side := range []coachTailSide{tailNone, tailLeft, tailRight, tailTop, tailBottom} {
		info := coachStepInfo{StepIndex: 1, TotalSteps: 3, Hint: "Next", WindowTitle: "Window", MonitorRect: rect{0, 0, 1400, 900}, TargetRect: rect{900, 300, 1000, 400}}
		b.mascotSize = size2D{120, 140}
		switch side {
		case tailNone:
			b.mascotSize = size2D{}
		case tailRight:
			info.TargetRect = rect{0, 0, 80, 40}
		case tailTop, tailBottom:
			b.mascotSize.CX = 1200
			info.TargetRect = rect{0, 800, 1400, 900}
			if side == tailBottom {
				info.TargetRect = rect{0, 0, 1400, 70}
			}
		}
		for _, warning := range []bool{false, true} {
			info.Warning = warning
			var surface layeredSurface
			mustOK(t, b.paint(info, 96, false, &surface))
			defer surface.free()
			if b.placement.TailSide != side {
				t.Fatal(side, b.placement)
			}
			w, h := surface.w, surface.h
			alpha := func(x, y int32) byte { return surface.bits[4*(y*w+x)+3] }
			if alpha(0, 0) != 0 || alpha(w-1, 0) != 0 || alpha(0, h-1) != 0 || alpha(w-1, h-1) != 0 {
				t.Fatal("corners", side)
			}
			for y := int32(16); y < h-16; y++ {
				for x := int32(16); x < w-16; x++ {
					if alpha(x, y) != 255 {
						t.Fatal("text alpha", side, x, y)
					}
				}
			}
			off := b.placement.TailOffset
			for d := int32(3); d <= 12; d++ {
				x, y := w/2, h/2
				switch side {
				case tailLeft:
					x, y = d, off
				case tailRight:
					x, y = w-1-d, off
				case tailTop:
					x, y = off, d
				case tailBottom:
					x, y = off, h-1-d
				}
				if alpha(x, y) != 255 {
					t.Fatal("tail", side, d)
				}
			}
		}
	}
}

func TestCoachPairSession(t *testing.T) {
	c := hiddenChat(t)
	m := c.mascot
	m.hwnd = overlayWindow()
	if m.hwnd == 0 {
		t.Fatal("missing test window")
	}
	defer procDestroyWindow.Call(m.hwnd)
	defer c.closePlayBar()
	m.instantGlideFn = func() bool { return true }
	m.art = &dib{W: 80, H: 90}
	wa := monitorWorkArea(c.hwnd)
	home := point{wa.Left + 24, wa.Top + 24}
	m.moveTo(home.X, home.Y)
	for _, steps := range []int{0, 3} {
		c.coach = &CoachSession{frame: &highlightOverlay{}, State: CoachShowing, Info: coachStepInfo{Hint: "Next", StepIndex: 1, TotalSteps: steps, TargetRect: rect{wa.Left, wa.Top, wa.Left + 60, wa.Top + 50}}}
		c.renderCoach()
		pos := c.playBar.placement
		if !pos.MascotPlaced || !m.coachAway || m.homePos != home || (point{m.x, m.y}) != pos.MascotPos {
			t.Fatal(steps, pos, m.homePos)
		}
		c.advancePlay(coachStop)
		if m.coachAway || (point{m.x, m.y}) != home || c.playBar.hwnd != 0 {
			t.Fatal("session close", steps)
		}
	}
}
