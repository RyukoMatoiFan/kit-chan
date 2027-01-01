//go:build windows

package main

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func topicTestChat(t *testing.T) *chatWindow {
	c := hiddenChat(t)
	c.attachHistoryStore(topicHistory(t))
	return c
}

func topicPoint(r rect) uintptr { return uintptr(uint16(r.Left+3)) | uintptr(uint16(r.Top+3))<<16 }

func checkTopicRects(t *testing.T, c *chatWindow, areas ...rect) {
	t.Helper()
	cr := getClientRect(c.hwnd)
	for i, r := range areas {
		if r.w() <= 0 || r.h() <= 0 || r.Left < 0 || r.Top < 0 || r.Bottom > cr.Bottom || r.Right > cr.Right {
			t.Fatal(c.dpi, i, r, cr)
		}
		for j, o := range areas[:i] {
			if intersectsCoach(r, o) {
				t.Fatal(c.dpi, i, j, r, o)
			}
		}
	}
}

func checkTopicPanel(t *testing.T, c *chatWindow) {
	t.Helper()
	var areas []rect
	for _, h := range c.allChildren() {
		if getWindowLongPtr(h, gwlStyle)&wsVisible != 0 {
			areas = append(areas, childRect(c.hwnd, h))
		}
	}
	checkTopicRects(t, c, areas...)
	for _, h := range []uintptr{c.topics.title, c.topics.rules, c.topics.save, c.hReturn} {
		if getWindowLongPtr(h, gwlStyle)&wsVisible == 0 {
			t.Fatal("missing field", h)
		}
	}
}

func TestTopicUIWelcomeWithoutStore(t *testing.T) {
	c := hiddenChat(t)
	c.resetConversation()
	c.fitWindow()
	if c.historyStore != nil || len(c.welcome.items) == 0 || len(c.welcome.topics) != 0 {
		t.Fatal("unexpected topic actions without history store")
	}
}

func TestTopicUIWelcomeAndHeader(t *testing.T) {
	c := topicTestChat(t)
	hs := c.historyStore
	for _, n := range []int{0, 5} {
		for i := 0; i < n; i++ {
			_, err := hs.createTopic(strings.Repeat("W", 64), "📘", "", true)
			mustOK(t, err)
		}
		c.startNewChat()
		for _, dpi := range []int32{96, 120, 144} {
			c.dpi = dpi
			c.rebuildFonts()
			c.fitWindow()
			wl := c.welcome
			if len(wl.topics) != min(n, 4)+1 {
				t.Fatal(n, len(wl.topics))
			}
			var areas []rect
			for _, it := range wl.items {
				areas = append(areas, it.hitRect)
			}
			for i, it := range wl.topics {
				r := it.hitRect
				if r.Bottom > wl.bounds.Bottom || r.Top < wl.bounds.Top || c.welcomeHitTest(r.Left+3, r.Top+3) != it.id {
					t.Fatal(dpi, it)
				}
				if (it.key == "") != (i == len(wl.topics)-1) {
					t.Fatal(it)
				}
				areas = append(areas, r)
			}
			checkTopicRects(t, c, areas...)
			first := wl.topics[0]
			lp := topicPoint(first.hitRect)
			sendMsg(c.hwnd, wmMouseMove, 0, lp)
			sendMsg(c.hwnd, wmLButtonDown, 0, lp)
			if c.welcomeHover != first.id || c.welcomePressed != first.id {
				t.Fatal("chip feedback")
			}
			sendMsg(c.hwnd, wmLButtonUp, 0, lp)
			if n == 0 {
				if first.text != "+ "+T("topic.create") || c.topics.panel != idTopicNew {
					t.Fatal(first)
				}
				checkTopicPanel(t, c)
				c.panelCommand(idReturn)
				continue
			}
			if c.sessionID != first.key || !c.topics.active || c.welcomeCanvasVisible() || getWindowText(c.hNewChatBtn) != T("topic.notes") {
				t.Fatal("topic header")
			}
			areas = []rect{c.headerText}
			for _, h := range []uintptr{c.hNewChatBtn, c.hMenuBtn, c.hClose} {
				r := childRect(c.hwnd, h)
				if getWindowLongPtr(h, gwlStyle)&wsVisible == 0 || r.h() != c.px(32) {
					t.Fatal(r)
				}
				areas = append(areas, r)
			}
			checkTopicRects(t, c, areas...)
			lp = topicPoint(c.headerText)
			c.startHeaderDrag(point{100, 100})
			if !c.moveHeaderDrag(point{130, 145}) {
				t.Fatal("expected drag")
			}
			sendMsg(c.hwnd, wmLButtonUp, 0, lp)
			if c.inPanel() {
				t.Fatal("drag opened switcher")
			}
			sendMsg(c.hwnd, wmLButtonDown, 0, lp)
			dx, dy := dragThresholds()
			start := c.mascot.dragStart
			if c.moveHeaderDrag(point{start.X + dx - 1, start.Y + dy - 1}) {
				t.Fatal("subthreshold badge click started a drag")
			}
			sendMsg(c.hwnd, wmLButtonUp, 0, lp)
			if !c.topics.switching || len(c.sessions) != 5 {
				t.Fatal("switcher")
			}
			sendMsg(c.hPanelNewChat, bmClick, 0, 0)
			if c.topics.active || !c.welcomeCanvasVisible() {
				t.Fatal("ordinary chat")
			}
		}
	}
}

