package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const timerCoach = 0x5c12

var coachHooks sync.Map
var coachEvent = syscall.NewCallback(func(hook uintptr, event uint32, h uintptr, obj, child int32, thread, ms uint32) uintptr {
	v, ok := coachHooks.Load(hook)
	if !ok {
		return 0
	}
	c := v.(*chatWindow)
	s := c.coach
	if s == nil || s.State == CoachPaused || s.State == CoachConfirming || s.fallbackKey != "" || s.Anchor.FrameHWND == 0 {
		return 0
	}
	pid := windowPID(h)
	if h == 0 || pid == uint32(os.Getpid()) {
		return 0
	}
	// Out-of-context hooks cover both the frame host and its UWP content process.
	if event == eventSystemForeground || obj != -8 && (pid == s.Anchor.FramePID || pid == s.Anchor.ContentPID) && (h == s.Anchor.ContentHWND || rootWindow(h) == s.Anchor.FrameHWND) {
		c.dirtyCoach(time.Now())
	}
	return 0
})

func (c *chatWindow) endCoach() {
	if c.mascot != nil {
		c.mascot.returnHome()
	}
	s := c.coach
	if s == nil {
		return
	}
	c.coach = nil
	procKillTimer.Call(c.hwnd, timerCoach)
	if s.cancel != nil {
		s.cancel()
	}
	for _, h := range s.hooks {
		coachHooks.Delete(h)
		procUnhookWinEvent.Call(h)
	}
	s.frame.acknowledge(errUIAUnavailable)
	s.frame.hide()
	if c.runner != nil && c.runner.ui != nil {
		c.runner.ui.active.CompareAndSwap(s.frame, nil)
	}
	c.play = playbook{}
}

func (c *chatWindow) syncCoach() {
	o := c.overlay()
	if o == nil {
		return
	}
	if o.cancelled.Load() {
		if c.coach != nil && c.coach.frame == o {
			c.advancePlay(coachStop)
		} else {
			c.runner.ui.active.CompareAndSwap(o, nil)
		}
		return
	}
	if o.initial == nil || c.coach != nil && c.coach.frame == o {
		return
	}
	c.closePlayBar()
	c.beginCoach(o)
}

func (c *chatWindow) beginCoach(o *highlightOverlay) {
	now := time.Now()
	s := &CoachSession{State: CoachPreparing, startLarge: c.largeText, frame: o, last: now, results: make(chan coachResult, 1), probes: make(chan coachResult, 1), probe: probeSystem}
	c.coach = s
	if snap := o.initial; snap != nil {
		s.Anchor = snap.Anchor
		s.Selector = o.selector
		s.Info = coachStepInfo{Hint: o.hint, WindowTitle: RedactOutgoingText(snap.WindowTitle)}
		s.due = now
		s.opened = true
		s.windowDeadline = now.Add(12 * time.Second)
	}
	for _, pair := range [][2]uintptr{{eventSystemForeground, eventSystemForeground}, {eventObjectLocationChange, 0x800c}, {0x8004, 0x8004}, {0x8014, 0x8015}} {
		h, _, _ := procSetWinEventHook.Call(pair[0], pair[1], 0, coachEvent, 0, 0, winEventOutOfContext|2)
		if h != 0 {
			coachHooks.Store(h, c)
			s.hooks = append(s.hooks, h)
		}
	}
	if id, _, _ := procSetTimer.Call(c.hwnd, timerCoach, 25, 0); id == 0 {
		c.closePlayBar()
		return
	}
	c.observeCoach(now)
}

func (c *chatWindow) dirtyCoach(now time.Time) {
	s := c.coach
	if s == nil {
		return
	}
	s.frame.hide()
	if s.cancel != nil {
		s.cancel()
	}
	s.dirty(now)
}

func (s *CoachSession) expireWindow(now time.Time) bool {
	if s.windowDeadline.IsZero() || now.Before(s.windowDeadline) {
		return false
	}
	s.windowFallback()
	return true
}

