package main

import (
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestStarterTiles(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer i18n.SetLanguage(i18n.Setting())
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.wa = func() rect { return rect{0, 0, 2400, 1800} }
	for _, dpi := range []int32{96, 120, 144, 192} {
		c.dpi = dpi
		c.rebuildFonts()
		for _, lang := range expectedBuiltinLocales {
			i18n.SetLanguage(lang)
			c.applyLanguage()
			c.fitWindow()
			items := c.welcome.items
			if len(items) != 5 || items[4].id != welcomeStarterMore {
				t.Fatalf("%s %d: %d tiles", lang, dpi, len(items))
			}
			for i, it := range items {
				r := it.hitRect
				minH := 44
				if it.id == welcomeStarterMore {
					minH = 32
				}
				if i > 0 && (r.Top < items[i-1].hitRect.Bottom || i < 4 && r.w() != items[0].hitRect.w()) {
					t.Fatal(lang, dpi, r)
				}
				if r.h() < c.px(minH) || r.Bottom > c.rectComposer.Top || r.Right > getClientRect(c.hwnd).Right {
					t.Fatal(lang, dpi, r, c.rectComposer)
				}
				for _, other := range items[:i] {
					if intersectsCoach(r, other.hitRect) {
						t.Fatal(lang, r)
					}
				}
				for _, line := range it.lines {
					if c.measureTextW(c.fontSmall, line.text) > it.textRect.w() || line.y < r.Top || line.y+c.px(16) > r.Bottom {
						t.Fatal(lang, line, r)
					}
				}
			}
		}
	}
	c.pendingAttachments = append(c.pendingAttachments, &attachment{name: "test.txt"})
	c.fitWindow()
	if !c.welcomeCanvasVisible() || len(c.welcome.items) != 3 || c.welcome.items[0].id != welcomeDraft {
		t.Fatal("missing document suggestions")
	}
	c.onWelcomeClick(welcomeDraft)
	if c.busy || len(c.pendingAttachments) != 1 || getWindowText(c.hInput) != T("chat.summarize") {
		t.Fatal("expected editable draft")
	}
	c.setInputText("")
	c.removePending(false)
	c.openKeyPanel(false)
	first := c.lastQuickClick.Add(time.Second)
	c.onWelcomeClickAt(welcomeStarterFiles, first)
	c.onWelcomeClickAt(welcomeStarterFiles, first.Add(100*time.Millisecond))
	if c.starterHits["files"] != 1 {
		t.Fatal(c.starterHits)
	}
}
func TestQuickClickGuard(t *testing.T) {
	c := chatWindow{}
	now := time.Now()
	if !c.acceptQuickClick(now) || c.acceptQuickClick(now.Add(350*time.Millisecond)) || !c.acceptQuickClick(now.Add(401*time.Millisecond)) {
		t.Fatal("debounce")
	}
	c.busy = true
	if c.acceptQuickClick(now.Add(time.Second)) {
		t.Fatal("busy")
	}
}
func TestChoiceGeometryStable(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.finishStream("Pick", replyChoice{"Yes", ""}, replyChoice{strings.Repeat("Long ", 12), ""})
	c.fitWindow()
	v := c.transcript
	i := c.latestKit()
	before := v.layout.bubbles[i]
	rs := append([]rect(nil), before.choiceRects...)
	lines := make([][]string, len(before.choiceLines))
	for j, s := range before.choiceLines {
		lines[j] = append([]string(nil), s...)
	}
	for _, r := range rs {
		x, y := r.Left+1, r.Top+1-v.scrollY
		v.hover(x, y)
		v.down(x, y, false)
		b := v.layout.bubbles[i]
		if v.pressedChoice == nil || !reflect.DeepEqual(b.choiceRects, rs) || !reflect.DeepEqual(b.choiceLines, lines) {
			t.Fatal("chip shifted")
		}
		v.stopDrag()
		procReleaseCapture.Call()
	}
	if len(rs) != 2 {
		t.Fatal(rs)
	}
}
func TestProgressLabels(t *testing.T) {
	defer i18n.SetLanguage(i18n.Setting())
	for _, lang := range expectedBuiltinLocales {
		i18n.SetLanguage(lang)
		for key, ops := range map[string]string{"files": "list_folder list_files find_files search_files", "read": "read_text_file", "window": "inspect_active_window", "highlight": "highlight_ui_element", "change": "move_or_rename_files quarantine_files edit_text_file create_folder create_file", "private": "privacy", "think": "unknown"} {
			for _, op := range strings.Fields(ops) {
				if got := progressText(stepEvent{Operation: op}); got != T("status."+key) || got == "" {
					t.Fatal(lang, op, got)
				}
			}
		}
		if strings.Contains(progressText(stepEvent{Operation: "list_folder", Name: "+7 999 123 45 67"}), "999") {
			t.Fatal("unredacted")
		}
	}
}

func TestSystemPromptInvalidation(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer i18n.SetLanguage(i18n.Setting())
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.cache.system = "hot"
	c.setProfile(c.profile)
	if c.cache.system != "hot" {
		t.Fatal("unchanged profile evicted cache")
	}
	p := c.profile
	p.UserName += "test"
	c.setProfile(p)
	if c.cache.system != "" {
		t.Fatal("stale profile")
	}
	i18n.SetLanguage("en")
	c.extraSystemMode = T("prompt.pchelp_system")
	c.cache.system = "hot"
	i18n.SetLanguage("ru")
	c.applyLanguage()
	if c.cache.system != "" || c.extraSystemMode != T("prompt.pchelp_system") {
		t.Fatal("stale locale")
	}
}
