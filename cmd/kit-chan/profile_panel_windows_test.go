package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func profileTestChat(t *testing.T) *chatWindow {
	dir := t.TempDir()
	t.Setenv("KITCHAN_DATA_DIR", dir)
	lang := i18n.Setting()
	t.Cleanup(func() { i18n.SetLanguage(lang) })
	i18n.SetLanguage("ru")
	c := hiddenChat(t)
	c.profilePath = filepath.Join(dir, "profile.json")
	c.mascot.chat = c
	c.mascot.settings = &settingsStore{path: filepath.Join(dir, "settings.json")}
	c.resetConversation()
	return c
}

func TestProfilePanelLayoutAndFocus(t *testing.T) {
	c := profileTestChat(t)
	c.profile.Birthday = "11-08"
	c.setInputText("draft")
	p := &c.editor
	c.keyState = func(int32) int16 { return 0 }
	for _, dpi := range []int32{96, 120, 144} {
		for _, large := range []bool{false, true} {
			c.dpi, c.largeText = dpi, large
			c.rebuildFonts()
			sendMsg(c.hwnd, wmCommand, idProfile, 0)
			if !p.open || getFocus() != p.name {
				t.Fatal("open/focus", p.open, getFocus(), p.name)
			}
			for _, h := range []uintptr{p.formal, p.informal, p.birthday, p.helper, p.notes, p.cancel, p.save, c.hReturn, p.name} {
				sendMsg(getFocus(), wmKeyDown, vkTab, 0)
				if getFocus() != h {
					t.Fatal("Tab", getFocus(), h)
				}
			}
			c.keyState = func(k int32) int16 {
				if k == vkShift {
					return -1
				}
				return 0
			}
			sendMsg(p.name, wmKeyDown, vkTab, 0)
			if getFocus() != c.hReturn {
				t.Fatal("reverse Tab")
			}
			c.keyState = func(int32) int16 { return 0 }
			setWindowText(p.name, "Test")
			setWindowText(p.helper, "Help")
			setWindowText(p.notes, "Notes")
			setWindowText(p.birthday, "31.02")
			sendMsg(p.informal, bmClick, 0, 0)
			sendMsg(p.save, bmClick, 0, 0)
			if !p.open || p.problem != "profile.invalid" || getWindowText(p.name) != "Test" || getWindowText(p.helper) != "Help" || getWindowText(p.notes) != "Notes" || p.form != "informal" {
				t.Fatal("validation")
			}
			var areas []rect
			for _, h := range c.allChildren() {
				if getWindowLongPtr(h, gwlStyle)&wsVisible != 0 {
					areas = append(areas, childRect(c.hwnd, h))
				}
			}
			checkTopicRects(t, c, areas...)
			for _, h := range p.children {
				r := childRect(c.hwnd, h)
				if getWindowLongPtr(h, gwlStyle)&wsVisible == 0 || r.h() < c.smallH {
					t.Fatal("clipped", dpi, large, h, r, c.smallH)
				}
			}
			sendMsg(p.birthday, wmKeyDown, vkEscape, 0)
			if p.open || getWindowText(c.hInput) != "draft" || c.profile.UserName != "" {
				t.Fatal("escape")
			}
		}
	}
	if _, err := os.Stat(c.profilePath); !os.IsNotExist(err) {
		t.Fatal("unexpected write")
	}
	c.profile.Language = "en"
	var saved string
	c.mascot.onLanguageChanged = func(lang string) { saved = lang }
	c.openProfilePanel()
	c.cache.system = "old"
	setWindowText(p.notes, strings.Repeat("🐱", 501))
	p.limitNotes()
	if getWindowText(p.notes) != strings.Repeat("🐱", 500) {
		t.Fatal("notes rune limit")
	}
	setWindowText(p.name, "Test")
	sendMsg(p.save, bmClick, 0, 0)
	if p.open || loadUserProfile(c.profilePath) != c.profile || c.profile.Birthday != "11-08" || c.profile.UserName != "Test" || c.cache.system != "" || saved != "en" || i18n.Language() != "en" || getWindowText(c.hwnd) != T("app.chat_title") || c.entries[0].text != c.initialGreeting() {
		t.Fatal("apply", c.profile, saved)
	}
	c.openProfilePanel()
	setWindowText(p.name, "discard")
	sendMsg(p.cancel, bmClick, 0, 0)
	if p.open || getWindowText(c.hInput) != "draft" || c.profile.UserName != "Test" {
		t.Fatal("cancel")
	}
}

func TestProfileChatOnboardingFlow(t *testing.T) {
	c := profileTestChat(t)
	c.client = &apiClient{hc: &http.Client{Transport: panicTransport{}}, endpoint: "http://localhost"}
	initial := userProfile{AddressForm: "formal", Birthday: "11-08", HelperLabel: "Help", Language: "ru"}
	mustOK(t, c.saveProfile(initial))
	start := func() {
		t.Helper()
		r := c.welcome.intro.hitRect
		if r.w() == 0 {
			t.Fatal("missing intro")
		}
		c.scrollWelcome(max(0, r.Bottom-c.welcomeView.Bottom))
		r = c.welcome.intro.hitRect
		c.onWelcomeClick(c.welcomeHitTest(r.Left+3, r.Top+3))
		if c.intro.step != 1 {
			t.Fatal("start")
		}
	}
	click := func(action string) {
		t.Helper()
		for _, ch := range c.entries[c.choiceOwner()].choices {
			if ch.Action == action {
				c.dispatchChoice(ch, nil)
				return
			}
		}
		t.Fatal("missing", action)
	}
	input := func(s string) { c.setInputText(s); sendMsg(c.hwnd, wmCommand, idSendBtn, 0) }
	start()
	click("skip")
	click("skip")
	click("skip")
	if c.profile != initial || loadUserProfile(c.profilePath) != initial {
		t.Fatal("skip")
	}
	c.startNewChat()
	start()
	click("informal")
	input("Test")
	click("cancel")
	if c.intro.step != 0 || loadUserProfile(c.profilePath) != initial {
		t.Fatal("cancel")
	}
	start()
	click("informal")
	c.startNewChat()
	if c.intro.step != 0 || loadUserProfile(c.profilePath) != initial {
		t.Fatal("new chat")
	}
	start()
	click("later")
	if c.welcome.intro.id != 0 || !c.mascot.settings.load().ProfilePromptDismissed {
		t.Fatal("later")
	}
	c.profileDismissed = false
	c.setInputText("draft")
	c.fitWindow()
	start()
	click("informal")
	input("Test")
	input("Notes")
	want := initial
	want.AddressForm, want.UserName, want.UserNotes = "informal", "Test", "Notes"
	if c.profile != want || loadUserProfile(c.profilePath) != want || c.busy || c.keyOpen || len(c.history)+len(c.modelHistory) != 0 || c.intro.step != 0 || getWindowText(c.hInput) != "draft" {
		t.Fatal("local completion", c.profile)
	}
	if e := c.entries[c.latestKit()]; !e.localOnly || !strings.Contains(e.text, "Test") || !strings.Contains(e.text, T("profile.title")) {
		t.Fatal("greeting")
	}
	c.startNewChat()
	if c.welcome.intro.id != 0 {
		t.Fatal("filled profile")
	}
	c.profile.UserName = ""
	if c.offerProfile() {
		t.Fatal("notes only")
	}
}
