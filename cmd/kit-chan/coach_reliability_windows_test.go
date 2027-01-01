package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func coachFixture(t *testing.T, id string, large bool) *chatWindow {
	t.Helper()
	old := shellOpenSettings
	t.Cleanup(func() { shellOpenSettings = old })
	shellOpenSettings = func(uintptr, string) error { return nil }
	return &chatWindow{largeText: large, play: newPlaybook(id), coach: &CoachSession{State: CoachPreparing, frame: &highlightOverlay{}, startLarge: large}}
}

func TestCoachNoSoundInitiallyUnmuted(t *testing.T) {
	c := coachFixture(t, "no_sound", false)
	d := pcDiagSummary{AudioKnown: true, VolumePct: 45}
	c.updateCoachFacts(d)
	s := c.coach
	if s.State != CoachWaitingForWindow || c.play.step() != "output" || s.Info.Hint != T("play.sound_on") {
		t.Fatal(s.State, s.Info)
	}
	s.presented = true
	c.updateCoachFacts(pcDiagSummary{})
	c.updateCoachFacts(d)
	if s.State == CoachConfirming {
		t.Fatal("failed probe counted as mute")
	}
	d.IsMuted = true
	c.updateCoachFacts(d)
	d.IsMuted = false
	c.updateCoachFacts(d)
	c.updateCoachFacts(d)
	if s.State != CoachConfirming || !s.due.IsZero() || !s.windowDeadline.IsZero() {
		t.Fatal(s.State)
	}
}

func TestCoachWifiEthernetOnly(t *testing.T) {
	c := coachFixture(t, "no_wifi", false)
	d := pcDiagSummary{WiFiKnown: true, WiFiAvailable: true, NetworkKnown: true, NetworkUp: true, InternetUp: true}
	c.updateCoachFacts(d)
	if c.coach.Selector.GoalProbe() || c.play.step() != "wifi" {
		t.Fatal("Ethernet counted as Wi-Fi")
	}
	c.coach.presented = true
	d.WiFiConnected = true
	d.InternetUp = false
	c.updateCoachFacts(d)
	if c.coach.State != CoachConfirming {
		t.Fatal(c.coach.State)
	}
}

func TestCoachLargeTextDefault(t *testing.T) {
	for _, large := range []bool{true, false} {
		c := coachFixture(t, "larger_text", large)
		d := pcDiagSummary{DisplayDPI: 120}
		c.updateCoachFacts(d)
		s := c.coach
		s.presented = true
		c.updateCoachFacts(d)
		if s.Selector.GoalProbe() || s.State != CoachWaitingForWindow {
			t.Fatal("unchanged", large, s.State)
		}
		if large {
			d.DisplayDPI = 144
		} else {
			c.largeText = true
		}
		c.updateCoachFacts(d)
		if s.startDPI != 120 || s.State != CoachConfirming {
			t.Fatal(large, s.State)
		}
	}
}

func TestCoachDiskReachability(t *testing.T) {
	for _, d := range []pcDiagSummary{{}, {DiskKnown: true, DiskLow: true}, {DiskKnown: true, DiskFreeGB: 80}} {
		c := coachFixture(t, "low_disk", false)
		var uri string
		shellOpenSettings = func(_ uintptr, v string) error { uri = v; return nil }
		c.updateCoachFacts(d)
		if uri != "ms-settings:storagesense" || c.play.step() != "space" || !c.coach.opened {
			t.Fatal(uri, c.play.step())
		}
		c.play.transition(coachDone)
		if c.play.step() != "downloads" {
			t.Fatal(c.play.step())
		}
	}
}

func TestCoachSettingsOpenFailure(t *testing.T) {
	c := coachFixture(t, "no_sound", false)
	calls := 0
	shellOpenSettings = func(uintptr, string) error { calls++; return errors.New("shell failed") }
	c.updateCoachFacts(pcDiagSummary{})
	s := c.coach
	s.presented = true
	c.updateCoachFacts(pcDiagSummary{AudioKnown: true, IsMuted: true})
	if calls != 1 || s.opened || s.State != CoachTextFallback || !s.due.IsZero() || s.fallbackKey != "coach.open_failed" {
		t.Fatal(calls, s.State)
	}
	shellOpenSettings = func(uintptr, string) error { return nil }
	c.openCoachWindow()
	deadline := s.windowDeadline
	if !s.opened || deadline.IsZero() || s.expireWindow(deadline.Add(-time.Millisecond)) || !s.expireWindow(deadline) || s.State != CoachTextFallback || s.expireWindow(deadline) {
		t.Fatal(s.State)
	}
}