func TestTopicUIForms(t *testing.T) {
	c := topicTestChat(t)
	p := &c.topics
	sendMsg(c.hwnd, wmCommand, idTopicNew, 0)
	for i, want := range []string{T("topic.steps_text"), T("topic.home_text"), ""} {
		sendMsg(p.templates[i], bmClick, 0, 0)
		if getWindowText(p.rules) != want {
			t.Fatal(i)
		}
	}
	setWindowText(p.title, strings.Repeat("界", 65))
	sendMsg(p.save, bmClick, 0, 0)
	if p.panel != idTopicNew || len(c.historyStore.listTopics()) != 0 {
		t.Fatal("overlong title accepted")
	}
	setWindowText(p.title, "Garden")
	sendMsg(p.icons[2], bmClick, 0, 0)
	sendMsg(p.templates[0], bmClick, 0, 0)
	sendMsg(p.save, bmClick, 0, 0)
	a := c.historyStore.current()
	if !a.IsTopic || !a.Pinned || a.ID != c.sessionID || a.Title != "Garden" || a.Icon != topicIcons[2] || a.Instructions != T("topic.steps_text") || c.inPanel() {
		t.Fatal("creation")
	}
	sendMsg(c.hNewChatBtn, bmClick, 0, 0)
	if p.panel != idTopicNotes {
		t.Fatal("notes")
	}
	for _, dpi := range []int32{96, 120, 144} {
		c.dpi = dpi
		c.rebuildFonts()
		c.fitWindow()
		checkTopicPanel(t, c)
	}
	sendMsg(p.refresh, bmClick, 0, 0)
	if getWindowText(c.hPanelTitle) != T("topic.unavailable") {
		t.Fatal("empty refresh")
	}
	for _, want := range []bool{false, true} {
		sendMsg(p.pin, bmClick, 0, 0)
		if c.historyStore.current().Pinned != want {
			t.Fatal("pin")
		}
	}
	setWindowText(p.title, "Plan")
	setWindowText(p.rules, "One")
	setWindowText(p.notes, "A\r\nB")
	sendMsg(p.save, bmClick, 0, 0)
	a = c.historyStore.current()
	if a.Title != "Plan" || a.Instructions != "One" || a.Notebook != "A\nB" || !strings.Contains(p.label, "Plan") || c.inPanel() {
		t.Fatal("save")
	}
	sendMsg(c.hNewChatBtn, bmClick, 0, 0)
	sendMsg(p.remove, bmClick, 0, 0)
	checkTopicPanel(t, c)
	if !p.confirming || c.historyStore.current().ID != a.ID {
		t.Fatal("early deletion")
	}
	sendMsg(p.cancel, bmClick, 0, 0)
	if p.confirming {
		t.Fatal("cancel")
	}
	sendMsg(p.remove, bmClick, 0, 0)
	sendMsg(p.confirm, bmClick, 0, 0)
	if _, ok := c.historyStore.sessionByID(a.ID); ok || p.active || c.inPanel() || !c.welcomeCanvasVisible() {
		t.Fatal("delete")
	}
}

