package main

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

func TestTurnRetentionImpossibleReserve(t *testing.T) {
	e, _, ops := newLedger(t)
	e.step = undoStep{"s", "previous", 1}
	commitOps(t, e, ops[:1])
	e.Hooks.Clock = func() time.Time { return testNow.Add(time.Hour) }
	e.step = undoStep{"s", "active", 1}
	commitOps(t, e, ops[3:4])
	before := tree(t, e.Policy.UndoRoot)
	var warned bool
	err := e.locked(false, func(local *undoEngine, v uint32) error { return local.checkRetention(v, maxUndoBytes, false, &warned) })
	mustOK(t, err)
	if !warned {
		t.Fatal("missing quota warning")
	}
	assertTree(t, e.Policy.UndoRoot, before)
}

func TestTurnCreateEditIdentity(t *testing.T) {
	for _, mode := range []string{"normal", "restart", "later writer"} {
		t.Run(mode, func(t *testing.T) {
			e, d, ops := newLedger(t)
			before := tree(t, d)
			e.step = undoStep{"s", "turn", 1}
			commitOps(t, e, ops[3:4])
			path := ops[3].DstPath
			original := fixtureSnapshot(t, path)
			e.step.StepIndex++
			commitOps(t, e, []undoOpSpec{{Kind: opEditFile, SrcPath: path, NewContent: []byte("revision")}})
			if mode != "normal" {
				e.Hooks.CrashAfter = func(stage string, i int) error {
					if stage == "turn_reverted" && i == 0 {
						return crashSignal
					}
					return nil
				}
				_, err := e.RestoreTurn("turn")
				wantError(t, err, crashSignal)
				mustOK(t, verifyFile(path, original))
				if mode == "later writer" {
					mustOK(t, os.Rename(path, path+".saved"))
					putFile(t, path, "created")
					mod := time.Unix(0, original.ModTimeUnixNs)
					mustOK(t, os.Chtimes(path, mod, mod))
					before = tree(t, d)
				}
				e.Hooks = undoEngineHooks{}
				mustOK(t, e.RecoverIncomplete())
			}
			result, err := e.RestoreTurn("turn")
			mustOK(t, err)
			want := 2
			if mode == "later writer" {
				want = 1
			}
			if result.Restored != want || len(result.Conflicts) != 2-want {
				t.Fatal(result)
			}
			assertTree(t, d, before)
		})
	}
}

func TestTurnCanceledCaptureCount(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	e.step = undoStep{"s", "turn", 1}
	commitOps(t, e, ops[:1])
	e.step.StepIndex++
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.Hooks.CrashAfter = func(stage string, _ int) error {
		if stage == "captured" {
			cancel()
		}
		return nil
	}
	_, err := e.ExecuteBatchContext(ctx, ops[1:])
	wantError(t, err, context.Canceled)
	fresh := undoEngine{Policy: e.Policy}
	mustOK(t, fresh.RecoverIncomplete())
	for i := 0; i < 2; i++ {
		result, err := fresh.RestoreTurn("turn")
		mustOK(t, err)
		if len(result.Txs) != 2 || result.Restored != 1 || result.Txs[0].Restored != 0 || len(result.Skipped)+len(result.Conflicts) != 0 {
			t.Fatal(result)
		}
	}
	assertTree(t, d, before)
}

func TestRestoreStepCountsOnJournalError(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		e, _, ops := newLedger(t)
		m, err := e.ExecuteBatch(ops[3:4])
		mustOK(t, err)
		if conflict {
			putFile(t, ops[3].DstPath, "external")
		}
		e.Hooks.CrashAfter = func(stage string, _ int) error {
			if stage == "turn_reverted" {
				return crashSignal
			}
			return nil
		}
		runner := agentRunner{engine: e}
		err = runner.restoreStep(m)
		var p *partialUndo
		if !errors.As(err, &p) || !errors.Is(err, crashSignal) || len(p.result.Skipped) != 0 || p.result.Restored+len(p.result.Conflicts) != 1 || (len(p.result.Conflicts) == 1) != conflict {
			t.Fatal(err, p)
		}
	}
}

