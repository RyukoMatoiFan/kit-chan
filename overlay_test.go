//go:build windows

package main

import (
	"testing"
	"time"
)

func observedWindow(s *uiSnapshot) overlayHooks {
	return overlayHooks{GetForeground: func() uintptr { return s.TargetHWND }, GetWindowPID: func(uintptr) uint32 { return s.TargetPID }, GetWindowRect: func(uintptr) rect { return s.WindowRect }}
}

func TestOverlayAffinity(t *testing.T) {
	s := sampleUI()
	s.CreatedAt = time.Now()
	h := observedWindow(s)
	called := false
	h.SetDisplayAffinity = func(hwnd uintptr, mask uint32) bool { called = hwnd == 99 && mask == 0x11; return false }
	err := showHighlight(99, s, 1, h)
	if !called {
		t.Error("WDA_EXCLUDEFROMCAPTURE not requested")
	}
	wantError(t, err, errOverlayAffinityFailed)
}

func TestOverlayTarget(t *testing.T) {
	for _, name := range []string{"valid", "focus", "pid", "rect", "expired", "missing", "password", "offscreen"} {
		t.Run(name, func(t *testing.T) {
			s := sampleUI()
			h := observedWindow(s)
			id := 1
			now := testNow
			switch name {
			case "focus":
				h.GetForeground = func() uintptr { return 30 }
			case "pid":
				h.GetWindowPID = func(uintptr) uint32 { return 21 }
			case "rect":
				h.GetWindowRect = func(uintptr) rect { return rect{1, 1, 501, 501} }
			case "expired":
				now = now.Add(uiaSnapshotTTL + time.Second)
			case "missing":
				id = 2
			case "password":
				s.Elements[0].IsPassword = true
			case "offscreen":
				s.Elements[0].IsOffscreen = true
			}
			err := validateHighlightTarget(s, id, h, now)
			if name == "valid" {
				mustOK(t, err)
			} else {
				wantError(t, err, errUIAUnavailable)
			}
		})
	}
}

func TestOverlayReset(t *testing.T) {
	for _, name := range []string{"focus", "rect", "ttl", "click", "escape", "dpi"} {
		t.Run(name, func(t *testing.T) {
			s := sampleUI()
			h := observedWindow(s)
			event := overlayEvent{Elapsed: 25*time.Second - time.Nanosecond, Click: true, X: 91, Y: 20}
			if shouldClearHighlight(s, 1, h, event) {
				t.Fatal("outside click before TTL cleared highlight")
			}
			switch name {
			case "focus":
				h.GetForeground = func() uintptr { return 11 }
			case "rect":
				h.GetWindowRect = func(uintptr) rect { return rect{1, 0, 501, 500} }
			case "ttl":
				event.Elapsed = 60 * time.Second
				if shouldClearHighlight(s, 1, h, event) {
					t.Fatal("idle closed session")
				}
				return
			case "click":
				event.X = 15
			case "escape":
				event.Escape = true
			case "dpi":
				event.DPIChanged = true
			}
			if !shouldClearHighlight(s, 1, h, event) {
				t.Fatalf("did not clear on %s", name)
			}
		})
	}
}
