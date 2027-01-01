package main

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCoachTracking(t *testing.T) {
	now := time.Unix(1, 0)
	s := CoachSession{State: CoachWaitingForResult, last: now, Info: coachStepInfo{TargetRect: rect{5, 6, 12, 24}}}
	if s.nudge(now.Add(25*time.Second)) || s.nudge(now.Add(time.Minute-1)) || !s.nudge(now.Add(time.Minute)) || s.nudge(now.Add(2*time.Minute)) || s.State != CoachWaitingForResult {
		t.Fatal("idle")
	}
	s.dirty(now)
	s.dirty(now.Add(90 * time.Millisecond))
	if s.State != CoachTargetDirty || s.Info.TargetRect != (rect{}) || s.Generation != 2 || s.ready(now.Add(289*time.Millisecond)) || !s.ready(now.Add(290*time.Millisecond)) {
		t.Fatal("debounce")
	}
	hint := "Check first"
	if msg := coachHint(coachStepInfo{Hint: hint, Warning: true}); !strings.Contains(msg, hint) || !strings.Contains(msg, T("overlay.warning")) {
		t.Fatal(msg)
	}
}
func TestCoachUWP(t *testing.T) {
	s := sampleUI()
	s.Anchor = WindowAnchor{FrameHWND: 10, FramePID: 20, ContentHWND: 11, ContentPID: 33}
	s.TargetPID = 33
	s.ProcessName = "SystemSettings.exe"
	h := observedWindow(s)
	h.GetWindowPID = func(uintptr) uint32 { return 20 }
	mustOK(t, validateHighlightTarget(s, 1, h, testNow))
	if shouldClearHighlight(s, 1, h, overlayEvent{}) || validateSnapshot(s, testNow, 10, 99) == nil || validateSnapshot(s, testNow, 11, 33) == nil {
		t.Fatal("bad anchor")
	}
	for n, k := range map[int32]string{50015: "Slider", 50013: "RadioButton", 50024: "TreeItem", 50031: "SplitButton"} {
		if uiaTypes[n] != k {
			t.Fatal(k)
		}
	}
}
func TestCoachSelectors(t *testing.T) {
	for _, tc := range []struct {
		id, label, kind string
		facts, ok       pcDiagSummary
		step            int
	}{
		{"no_sound", "Громкость", "Slider", pcDiagSummary{AudioKnown: true, IsMuted: true}, pcDiagSummary{AudioKnown: true, VolumePct: 35}, 1},
		{"no_wifi", "Wi-Fi", "CheckBox", pcDiagSummary{NetworkKnown: true}, pcDiagSummary{NetworkKnown: true, WiFiConnected: true}, 1},
		{"printer_issue", "Print queue", "Button", pcDiagSummary{PrinterKnown: true, PrinterJobs: 2}, pcDiagSummary{PrinterKnown: true}, 2},
		{"low_disk", "Память", "HeaderItem", pcDiagSummary{DiskKnown: true, DiskLow: true}, pcDiagSummary{DiskKnown: true, DiskFreeGB: 100}, 1},
		{"larger_text", "Scale", "ComboBox", pcDiagSummary{DisplayDPI: 96}, pcDiagSummary{DisplayDPI: 120}, 1},
	} {
		p := newPlaybook(tc.id)
		p.branch(tc.facts)
		s := CoachSession{Selector: p.selector(tc.facts, false, false, 96)}
		if p.StepIndex != tc.step || s.verifyGoal(true) {
			t.Fatal(tc.id)
		}
		snap := sampleUI()
		snap.Elements[0].Name = tc.label
		snap.Elements[0].ControlType = tc.kind
		pool := uiaWorkerPool{Hooks: uiaHooks{Query: func(context.Context, uintptr) (*uiSnapshot, error) { return snap, nil }}}
		_, el, state, _ := resolveCoach(context.Background(), &pool, 10, s.Selector, WindowAnchor{})
		if state != CoachShowing || el.Rect != snap.Elements[0].Rect {
			t.Fatal(tc.id, state)
		}
		if _, state = resolveElements(s.Selector, []uiElement{el, el}); state != CoachAmbiguous {
			t.Fatal("guessed", tc.id)
		}
		s.presented = true
		s.Selector = p.selector(tc.ok, false, false, 96)
		if !s.verifyGoal(true) || s.State != CoachConfirming {
			t.Fatal(tc.id)
		}
	}
	if strings.Contains(newPlaybook("low_disk").info(pcDiagSummary{}).WindowTitle, "0.0 GB") {
		t.Fatal("unknown disk")
	}
	e := sampleUI().Elements[0]
	e.Name = "Pay"
	if _, state := resolveElements(selectorFor(e, false), []uiElement{e}); state != CoachBlocked {
		t.Fatal("unsafe")
	}
}
func TestCoachSendPreservesSession(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	client, _ := localModel(t, func(int) (int, string) { return 200, okReply("ok") })
	ks := &keyStore{path: filepath.Join(t.TempDir(), "fixture.dat")}
	mustOK(t, ks.save("fixture-local-test"))
	c, err := newChatWindow(&mascot{}, ks, client)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	s := &CoachSession{State: CoachWaitingForResult, frame: &highlightOverlay{}}
	c.coach = s
	c.play = newPlaybook("no_sound")
	setWindowText(c.hInput, "hello")
	c.doSend()
	if !c.busy {
		t.Fatal("send failed")
	}
	testPumpUntil(t, func() bool { return !c.busy })
	if c.coach != s || c.play.step() != "volume" || s.State != CoachWaitingForResult || s.frame.cancelled.Load() {
		t.Fatal("send cancelled coach")
	}
}
func TestCoachNarrowBar(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var b coachBar
	defer b.freeFonts()
	info := coachStepInfo{MonitorRect: rect{-420, 0, 0, 700}, Hint: "Check", Fix: T("coach.undo")}
	mustOK(t, b.create(info, 96, true))
	defer procDestroyWindow.Call(b.hwnd)
	bounds := getClientRect(b.hwnd)
	for i, r := range b.buttons {
		if r.w() <= 0 || r.Left < 0 || r.Right > bounds.Right || r.Bottom > bounds.Bottom || bounds.w() > 420 || i >= 2 && r.Top <= b.buttons[i-2].Bottom {
			t.Fatal(b.buttons, bounds)
		}
	}
}
func TestProbeTimings(t *testing.T) {
	for _, id := range []string{"no_sound", "no_wifi", "printer_issue", "low_disk", "larger_text"} {
		probeSystem(id)
		start := time.Now()
		d := probeSystem(id)
		t.Log(id, time.Since(start), d.AudioKnown || d.NetworkKnown || d.PrinterKnown || d.DiskKnown || d.DisplayDPI > 0)
	}
}
