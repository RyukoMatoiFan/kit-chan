package main

import (
	"runtime"
	"testing"
	"time"
)

func TestCoachSoak(t *testing.T) {
	c := hiddenChat(t)
	t.Cleanup(c.closePlayBar)
	resources := user32.NewProc("GetGuiResources")
	sample := func() [3]int {
		runtime.GC()
		time.Sleep(80 * time.Millisecond)
		testPumpUntil(t, func() bool { return true })
		g, _, _ := resources.Call(^uintptr(0), 0)
		u, _, _ := resources.Call(^uintptr(0), 1)
		if g == 0 || u == 0 {
			t.Fatal("GetGuiResources unavailable")
		}
		return [3]int{int(g), int(u), runtime.NumGoroutine()}
	}
	// Exercise real layered windows outside the virtual desktop.
	info := coachStepInfo{Hint: "Test", MonitorRect: rect{-30000, -30000, -28720, -29280}, TargetRect: rect{-29900, -29900, -29800, -29860}}
	cycle := func() {
		o := &highlightOverlay{owner: c.hwnd}
		c.beginCoach(o)
		if c.coach == nil || len(c.coach.hooks) != 4 {
			t.Fatal("coach initialization")
		}
		mustOK(t, c.playBar.create(info, 96, false))
		if !o.paint(info, 96, true) {
			t.Fatal("overlay")
		}
		bar, frame := c.playBar.hwnd, o.hwnd.Load()
		if !isWindow(bar) || !isWindow(frame) {
			t.Fatal("missing windows")
		}
		c.closePlayBar()
		if c.coach != nil || isWindow(bar) || isWindow(frame) {
			t.Fatal("coach windows survived close")
		}
	}
	cycle()
	before := sample()
	for i := 0; i < 200; i++ {
		cycle()
	}
	after := sample()
	t.Logf("200 cycles before=%v after=%v delta GDI=%d USER=%d goroutines=%d", before, after, after[0]-before[0], after[1]-before[1], after[2]-before[2])
	for i, limit := range []int{2, 2, 1} {
		if after[i]-before[i] > limit {
			t.Errorf("resource %d grew by more than %d", i, limit)
		}
	}
}