func TestCoachHighlightAcknowledgement(t *testing.T) {
	for _, result := range []error{nil, errUIAUnavailable, noOCRLanguages, errDangerousControl} {
		o := &highlightOverlay{first: make(chan error, 1)}
		done := make(chan chatMessage, 1)
		go func() {
			msg, err := o.highlightResult(context.Background(), chatMessage{}, time.Second)
			if err != result && !(result == errUIAUnavailable && err == nil) {
				t.Errorf("got %v want %v", err, result)
			}
			done <- msg
		}()
		select {
		case <-done:
			t.Fatal("answered before paint")
		case <-time.After(5 * time.Millisecond):
		}
		o.acknowledge(result)
		o.acknowledge(errors.New("late"))
		msg := <-done
		if strings.Contains(msg.Content, "Highlighted for the user.") != (result == nil) || result == errUIAUnavailable && !strings.Contains(msg.Content, "text instructions") {
			t.Fatal(result, msg.Content)
		}
	}
	for _, cancelled := range []bool{false, true} {
		o := &highlightOverlay{first: make(chan error, 1)}
		ctx, cancel := context.WithCancel(context.Background())
		if cancelled {
			cancel()
		}
		msg, err := o.highlightResult(ctx, chatMessage{}, time.Millisecond)
		cancel()
		if !o.cancelled.Load() || strings.Contains(msg.Content, "Highlighted") || errors.Is(err, context.Canceled) != cancelled {
			t.Fatal(msg, err)
		}
	}
}

func TestFocusClosedWindow(t *testing.T) {
	p := uiaWorkerPool{Hooks: uiaHooks{Window: func(uintptr) (openWindowCandidate, bool) { return openWindowCandidate{}, false }}}
	if err := p.focusWindow(42, 123); err != errWindowGone {
		t.Fatal(err)
	}
	p.Hooks.Window = func(uintptr) (openWindowCandidate, bool) { return openWindowCandidate{pid: 124}, true }
	if err := p.focusWindow(42, 123); err != errWindowGone {
		t.Fatal(err)
	}
}

func TestHighlightUnverifiedNeutralError(t *testing.T) {
	ctx := context.WithValue(context.Background(), navigationKey{}, &turnNavigation{tainted: true})
	call := safetyCall(t, "highlight_ui_element", map[string]any{"snapshot_id": "s1", "element_id": 1})
	for name, want := range map[string]error{"Local options": errHighlightUnverified, "Pay": errDangerousControl} {
		s := sampleUI()
		s.CreatedAt = time.Now()
		s.Elements[0].Name = name
		u := uiTools{snapshotID: s.ID, pool: &uiaWorkerPool{last: s}}
		msg, err := u.Execute(ctx, call)
		if err != want {
			t.Fatal(name, err)
		}
		if want == errHighlightUnverified && toolResult(call, msg, err).Content != T("coach.unverified") {
			t.Fatal("wrong message")
		}
	}
}

func TestRevalidateTolerance(t *testing.T) {
	for _, dpi := range []int32{96, 144, 192} {
		for _, runtimeID := range []string{"", "fixed"} {
			s := sampleUI()
			s.CreatedAt = time.Now().Add(-time.Minute)
			s.dpi = dpi
			el := &s.Elements[0]
			el.RuntimeID, el.AutomationId, el.Name, el.ControlType = runtimeID, "volume", "Sound   On", "Button"
			delta := dpi * 4 / 96
			pool := uiaWorkerPool{Hooks: uiaHooks{Query: func(context.Context, uintptr) (*uiSnapshot, error) {
				fresh := *s
				b := *el
				b.ID = 2
				b.Name = " sound ON "
				b.Rect.Left += delta
				fresh.Elements = []uiElement{b}
				return &fresh, nil
			}}}
			mustOK(t, pool.revalidate(context.Background(), s, 1))
			delta++
			if pool.revalidate(context.Background(), s, 1) == nil {
				t.Fatal("excess drift", dpi)
			}
		}
	}
}

func TestCoachDynamicControl(t *testing.T) {
	el := sampleUI().Elements[0]
	el.Name, el.RuntimeID, el.ControlType = "Sound off", "audio", "Button"
	sel := selectorFor(el, false)
	el.Name = "Sound on"
	if _, state := resolveElements(sel, []uiElement{el}); state != CoachTargetLost {
		t.Fatal("unrecognized rename", state)
	}
	sel.NameAny = append(sel.NameAny, "Sound on")
	if _, state := resolveElements(sel, []uiElement{el}); state != CoachShowing {
		t.Fatal(state)
	}
	el.Name = "Pay"
	if _, state := resolveElements(sel, []uiElement{el}); state != CoachBlocked {
		t.Fatal(state)
	}
}