func (c *chatWindow) coachTarget(h uintptr) WindowAnchor {
	if h == 0 || !isWindowVisible(h) || isWindowCloaked(h) {
		return WindowAnchor{}
	}
	s := c.coach
	id := c.play.spec.id
	anchor := s.Anchor
	if id != "" {
		anchor = windowAnchor(h)
		content := h
		if anchor.ContentHWND != 0 {
			content = anchor.ContentHWND
		}
		exe := filepath.Base(windowProcessName(content))
		ok := strings.EqualFold(exe, "SystemSettings.exe")
		if c.play.step() == "downloads" {
			ok = strings.EqualFold(exe, "explorer.exe") && strings.EqualFold(windowClassName(h), "CabinetWClass") &&
				nameScore(getWindowText(h), []string{"Downloads", "Загрузки", "Descargas", "Téléchargements", "ダウンロード", "다운로드", "下载", "Transferências"}) > 0
		}
		if !ok || c.play.step() == "large" {
			return WindowAnchor{}
		}
	}

	if h != anchor.FrameHWND || anchor.ContentPID == 0 || anchor != windowAnchor(h) {
		return WindowAnchor{}
	}
	return anchor
}

// At the deadline the last scheduled poll can be almost a second old.
// Background matches are guidance only. Resolution always rechecks foreground.
func (s *CoachSession) checkWindowDeadline(now time.Time, active uintptr, windows func() []uintptr, target func(uintptr) WindowAnchor) bool {
	if s.windowDeadline.IsZero() || now.Before(s.windowDeadline) {
		return false
	}
	if target(active).FrameHWND != 0 {
		s.due = now
		s.windowDeadline = time.Time{}
		return false
	}
	for _, h := range windows() {
		if target(h).FrameHWND != 0 {
			s.State = CoachWaitingForWindow
			s.fallbackKey = "coach.switch_window"
			s.due = now.Add(time.Second)
			s.windowDeadline = now.Add(12 * time.Second)
			return true
		}
	}
	return s.expireWindow(now)
}

func (c *chatWindow) coachBarFocused(active uintptr, now time.Time) bool {
	s := c.coach
	if active == 0 || active != c.playBar.hwnd || s.Anchor.FrameHWND == 0 || !isWindow(s.Anchor.FrameHWND) {
		return false
	}
	if !s.windowDeadline.IsZero() {
		s.windowDeadline = now.Add(12 * time.Second)
	}
	if s.frame.hwnd.Load() != 0 {
		s.frame.hide()
		s.Info.TargetRect = rect{}
		s.due = now
	}
	return true
}

func (c *chatWindow) observeCoach(now time.Time) {
	s := c.coach
	if s == nil {
		return
	}
	if s.frame.cancelled.Load() {
		if c.overlay() != s.frame {
			c.closePlayBar()
		}
		c.syncCoach()
		return
	}
	restore, err := physicalPixels()
	if err != nil {
		c.advancePlay(coachStop)
		return
	}
	defer restore()
	if c.coachBarFocused(activeHWND(), now) {
		return
	}
	if s.checkWindowDeadline(now, activeHWND(), enumOpenWindows, c.coachTarget) {
		c.renderCoach()
		s.frame.acknowledge(errUIAUnavailable)
		return
	}
	if s.frame.hwnd.Load() != 0 {
		h := s.Anchor.FrameHWND
		if activeHWND() != h || getWindowRect(h) != s.window || windowDPI(h) != s.dpi || windowPID(h) != s.Anchor.FramePID || s.Anchor.ContentHWND != 0 && windowPID(s.Anchor.ContentHWND) != s.Anchor.ContentPID || s.quiet != c.coachQuiet() {
			c.dirtyCoach(now)
		} else {
			s.frame.tickPulse(now, !areWindowsAnimationsEnabled())
		}
	}
	select {
	case r := <-s.probes:
		s.probing = false
		if r.generation == s.Generation {
			c.acceptCoach(r, now)
		} else {
			s.nextProbe = now
		}
		return
	default:
	}
	select {
	case result := <-s.results:
		s.waiting = false
		if s.cancel != nil {
			s.cancel()
			s.cancel = nil
		}
		if result.generation == s.Generation {
			c.acceptCoach(result, now)
		}
		return
	default:
	}
	if s.nudge(now) {
		c.renderCoach()
		return
	}
	id := c.play.spec.id
	// Keep slow COM servers off the target-resolution path. Only one outstanding
	// sample per session. Show a usable manual step after 50 ms even on cold start.
	if id != "" && !s.probing && !now.Before(s.nextProbe) {
		s.nextProbe = now.Add(2 * time.Second)
		s.probing = true
		gen, probe, ch := s.Generation, s.probe, s.probes
		store := c.friendStore()
		go func() {
			defer recoverPanic(store, "coach", func(_, note string) {
				ch <- coachResult{generation: gen, crashNote: note, err: errRecoveredPanic, state: CoachTextFallback}
			})
			ch <- coachResult{generation: gen, probeOnly: true, facts: probe(id)}
		}()
	}
	if !s.opened && !s.presented && now.Sub(s.last) >= 50*time.Millisecond {
		s.Info = c.play.info(pcDiagSummary{})
		c.renderCoach()
		return
	}
	if !s.ready(now) {
		return
	}
	s.due = time.Time{}
	h := activeHWND()
	anchor := c.coachTarget(h)
	if anchor.FrameHWND == 0 {
		if s.windowDeadline.IsZero() {
			s.windowDeadline = now.Add(12 * time.Second)
		}
		s.State = CoachWaitingForWindow
		s.due = now.Add(time.Second)
		c.renderCoach()
		return
	}
	s.windowDeadline = time.Time{}
	s.fallbackKey = ""
	s.Anchor = anchor
	s.waiting = true
	s.State = CoachResolvingTarget
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	s.cancel = cancel
	gen, sel, ch, pool := s.Generation, s.Selector, s.results, &s.pool
	store := c.friendStore()
	go func() {
		defer recoverPanic(store, "coach", func(_, note string) {
			ch <- coachResult{generation: gen, crashNote: note, err: errRecoveredPanic, state: CoachTextFallback}
		})
		snap, el, state, err := resolveCoach(ctx, pool, h, sel, anchor)
		ch <- coachResult{generation: gen, state: state, err: err, snapshot: snap, element: el}
	}()
}

