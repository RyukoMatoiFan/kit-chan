//go:build windows

package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func sampleUI() *uiSnapshot {
	return &uiSnapshot{ID: "s1", CreatedAt: testNow, TargetHWND: 10, TargetPID: 20, WindowRect: rect{0, 0, 500, 500}, Elements: []uiElement{{ID: 1, IsEnabled: true, Rect: rect{10, 10, 90, 40}}}}
}

func TestUIASnapshot(t *testing.T) {
	for _, c := range []struct {
		name  string
		age   time.Duration
		hwnd  uintptr
		pid   uint32
		valid bool
	}{
		{"fresh", uiaSnapshotTTL - time.Nanosecond, 10, 20, true}, {"expired", uiaSnapshotTTL, 10, 20, false}, {"hwnd", 0, 11, 20, false}, {"pid", 0, 10, 21, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := validateSnapshot(sampleUI(), testNow.Add(c.age), c.hwnd, c.pid)
			if c.valid {
				mustOK(t, err)
			} else {
				wantError(t, err, errUIAUnavailable)
			}
		})
	}
}

func TestUIAWatchdog(t *testing.T) {
	if uiaWatchdog != 5000*time.Millisecond || maxStuckUIAWorkers != 2 {
		t.Error("expected 5s watchdog and two stuck workers")
	}
	release := make(chan struct{})
	defer close(release)
	var started atomic.Int32
	pool := uiaWorkerPool{Timeout: 40 * time.Millisecond, Hooks: uiaHooks{Query: func(context.Context, uintptr) (*uiSnapshot, error) {
		started.Add(1)
		<-release
		return sampleUI(), nil
	}}}
	for i := 1; i <= 3; i++ {
		done := make(chan error, 1)
		start := time.Now()
		go func() {
			s, err := pool.Snapshot(context.Background(), 10)
			if s != nil {
				t.Error("returned stale snapshot")
			}
			done <- err
		}()
		select {
		case err := <-done:
			wantError(t, err, errUIAUnavailable)
			if started.Load() != int32(min(i, 2)) {
				t.Fatalf("started %d workers at attempt %d", started.Load(), i)
			}
			if i <= 2 && time.Since(start) < pool.Timeout {
				t.Fatal("worker abandoned before deadline")
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("watchdog failed to return")
		}
	}
}

func TestUIAPasswordRects(t *testing.T) {
	pool := uiaWorkerPool{Timeout: time.Second, Hooks: uiaHooks{Query: func(context.Context, uintptr) (*uiSnapshot, error) {
		s := sampleUI()
		s.Elements = make([]uiElement, 60)
		for i := 0; i < 65; i++ {
			s.PasswordRects = append(s.PasswordRects, rect{1, int32(i), 2, int32(i + 1)})
		}
		return s, nil
	}}}
	s, err := pool.Snapshot(context.Background(), 10)
	mustOK(t, err)
	if s == nil || len(s.Elements) != 60 || len(s.PasswordRects) != 65 || s.PasswordRects[64].Top != 64 {
		t.Fatal("password masks truncated")
	}
}

func TestShellClassAndOverlayFilters(t *testing.T) {
	for _, cls := range []string{"Shell_TrayWnd", "Progman", "WorkerW", "NotifyIconOverflowWindow", "Windows.UI.Core.CoreWindow"} {
		if !isIgnoredShellClass(cls) {
			t.Errorf("expected shell class %q to be ignored", cls)
		}
	}
	for _, cls := range []string{"CabinetWClass", "Notepad", "Chrome_WidgetWin_1", "ApplicationFrameWindow"} {
		if isIgnoredShellClass(cls) {
			t.Errorf("expected app class %q to be allowed", cls)
		}
	}
	if !isIgnoredOverlayProcess("TextInputHost.exe") || isIgnoredOverlayProcess("explorer.exe") {
		t.Error("unexpected overlay process filter result")
	}
}
