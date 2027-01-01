package main

import (
	"context"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCopyLint(t *testing.T) {
	for _, code := range expectedBuiltinLocales {
		d := loadEmbeddedLocale(code)
		for key, v := range d {
			if containsCue(v, "карантин", "quarant", "cuarentena", "quarent", "隔离", "隔離", "격리", "検疫") {
				t.Error(code, key)
			}
		}
		distinct := map[string]bool{}
		for _, k := range []string{"chat.proposal_dismiss", "confirm.no", "undo.short", "coach.stop", "chat.unchanged", "scam.shared", "scam.emergency"} {
			v := strings.TrimSpace(d[k])
			if v == "" || distinct[v] {
				t.Error(code, k)
			}
			distinct[v] = true
		}
	}
	linear := func(n uint32) float64 {
		x := float64(n&255) / 255
		if x <= .04045 {
			return x / 12.92
		}
		return math.Pow((x+.055)/1.055, 2.4)
	}
	lum := func(c uint32) float64 { return .2126*linear(c) + .7152*linear(c>>8) + .0722*linear(c>>16) }
	if contrast := (lum(rgb(255, 255, 255)) + .05) / (lum(phClr) + .05); contrast < 4.5 {
		t.Fatal(contrast)
	}
}
func hiddenChat(t *testing.T) *chatWindow {
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	t.Cleanup(func() { procDestroyWindow.Call(c.hwnd); unregisterTestClass(t, chatClass) })
	c.wa = func() rect { return rect{0, 0, 1280, 720} }
	return c
}
func TestCompactGeometry(t *testing.T) {
	c := hiddenChat(t)
	for _, dpi := range []int32{96, 120, 144, 168} {
		for _, large := range []bool{false, true} {
			c.dpi = dpi
			c.largeText = large
			c.rebuildFonts()
			c.resetConversation()
			for mask := 0; mask < 38; mask++ {
				c.grownDIP = 0
				c.sessions = make([]chatSession, 12)
				c.recentTurns = make([]undoTurn, 12)
				c.remote = mask&1 != 0
				c.removePending(false)
				c.removePending(true)
				if mask&2 != 0 {
					c.pendingAttachments = append(c.pendingAttachments, &attachment{name: "test.txt"})
				}
				if mask&4 != 0 {
					c.pendingAttachments = append(c.pendingAttachments, &attachment{jpeg: []byte{1}, fromScreen: true})
				}
				c.followupPromptOpen = mask&16 != 0
				c.sessionsOpen = mask == 32
				c.undoHistoryOpen = mask == 33
				c.reading = mask == 34
				c.keyOpen = mask == 35 || mask == 37
				if mask == 2 {
					c.appendKit("Example")
				}
				if mask == 32 {
					setWindowText(c.hInput, "")
				}
				if mask == 31 {
					setWindowText(c.hInput, "1\r\n2\r\n3\r\n4")
				}
				c.fitWindow()
				cr := getClientRect(c.hwnd)
				var taken []rect
				if c.welcomeCanvasVisible() {
					taken = append(taken, c.welcomeView)
					if c.welcomeView.h() < c.px(32) {
						t.Fatal("welcome", dpi, mask, c.welcomeView)
					}
				}
				for _, h := range append(c.allChildren(), c.hGuard, c.hMissingKey) {
					if getWindowLongPtr(h, gwlStyle)&wsVisible == 0 {
						continue
					}
					r := childRect(c.hwnd, h)
					if r.Top < 0 || r.Left < 0 || r.Right > cr.Right || r.Bottom > cr.Bottom || r.w() <= 0 || r.h() <= 0 || cr.h() > 720 {
						t.Fatal(dpi, large, mask, "outside", getWindowText(h), r, cr)
					}
					if _, ok := c.btnKind[h]; ok && min(r.w(), r.h()) < c.px(32) {
						t.Fatal(dpi, large, mask, "small", getWindowText(h), r)
					}
					for _, o := range taken {
						if intersectsCoach(r, o) {
							t.Fatal(dpi, large, mask, "overlap", getWindowText(h), r, o)
						}
					}
					taken = append(taken, r)
				}
			}
		}
	}
}
func TestCanvasRoute(t *testing.T) {
	c := hiddenChat(t)
	c.runner = &agentRunner{}
	c.dpi = 168
	c.rebuildFonts()
	c.resetConversation()
	c.fitWindow()
	a := c.targets(c.hwnd)
	if len(a) != 6 || a[5].choice != welcomeProfile || intersectsCoach(a[4].area, a[5].area) {
		t.Fatal(len(a))
	}
	c.focusTarget(c.hwnd, a, 4)
	c.canvasKey(c.hwnd, vkReturn, false)
	c.lastQuickClick = time.Time{}
	a = c.targets(c.hwnd)
	if len(a) != 7 || a[6].choice != welcomeProfile {
		t.Fatal(len(a))
	}
	c.focusTarget(c.hwnd, a, 0)
	for i := range a {
		if i > 0 {
			c.canvasKey(c.hwnd, vkTab, false)
		}
		r := c.targets(c.hwnd)[i].area
		if c.canvasIndex != i || r.h() < c.px(32) || r.Top < c.welcomeView.Top || r.Bottom > c.welcomeView.Bottom {
			t.Fatal(i, r, c.welcomeView)
		}

	}
	c.canvasKey(c.hwnd, vkTab, true)
	if c.canvasIndex != 5 {
		t.Fatal("reverse from profile")
	}
	c.canvasKey(c.hwnd, vkTab, true)
	if c.canvasIndex != 4 {
		t.Fatal("reverse")
	}
	c.canvasKey(c.hwnd, vkReturn, false)
	if c.lastKitReply() != T("start.help") {
		t.Fatal("starter")
	}
	c.resetConversation()
	s, buttons := scamResult(context.Background(), "AnyDesk", false)
	c.localReply(s, buttons, replyChoice{Label: "More"}, replyChoice{Label: T("confirm.yes"), Action: "approve:test"}, replyChoice{Label: T("confirm.no"), Action: "cancel:test"})
	c.bindReply(&undoTurn{Summary: "test"})
	c.fitWindow()
	undone := false
	c.transcript.onUndoTurn = func(*undoTurn) { undone = true }
	h := c.hTranscript
	a = c.targets(h)
	if len(a) != 7 || a[0].choice != undoTarget || a[6].choice != speechTarget {
		t.Fatal(a)
	}
	c.focusTarget(h, a, 0)
	for i, x := range a {
		if min(x.area.w(), x.area.h()) < c.px(32) || c.canvasIndex != i {
			t.Fatal(i, x)
		}
		c.canvasKey(h, 0x27, false)
	}
	c.canvasKey(h, 32, false)
	if !undone {
		t.Fatal("undo")
	}
	c.canvasKey(h, 0x28, false)
	c.lastQuickClick = time.Time{}
	c.canvasKey(h, vkReturn, false)
	if c.lastKitReply() != T("scam.emergency") {
		t.Fatal("emergency plan")
	}

	c.runner = nil
	for _, choice := range []replyChoice{{Label: T("confirm.yes"), Action: "approve:test"}, {Label: T("confirm.no"), Action: "cancel:test"}, {Label: "More"}} {
		c.resetConversation()
		c.localReply("Example", nil, choice)
		c.lastQuickClick = time.Time{}
		c.focusTarget(h, c.targets(h), 0)
		if !c.canvasKey(h, vkReturn, false) || c.lastQuickClick.IsZero() {
			t.Fatal(choice)
		}
	}
	c.resetConversation()
	setWindowText(c.hInput, T("scam.shared"))
	c.doSend()
	if c.lastKitReply() != T("scam.emergency") {
		t.Fatal("local fast path")
	}
}