func TestCoachContentBudget(t *testing.T) {
	s := sampleUI()
	s.CreatedAt = time.Now()
	tab := s.Elements[0]
	tab.ControlType = "TabItem"
	tab.Name = "Tab"
	s.Elements = nil
	for i := 0; i < maxUIElements; i++ {
		s.Elements = append(s.Elements, tab)
	}
	s.Elements = append(s.Elements, uiElement{Name: "Output", ControlType: "Button", IsEnabled: true, Rect: rect{220, 130, 320, 158}})
	prioritizeContent(s)
	u := uiTools{pool: &uiaWorkerPool{Hooks: uiaHooks{Target: func() (uintptr, bool) { return 10, false }, Query: func(context.Context, uintptr) (*uiSnapshot, error) { return s, nil }}}}
	msg, err := u.Execute(context.Background(), safetyCall(t, "inspect_active_window", map[string]any{}))
	mustOK(t, err)
	var data struct {
		Matched   int
		Truncated bool
		Elements  []struct {
			Name string
			ID   int `json:"element_id"`
		}
	}
	mustOK(t, json.Unmarshal([]byte(msg.Content), &data))
	if !data.Truncated || data.Matched != 61 || len(data.Elements) != 60 || data.Elements[0].Name != "Output" || data.Elements[0].ID != 1 {
		t.Fatal(data.Matched, data.Truncated, len(data.Elements))
	}
}

func TestCoachRedactedIdentity(t *testing.T) {
	a := sampleUI().Elements[0]
	a.RuntimeID = "same"
	a.Name = "[redacted]"
	b := a
	b.nameHash[0] = 1
	if sameControl(a, b, 96) {
		t.Fatal("different original labels")
	}
}

func TestCoachGateRenamedButton(t *testing.T) {
	a := sampleUI().Elements[0]
	a.Name, a.RuntimeID, a.ControlType = "Next", "a", "Button"
	sel := selectorFor(a, false)
	b := a
	b.RuntimeID = "b"
	a.Name = "Back"
	if got, state := resolveElements(sel, []uiElement{a, b}); state != CoachShowing || got.RuntimeID != "b" {
		t.Fatal(got, state)
	}
	a.AutomationId = "forward"
	if _, state := resolveElements(TargetSelector{AutomationId: "forward"}, []uiElement{a}); state != CoachShowing {
		t.Fatal(state)
	}
}
func TestCoachGateOpenBeforeHide(t *testing.T) {
	c := hiddenChat(t)
	fixture := coachFixture(t, "no_sound", false)
	c.play, c.coach = fixture.play, fixture.coach
	t.Cleanup(c.closePlayBar)
	showWindow(c.hwnd, 4)
	now := time.Now()
	s := c.coach
	s.last = now.Add(-60 * time.Millisecond)
	s.probing = true
	c.observeCoach(now)
	if !s.presented || !isWindowVisible(c.hwnd) {
		t.Fatal("premature hide")
	}
	called := false
	shellOpenSettings = func(h uintptr, _ string) error { called = isWindowVisible(h); return nil }
	c.acceptCoach(coachResult{probeOnly: true}, now)
	if !called || isWindowVisible(c.hwnd) {
		t.Fatal("open/hide order")
	}
}
func TestCoachGateBarFocus(t *testing.T) {
	c := hiddenChat(t)
	s := &CoachSession{frame: &highlightOverlay{}, Anchor: windowAnchor(c.hwnd), State: CoachWaitingForWindow}
	c.coach = s
	c.playBar.hwnd = 42
	defer func() { c.playBar.hwnd = 0; c.coach = nil }()
	now := time.Now()
	s.windowDeadline = now.Add(12 * time.Second)
	for i := 0; i <= 15; i++ {
		at := now.Add(time.Duration(i) * time.Second)
		if !c.coachBarFocused(42, at) || s.expireWindow(at) || s.Anchor.FrameHWND != c.hwnd || s.fallbackKey != "" {
			t.Fatal(i, s.State)
		}
	}
}
func TestCoachGateDeadline(t *testing.T) {
	now := time.Now()
	windows := func() []uintptr { return []uintptr{2} }
	target := func(h uintptr) WindowAnchor {
		if h == 2 {
			return WindowAnchor{FrameHWND: h}
		}
		return WindowAnchor{}
	}
	s := CoachSession{windowDeadline: now, due: now.Add(time.Second), frame: &highlightOverlay{}}
	if !s.checkWindowDeadline(now, 1, windows, target) || s.fallbackKey != "coach.switch_window" || s.State != CoachWaitingForWindow || s.Anchor.FrameHWND != 0 || s.waiting {
		t.Fatal(s.State)
	}
	at := s.windowDeadline
	s.due = at.Add(time.Second)
	if s.checkWindowDeadline(at, 2, windows, target) || !s.ready(at) {
		t.Fatal("missed last foreground check")
	}
}
func TestCoachGateRepeat(t *testing.T) {
	for _, key := range []uintptr{vkEscape, vkReturn, 0x20} {
		if !coachRepeatedAction(key, 1<<30) || coachRepeatedAction(key, 1) {
			t.Fatal(key)
		}
	}
	if coachRepeatedAction(vkTab, 1<<30) {
		t.Fatal("navigation")
	}
}
func TestCoachGatePrimaryDPI(t *testing.T) {
	if got := probeSystem("larger_text").DisplayDPI; got != bubblePrimaryDPI() {
		t.Fatal(got)
	}
}
