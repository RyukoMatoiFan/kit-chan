package main

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestExtractChoices(t *testing.T) {
	text, got := extractChoices("A[[CHOICE:  Да ]] B[[CHOICE:да]][[CHOICE: ]]\n[[CHOICE:WiFi|ACTION:open_settings_wifi]][[CHOICE:Help|ACTION:bad.exe]][[CHOICE:No]][[CHOICE:Extra]][[ACTION:check_internet]]")
	text, act := extractSafeAction(text)
	if text != "A B" || act != actionCheckNet || !slices.Equal(got, []replyChoice{{"Да", ""}, {actionLabel(actionOpenWiFi), actionOpenWiFi}, {"Help", ""}, {"No", ""}}) {
		t.Fatal(text, act, got)
	}
	for id := range safeActionWhitelist {
		_, got = extractChoices("[[CHOICE: Test |ACTION: " + id + " ]]")
		if len(got) != 1 || got[0].Action != id {
			t.Fatal(id, got)
		}
	}
	clean, got := extractChoices("Вопрос?[[CHOICE:…]][[CHOICE:...]][[CHOICE: — ]][[CHOICE:Short option 1]][[CHOICE:Проверить тесты]]")
	if clean != "Вопрос?" || !slices.Equal(got, []replyChoice{{"Проверить тесты", ""}}) {
		t.Fatalf("unexpected filtered choices: clean=%q got=%+v", clean, got)
	}
}

func TestMarkerStreamFilter(t *testing.T) {
	var f markerStreamFilter
	for _, r := range "[[CHOICE:Да, проверь|ACTION:check_internet]][[ACTION:bad]]" {
		if s := f.push(string(r)); s != "" {
			t.Fatal("visible", s)
		}
	}
	for _, pair := range [][2]string{{"abc[", "abc"}, {"1] [файл] [[CH", "[1] [файл] "}, {"OICE:Да]", ""}, {"]![[A", "!"}, {"BC][", "[[ABC]"}} {
		if got := f.push(pair[0]); got != pair[1] {
			t.Fatal(pair, got)
		}
	}
	if f.finish() != "[" {
		t.Fatal("lost bracket")
	}
	c := &chatWindow{}
	for _, r := range "Hi [[CHOICE:Yes]][[ACTION:check_internet]][" {
		c.appendStream(string(r))
		if !strings.HasPrefix("Hi ", c.entries[0].text) {
			t.Fatal("marker leaked")
		}
	}
	c.finishStream(c.streamRemainder())
	if c.entries[0].text != "Hi [" {
		t.Fatal(c.entries[0].text)
	}
}

func TestChatChoiceClick(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	client, _ := localModel(t, func(int) (int, string) { return 200, okReply("Next?[[CHOICE:Yes]][[CHOICE:No]]") })
	ks := &keyStore{path: filepath.Join(t.TempDir(), "fixture.dat")}
	mustOK(t, ks.save("fixture-local-test"))
	c, err := newChatWindow(&mascot{}, ks, client)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.entries = nil
	c.renderTranscript()
	c.appendStream(strings.Repeat("text ", 300))
	c.onResult(apiResult{reply: strings.Repeat("text ", 300) + "[[CHOICE:Yes|ACTION:unknown]][[CHOICE:No]]"})
	c.fitWindow()
	v := c.transcript
	if v.distToBottom() != 0 {
		t.Fatal("lost tail")
	}
	chips := v.layout.bubbles[0].choiceRects
	if len(chips) != 2 {
		t.Fatal(chips)
	}
	press := func(msg uint32, j int) {
		r := chips[j]
		sendMsg(v.hwnd, msg, 0, uintptr(r.Left+2)|uintptr(r.Top+2-v.scrollY)<<16)
	}
	press(wmLButtonDown, 0)
	if v.selecting {
		t.Fatal("started selection")
	}
	press(wmLButtonUp, 1)
	if c.busy || len(c.entries[0].choices) != 2 {
		t.Fatal("mismatched release")
	}
	press(wmLButtonDown, 0)
	press(wmLButtonUp, 0)
	if !c.busy || c.lastDraft != "Yes" || len(c.entries[0].choices) != 0 || len(v.layout.bubbles[0].choiceRects) != 0 {
		t.Fatal("choice not submitted")
	}
	testPumpUntil(t, func() bool { return !c.busy })
	i := c.latestKit()
	if len(c.entries[i].choices) != 2 || c.lastKitReply() != "Next?" || c.history[len(c.history)-1].Content != "Next?" {
		t.Fatal("final reply")
	}
	setWindowText(c.hInput, "manual")
	c.doSend()
	if len(c.entries[i].choices) != 0 || !c.busy {
		t.Fatal("manual send")
	}
	testPumpUntil(t, func() bool { return !c.busy })
	c.finishStream("Action?", replyChoice{"Check", actionCheckNet})
	action := c.entries[c.latestKit()].choices[0]
	calls := 0
	for range 2 {
		c.dispatchChoice(action, func(id string) {
			calls++
			if id != actionCheckNet || len(c.entries[c.latestKit()].choices) != 0 {
				t.Fatal("unsafe or stale action")
			}
		})
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestDisplayReplyFallbackAndChoiceDedup(t *testing.T) {
	// Plain text reply without [[CHOICE:...]] does not invent follow-ups.
	text, choices, _ := (apiResult{reply: "На экране открыто окно Блокнота."}).displayReply()
	if text != "На экране открыто окно Блокнота." || len(choices) != 0 {
		t.Fatalf("expected no fallback choices, got text=%q choices=%+v", text, choices)
	}
	// Errors, file edits, and completed Undo turns do not get generic fallback pills.
	if _, ch, _ := (apiResult{reply: "ok", outcome: agentOutcome{LastTx: &undoManifest{TxID: "tx1"}}}).displayReply(); len(ch) != 0 {
		t.Fatalf("unexpected fallback choices on undo receipt: %+v", ch)
	}
	// Non-duplicating conversational choices survive directExecuted and localActions;
	// duplicate labels and confirmation echoes are stripped.
	r := apiResult{
		reply: "Открыла папку.[[CHOICE:1. Открыть настройки звука]][[CHOICE:Да, открыть]][[CHOICE:Проверить Загрузки]]",
		outcome: agentOutcome{
			directExecuted: true,
			localActions:   []localAction{{label: "Открыть настройки звука", kind: "settings", text: "sound"}},
		},
	}
	_, filtered, _ := r.displayReply()
	if len(filtered) != 1 || filtered[0].Label != "Проверить Загрузки" {
		t.Fatalf("unexpected filtered choices: %+v", filtered)
	}
}
