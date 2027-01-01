//go:build windows

package main

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func newReturnTestChat(t *testing.T) *chatWindow {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	t.Cleanup(func() {
		procDestroyWindow.Call(c.hwnd)
		unregisterTestClass(t, chatClass)
	})
	return c
}

func TestHistoryStoreForkSessionPreservesOriginal(t *testing.T) {
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	orig := []chatMessage{
		{Role: "user", Content: "Первый вопрос"},
		{Role: "assistant", Content: "Первый ответ"},
		{Role: "user", Content: "Второй вопрос"},
		{Role: "assistant", Content: "Второй ответ"},
	}
	mustOK(t, hs.save(orig))
	origID := hs.current().ID
	origDates := hs.current().Dates

	branchID, err := hs.forkSession(orig[:2], origDates[:2])
	mustOK(t, err)
	if branchID == "" || branchID == origID {
		t.Fatalf("expected distinct fork session id, got %q (orig %q)", branchID, origID)
	}
	if cur := hs.current(); cur.ID != branchID || len(cur.Messages) != 2 || cur.Messages[0].Content != "Первый вопрос" {
		t.Fatalf("unexpected forked active session: %+v", cur)
	}

	// Forking from the very first question (empty prefix) keeps both previous sessions intact.
	emptyID, err := hs.forkSession(nil, nil)
	mustOK(t, err)
	if emptyID == "" || emptyID == branchID || emptyID == origID {
		t.Fatalf("expected fresh empty fork id, got %q", emptyID)
	}

	sessions := hs.listSessions()
	if len(sessions) != 3 {
		t.Fatalf("expected 3 sessions (orig + 2 forks), got %d", len(sessions))
	}
	var foundOrig bool
	for _, s := range sessions {
		if s.ID == origID {
			foundOrig = true
			if len(s.Messages) != 4 || s.Messages[3].Content != "Второй ответ" {
				t.Fatalf("original session mutated: %+v", s.Messages)
			}
		}
	}
	if !foundOrig {
		t.Fatal("original session missing after fork")
	}
}

func TestChatReturnToQuestionForkAndRewindHitTest(t *testing.T) {
	c := newReturnTestChat(t)
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	seed := []chatMessage{
		{Role: "user", Content: "Как открыть Загрузки?"},
		{Role: "assistant", Content: "Нажми Win+E и выбери Загрузки."},
		{Role: "user", Content: "А как их отсортировать?"},
		{Role: "assistant", Content: "Нажми на столбец Дата изменения."},
		{Role: "user", Content: "Спасибо!"},
		{Role: "assistant", Content: "Пожалуйста!"},
	}
	mustOK(t, hs.save(seed))
	origID := hs.current().ID
	c.attachHistoryStore(hs)
	c.fitWindow()
	c.renderTranscript()

	// Every user bubble must have a symmetric rewind button rect on its left.
	if len(c.transcript.layout.bubbles) != 6 {
		t.Fatalf("expected 6 bubbles, got %d", len(c.transcript.layout.bubbles))
	}
	b := c.transcript.layout.bubbles[2]
	if b.rewindRect.w() <= 0 || b.rewindRect.Right >= b.rect.Left {
		t.Fatalf("unexpected rewindRect %+v for user bubble %+v", b.rewindRect, b.rect)
	}
	if c.transcript.layout.bubbles[1].rewindRect != (rect{}) {
		t.Fatalf("assistant bubble should not have rewindRect: %+v", c.transcript.layout.bubbles[1].rewindRect)
	}

	// Verify hit-test on the 2nd user question's rewind button.
	cx := (b.rewindRect.Left + b.rewindRect.Right) / 2
	cy := (b.rewindRect.Top+b.rewindRect.Bottom)/2 - c.transcript.scrollY
	if got := c.transcript.rewindAt(cx, cy); got != 2 {
		t.Fatalf("rewindAt = %d, want 2", got)
	}

	// Return to question #2: forks a new branch with prefix [0..1] and puts question #2 in input.
	c.returnToQuestion(2)
	if c.sessionID == origID {
		t.Fatal("returnToQuestion did not fork into a new session")
	}
	if len(c.history) != 2 || c.history[1].Content != "Нажми Win+E и выбери Загрузки." {
		t.Fatalf("unexpected forked history: %+v", c.history)
	}
	if got := strings.TrimSpace(getWindowText(c.hInput)); got != "А как их отсортировать?" {
		t.Fatalf("input text = %q, want question #2", got)
	}
	// Original 6-message conversation must still exist intact in historyStore.
	sessions := hs.listSessions()
	if len(sessions) != 2 {
		t.Fatalf("expected 2 sessions after fork, got %d", len(sessions))
	}
	for _, s := range sessions {
		if s.ID == origID && len(s.Messages) != 6 {
			t.Fatalf("original session lost messages: %d", len(s.Messages))
		}
	}

	// Returning to the very first question creates an empty branch while keeping earlier sessions.
	c.returnToQuestion(0)
	if len(c.history) != 0 {
		t.Fatalf("expected empty history on first-question fork, got %d", len(c.history))
	}
	if got := strings.TrimSpace(getWindowText(c.hInput)); got != "Как открыть Загрузки?" {
		t.Fatalf("input text = %q, want question #1", got)
	}
	if len(hs.listSessions()) != 3 {
		t.Fatalf("expected 3 sessions after first-question fork, got %d", len(hs.listSessions()))
	}
}

func TestInputHistoryUpDownRecall(t *testing.T) {
	c := newReturnTestChat(t)
	c.appendYou("Первый вопрос")
	c.appendKit("Первый ответ")
	c.appendYou("Второй вопрос")
	c.appendKit("Второй ответ")

	setWindowText(c.hInput, "черновик")
	sendMsg(c.hInput, emSetSel, 8, 8)

	// Keep physical keyboard state on the interactive desktop out of the test.
	for _, modifier := range []int32{vkControl, vkMenu, vkShift} {
		c.keyState = func(vk int32) int16 {
			if vk == modifier {
				return -1
			}
			return 0
		}
		if c.inputHistoryStep(-1) {
			t.Fatalf("history changed with modifier %d", modifier)
		}
	}
	c.keyState = func(int32) int16 { return 0 }
	if !c.inputHistoryStep(-1) {
		t.Fatal("first Up should recall latest question")
	}
	if got := getWindowText(c.hInput); got != "Второй вопрос" {
		t.Fatalf("after 1st Up = %q", got)
	}
	if !c.inputHistoryStep(-1) {
		t.Fatal("second Up should recall older question")
	}
	if got := getWindowText(c.hInput); got != "Первый вопрос" {
		t.Fatalf("after 2nd Up = %q", got)
	}
	if !c.inputHistoryStep(+1) {
		t.Fatal("first Down should move back to newer question")
	}
	if got := getWindowText(c.hInput); got != "Второй вопрос" {
		t.Fatalf("after 1st Down = %q", got)
	}
	if !c.inputHistoryStep(+1) {
		t.Fatal("second Down should restore draft")
	}
	if got := getWindowText(c.hInput); got != "черновик" {
		t.Fatalf("after 2nd Down = %q, want draft", got)
	}
	if c.inputHistoryStep(+1) {
		t.Fatal("Down when not browsing history should return false")
	}
}