func TestChatReleaseTransitions(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.runner = &agentRunner{ui: &uiTools{}}
	// Keep every Win32 call on the window owner thread.
	check := func(name string, run func(*testing.T)) {
		t.Log(name)
		run(t)
	}
	bar := func() {
		mustOK(t, c.playBar.create(coachStepInfo{StepIndex: 1, TotalSteps: 2, Hint: "Next", TargetRect: rect{100, 100, 240, 150}, MonitorRect: rect{0, 0, 1366, 768}}, 96, c.largeText))
	}
	defer c.closePlayBar()
	check("starters", func(t *testing.T) {
		for _, hit := range []int{welcomeStarterScreen, welcomeStarterSort} {
			c.openKeyPanel(false)
			c.lastQuickClick = time.Time{}
			setWindowText(c.hInput, "")
			c.pendingSend = false
			c.onWelcomeClick(hit)
			if !c.pendingSend || !c.sendable() || !c.keyOpen || c.entries[len(c.entries)-1].text != T("key.empty_hint") {
				t.Fatal(hit, c.pendingSend)
			}
			c.closeKeyPanel()
		}
		setWindowText(c.hInput, "")
	})
	check("playbar", func(t *testing.T) {
		for _, id := range []int{idSessions, idUndoHistory, idKeyBtn, 0} {
			bar()
			if id == 0 {
				c.showBeside(c.hwnd)
			} else {
				c.panelCommand(id)
			}
			if c.playBar.hwnd != 0 {
				t.Fatal(id)
			}
		}
	})
	check("family", func(t *testing.T) {
		c.sessionsOpen = true
		c.wndProc(c.hwnd, wmCommand, idFamily, 0)
		testPumpUntil(t, func() bool { return c.latestKit() >= 0 && len(c.entries[c.latestKit()].choices) == 3 })
		if c.inPanel() || c.keyOpen || c.latestKit() < 0 || len(c.entries[c.latestKit()].choices) != 3 {
			t.Fatal("family report not visible")
		}
	})
	check("hide", func(t *testing.T) {
		c.tts = &speechPlayer{requests: make(chan speechRequest, 1)}
		c.tts.Speak("reply", "en", 0)
		c.hideAndResetIfIdle()
		if (<-c.tts.requests).text != "" {
			t.Fatal("speech not stopped")
		}
		bar()
		c.tts.Speak("reply", "en", 0)
		o := &highlightOverlay{}
		o.hwnd.Store(c.hInput)
		c.runner.ui.active.Store(o)
		c.coachHidden = true
		m := mascot{chat: c, hwnd: c.hwnd}
		m.hideFor10Min()
		procKillTimer.Call(c.hwnd, uintptr(timerUnhide))
		var msg wmsg
		posted, _, _ := speechPeek.Call(uintptr(unsafe.Pointer(&msg)), c.hInput, wmClose, wmClose, 1)
		if posted == 0 || c.coachHidden || c.playBar.hwnd != 0 || (<-c.tts.requests).text != "" {
			t.Fatal("hide left active UI")
		}
		c.runner.ui.active.Store(nil)
		c.tts = nil
	})
	check("stale dismissal", func(t *testing.T) {
		c.runner.ui.active.Store(&highlightOverlay{})
		showWindow(c.hwnd, 4)
		c.wndProc(c.hwnd, wmCoach, 1, 0)
		c.wndProc(c.hwnd, wmCoach, 0, 0)
		if !c.coachHidden || isWindowVisible(c.hwnd) {
			t.Fatal("stale dismissal reopened chat")
		}
		c.runner.ui.active.Store(nil)
		c.wndProc(c.hwnd, wmCoach, 0, 0)
		if c.coachHidden || !isWindowVisible(c.hwnd) {
			t.Fatal("last dismissal ignored")
		}
	})
	check("confirmation", func(t *testing.T) {
		for _, accept := range []bool{true, false} {
			c.progress = "stale"
			setWindowText(c.hProgress, c.progress)
			c.progressAt = time.Now()
			c.beginConfirmation(accept)
			want := ""
			if accept {
				want = T("status.change")
			}
			if !c.busy || c.progress != want || getWindowText(c.hProgress) != want {
				t.Fatal(c.progress, getWindowText(c.hProgress))
			}
			c.busy = false
		}
	})
}