func TestTopicUIManualFailure(t *testing.T) {
	c := hiddenChat(t)
	u, id := notebookFixture(t, 1, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	c.client = u.client
	c.attachHistoryStore(u.store)
	c.notebooks.keyFn = u.keyFn
	defer c.notebooks.Shutdown(time.Second)
	sendMsg(c.hNewChatBtn, bmClick, 0, 0)
	stale := notebookResult{id: id, runID: notebookRunID.Add(1), ok: true}
	c.notebooks.onUpdated(stale)
	sendMsg(c.topics.refresh, bmClick, 0, 0)
	c.notebooks.wg.Wait()
	c.notebooks.onUpdated(stale)
	stale.manual = true
	c.notebooks.onUpdated(stale)
	done := false
	procPostMessageW.Call(c.hwnd, wmAppInvoke, stashUICall(func() { done = true }), 0)
	pumpUntilTimeout(t, time.Second, func() bool { return done })
	if c.topics.updated || c.topics.manualRunID != 0 || getWindowText(c.hPanelTitle) != T("topic.unavailable") {
		t.Fatal("manual failure hidden or delayed")
	}
}

func TestTopicUIManualUpdate(t *testing.T) {
	c := hiddenChat(t)
	u, id := notebookFixture(t, 1, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, notebookReply) })
	c.client = u.client
	c.attachHistoryStore(u.store)
	c.notebooks.keyFn = u.keyFn
	defer c.notebooks.Shutdown(time.Second)
	sendMsg(c.hNewChatBtn, bmClick, 0, 0)
	c.offline.Store(true)
	sendMsg(c.topics.refresh, bmClick, 0, 0)
	if getWindowText(c.hPanelTitle) != T("topic.unavailable") {
		t.Fatal("offline")
	}
	c.offline.Store(false)
	sendMsg(c.topics.refresh, bmClick, 0, 0)
	c.notebooks.wg.Wait()
	if c.topics.updated || u.store.current().Notebook != "revised" {
		t.Fatal("worker must post to UI")
	}
	pumpUntilTimeout(t, time.Second, func() bool { return c.topics.updated })
	if getWindowText(c.topics.notes) != "revised" || c.sessionID != id {
		t.Fatal("updated notes")
	}
	setWindowText(c.topics.notes, "draft")
	c.notebooks.onUpdated(notebookResult{id: id, runID: notebookRunID.Add(1), ok: true})
	sendMsg(c.hwnd, wmTimer, timerTopic, 0)
	pumpUntilTimeout(t, time.Second, func() bool { return c.topics.updated })
	if getWindowText(c.topics.notes) != "draft" {
		t.Fatal("draft lost")
	}
	sendMsg(c.hwnd, wmTimer, timerTopic, 0)
	if c.topics.updated {
		t.Fatal("status did not expire")
	}
}

func TestTopicUIConversionAndReturn(t *testing.T) {
	c := topicTestChat(t)
	hs := c.historyStore
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "hello"}}))
	c.attachHistoryStore(hs)
	id := c.sessionID
	sendMsg(c.hwnd, wmCommand, idTopicConvert, 0)
	if a := hs.current(); !a.Pinned || !a.IsTopic || a.ID != id || !c.topics.active {
		t.Fatal("convert")
	}
	for _, hours := range []int{13, 11} {
		d, err := hs.read()
		mustOK(t, err)
		at := time.Now().Add(-time.Duration(hours) * time.Hour)
		d.active().Dates[0] = at
		unlock := hs.lock()
		err = hs.writeLocked(&d)
		unlock()
		mustOK(t, err)
		before := topicBytes(t, hs)
		c.attachHistoryStore(hs)
		last := c.entries[len(c.entries)-1]
		if (last.kind == eTopicBanner) != (hours > 12) || hours > 12 && last.text != T("topic.return", dayLabel(at)) {
			t.Fatal(hours, last.kind)
		}
		if !bytes.Equal(before, topicBytes(t, hs)) || len(c.modelHistory) != 1 || c.modelHistory[0].Content != "hello" || len(c.history) != 1 {
			t.Fatal("banner leaked")
		}
	}
}

func TestTopicUISwitchPages(t *testing.T) {
	c := topicTestChat(t)
	for i := 0; i < 7; i++ {
		_, err := c.historyStore.createTopic("Project", "💡", "", false)
		mustOK(t, err)
	}
	c.reloadSession()
	c.openTopicSwitcher()
	if len(c.sessions) != 7 || c.panelSize > 5 || c.panelSize == 0 {
		t.Fatal(c.panelSize)
	}
	sendMsg(c.hNext, bmClick, 0, 0)
	if c.page != 1 || !strings.Contains(c.panelRowMeta[0].title, "💡") {
		t.Fatal("page 2")
	}
	want := c.sessions[c.panelSize].ID
	sendMsg(c.hRows[0], bmClick, 0, 0)
	if c.sessionID != want || c.inPanel() {
		t.Fatal("switch")
	}
	c.panelCommand(idSessions)
	if !strings.Contains(c.panelRowMeta[0].title, "💡") {
		t.Fatal("session marker")
	}
	c.panelCommand(idReturn)
	c.openTopicSwitcher()
	sendMsg(c.topics.newBtn, bmClick, 0, 0)
	if c.topics.panel != idTopicNew || c.sessionsOpen {
		t.Fatal("new topic")
	}
}