func (c *chatWindow) updateCoachFacts(d pcDiagSummary) bool {
	s := c.coach
	first := !s.sampled
	previous := s.Facts
	s.Facts = d
	if first {
		s.sampled = true
		s.startDPI = d.DisplayDPI
		if !s.opened && s.State == CoachPreparing {
			c.play.branch(d)
		}
	}
	s.Selector = c.play.selector(d, c.largeText, s.startLarge, s.startDPI)
	known := false
	switch c.play.spec.id {
	case "no_sound":
		known = d.AudioKnown
	case "no_wifi":
		known = d.WiFiKnown || d.WiFiConnected
	case "printer_issue":
		known = d.PrinterKnown
	case "low_disk":
		known = d.DiskKnown
	case "larger_text":
		known = d.DisplayDPI > 0 || !s.startLarge && c.largeText
	}
	confirmed := s.verifyGoal(known)
	if confirmed {
		s.frame.hide()
	}
	if !first && previous == d && !confirmed {
		return false
	}
	info := c.play.info(d)
	info.TargetRect, info.Warning = s.Info.TargetRect, s.Info.Warning
	s.Info = info
	if first && !s.opened && s.State == CoachPreparing {
		c.openCoachWindow()
	}
	return true
}

func (c *chatWindow) acceptCoach(r coachResult, now time.Time) {
	s := c.coach
	if r.crashNote != "" {
		c.showFriendNote(errCodeCrash01, "", r.crashNote)
	}
	if r.probeOnly {
		if c.updateCoachFacts(r.facts) {
			c.renderCoach()
		}
		return
	}
	s.fallbackKey = coachErrorKey(r.err)
	s.State = r.state
	s.Info.TargetRect = rect{}
	s.Info.Warning = false
	if s.State == CoachShowing {
		snap := r.snapshot
		if snap == nil || activeHWND() != s.Anchor.FrameHWND || guardSnapshot(snap, targetMonitorRect(snap.TargetHWND)) != nil {
			c.dirtyCoach(now)
			return
		}
		s.window, s.dpi = snap.WindowRect, snap.dpi
		s.quiet = c.coachQuiet()
		s.Info.TargetRect = r.element.Rect
		s.Info.Warning = controlRisk(r.element.Name) == riskWarn
		s.Info.MonitorRect = targetMonitorRect(snap.TargetHWND)
		if !s.frame.paint(s.Info, s.dpi, s.quiet) {
			s.Info.TargetRect = rect{}
			s.State = CoachTextFallback
		} else {
			s.State = CoachWaitingForResult
		}
	}
	if s.State == CoachTargetLost || s.State == CoachTextFallback && r.err == nil {
		s.due = now.Add(4 * time.Second)
	}
	c.renderCoach()
	switch {
	case s.State == CoachWaitingForResult && s.frame.hwnd.Load() != 0:
		s.frame.acknowledge(nil)
	case s.State == CoachBlocked:
		s.frame.acknowledge(errDangerousControl)
	case r.err != nil:
		s.frame.acknowledge(r.err)
	default:
		s.frame.acknowledge(errUIAUnavailable)
	}
}

func (c *chatWindow) coachQuiet() bool {
	return c.mascot != nil && (c.mascot.quietMode || c.mascot.hidden10m)
}

func (c *chatWindow) renderCoach() {
	s := c.coach
	if s == nil {
		return
	}
	info := s.Info
	h := s.Anchor.FrameHWND
	if h == 0 || !isWindow(h) {
		h = c.hwnd
	}
	dpi := windowDPI(h)
	info.MonitorRect = targetMonitorRect(h)
	switch s.State {
	case CoachConfirming:
		info.Confirming = true
		info.Hint = T("coach.confirm")
		if id := c.play.spec.id; id != "" {
			info.Hint = T("goal." + id)
		}
	case CoachAmbiguous:
		info.Hint = T("coach.ambiguous") + " " + info.Hint
	case CoachBlocked:
		info.Hint = T("overlay.warning")
	case CoachWaitingForWindow, CoachTextFallback, CoachTargetLost, CoachPaused:
		if s.fallbackKey != "" {
			info.Hint = strings.TrimSpace(T(s.fallbackKey) + " " + info.Hint)
		} else if info.Hint == "" {
			info.Hint = T("coach.open")
		}
	}
	if s.nudged {
		info.Hint = T("coach.idle") + " " + info.Hint
	}
	if !c.remote {
		if s.undo != nil {
			info.Fix = T("coach.undo")
		} else if c.play.spec.id == "no_sound" && s.Facts.AudioKnown && (s.Facts.IsMuted || s.Facts.VolumePct < 10) {
			info.Fix = T("coach.fix")
		} else if c.play.step() == "large" && !c.largeText {
			info.Fix = T("coach.fix")
		}
	}
	if info.Fix == "" && c.playBar.focus == 4 {
		c.playBar.focus = 0
	}
	m := c.mascot
	c.playBar.mascotSize = size2D{}
	if m != nil && m.hwnd != 0 && m.art != nil && !m.hidden10m && !m.userMovedDuringCoach && !m.dragging {
		c.playBar.mascotSize = size2D{m.art.W, m.art.H}
	}
	if err := c.playBar.create(info, dpi, c.largeText); err != nil {
		s.frame.hide()
		s.Info.TargetRect = rect{}
		info.TargetRect = rect{}
		s.State = CoachTextFallback
		if c.playBar.create(info, dpi, c.largeText) != nil {
			c.closePlayBar()
			c.coachChanged(false, coachDifferent)
			return
		}
	}
	if pos := c.playBar.placement; m != nil && pos.MascotPlaced {
		m.flyForCoach(pos.MascotPos.X, pos.MascotPos.Y)
	} else if m != nil && m.coachAway && !m.userMovedDuringCoach && !m.dragging {
		m.returnHome()
	}
	playOwners.Store(c.playBar.hwnd, c)
	if !c.playBar.hotkeys {
		registerHotKey(c.playBar.hwnd, 1, 0x4000, vkEscape)
		registerHotKey(c.playBar.hwnd, 2, 0x4000, 0x75)
		c.playBar.hotkeys = true
	}
	showWindow(c.playBar.hwnd, 4)
	if !s.nudged && s.spoken != info.Hint && info.Hint != "" {
		s.spoken = info.Hint
		if !info.Warning && s.State != CoachBlocked && c.speakAuto && c.tts != nil && !c.coachQuiet() && c.speechVisible() {
			c.tts.Speak(info.Hint, i18n.Language(), c.speechRate)
		}
	}
	s.presented = true
	if !c.coachHidden && s.State != CoachPaused && (c.play.spec.id == "" || s.opened && c.play.step() != "large") {
		c.coachChanged(true, coachDismiss)
	}
}
