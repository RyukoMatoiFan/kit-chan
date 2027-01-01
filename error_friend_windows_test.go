package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFriendCodes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{errNoKey, "K-KEY-401"}, {&apiError{Status: 401}, "K-KEY-401"}, {&apiError{Kind: errKindInvalidKey}, "K-KEY-401"},
		{&apiError{Status: 402}, "K-KEY-402"}, {&apiError{Kind: errKindNoBalance}, "K-KEY-402"},
		{&apiError{Status: 429}, "K-API-429"}, {&apiError{Kind: errKindRateLimit}, "K-API-429"},
		{&apiError{Status: 503}, "K-API-500"}, {&apiError{Kind: errKindServer}, "K-API-500"}, {&apiError{Kind: errKindOther}, "K-API-500"},
		{&apiError{Kind: errKindStreamBroken}, "K-API-500"}, {&apiError{Kind: errKindParse}, "K-API-500"}, {&apiError{Kind: errKindEmpty}, "K-API-500"},
		{&apiError{Kind: errKindNetwork}, "K-NET-01"}, {&apiError{Kind: errKindNoInternet}, "K-NET-01"}, {&apiError{Kind: errKindTimeout}, "K-NET-01"},
		{errUpdateFailed, "K-UPD-01"}, {errNoUndoStore, "K-STORE-01"}, {errStoreReadOnly, "K-STORE-01"},
		{errUIAUnavailable, "K-UIA-01"}, {errors.New("unexpected"), "K-SYS-01"}, {errRecoveredPanic, "K-CRASH-01"},
	} {
		code, sad := classifyFriendError(fmt.Errorf("wrapped: %w", tc.err))
		if !sad || code != tc.want || !validEvent(code) || validEvent(code+" private") {
			t.Errorf("%v => %q %v", tc.err, code, sad)
		}
	}
	for _, err := range []error{nil, context.Canceled, &apiError{Kind: errKindCancelled}, errDangerousControl, errRemote, errSyncRootBlocked, errPrivacyBlocked, errWindowGone, errNoTargetWindow, errPolicyDenied, os.ErrExist, inputError("empty"), lockedFileError{}, errBatchLimit, errToolArgs} {
		if _, sad := classifyFriendError(err); sad {
			t.Errorf("unexpected sad for %v", err)
		}
	}
}

func TestFriendButtons(t *testing.T) {
	c := hiddenChat(t)
	m := c.mascot
	m.anim = newAnimEngine(animEnv{})
	c.onAnimEvent = m.triggerAnimEvent
	c.showSadError(errCodeAPI429, "", "api")
	if c.welcomeCanvasVisible() || getWindowLongPtr(c.hTranscript, gwlStyle)&wsVisible == 0 {
		t.Fatal("friend buttons hidden by welcome screen")
	}
	i := c.choiceOwner()
	if !m.anim.IsSad() || i < 0 || c.entries[i].kind != eErr || len(c.entries[i].choices) != 2 || len(c.transcript.layout.bubbles[i].choiceRects) != 2 {
		t.Fatal("missing sad state or clickable buttons")
	}
	for j, k := range []string{"friend_copy", "friend_save"} {
		ch := c.entries[i].choices[j]
		for n := 0; n < 2; n++ {
			a, ok := c.consumeLocal(ch.Action)
			if !ok || !a.reusable() || a.kind != k || ch.Label != T([]string{"sad.copy_note", "sad.save_note"}[j]) || !strings.Contains(a.text, errCodeAPI429) {
				t.Fatal(k)
			}
		}
	}
	c.appendYou("next")
	if m.anim.IsSad() || len(c.entries[i].choices) != 0 {
		t.Fatal("sad state persisted")
	}
	c.onResult(apiResult{err: context.Canceled})
	c.captureFailure(errWindowGone)
	c.captureFailure(errPrivacyBlocked)
	if m.anim.IsSad() || len(c.capabilities) != 0 {
		t.Fatal("ordinary restriction")
	}
	c.onResult(apiResult{err: &apiError{Kind: errKindOther, Detail: "HTTP 400 private"}})
	if !m.anim.IsSad() || strings.Contains(c.entries[c.choiceOwner()].text, "private") {
		t.Fatal("unsafe API hint")
	}
	c.hideAndResetIfIdle()
	if m.anim.IsSad() {
		t.Fatal("still sad after close")
	}
}

func TestFriendButtonsKeyPanel(t *testing.T) {
	c := hiddenChat(t)
	c.showSadError(errCodeKey401, "", "key")
	i := len(c.entries) - 1
	c.openKeyPanel(false)
	if !c.keyOpen || c.welcomeCanvasVisible() || getWindowLongPtr(c.hTranscript, gwlStyle)&wsVisible == 0 {
		t.Fatal("key panel or transcript hidden")
	}
	if len(c.entries) != i+1 || c.choiceOwner() != i || !strings.Contains(c.entries[i].text, errCodeKey401) ||
		len(c.entries[i].choices) != 2 || len(c.transcript.layout.bubbles[i].choiceRects) != 2 {
		t.Fatal("key error and buttons must remain last")
	}
}

func TestAttachHistoryStoreReadFailure(t *testing.T) {
	c := hiddenChat(t)
	broken := &historyStore{path: filepath.Join(t.TempDir(), "broken.json")}
	putFile(t, broken.path, "{")
	c.history = []chatMessage{{Role: "user", Content: "stale"}}
	c.modelHistory = c.history
	c.activeTurn, c.receipt = &undoTurn{}, &undoManifest{}
	seq := c.walSeq
	c.attachHistoryStore(broken)
	if c.historyStore != broken || c.sessionID != "" || c.history != nil || c.modelHistory != nil ||
		c.activeTurn != nil || c.receipt != nil || c.walSeq == seq || !strings.Contains(c.entries[len(c.entries)-1].text, errCodeStore01) {
		t.Fatal("initial read failure must block sends and clear session state")
	}

	good := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	id := good.startNewSession()
	mustOK(t, good.save([]chatMessage{{Role: "user", Content: "saved"}}))
	c.attachHistoryStore(good)
	turn, receipt := &undoTurn{}, &undoManifest{}
	c.activeTurn, c.receipt = turn, receipt
	c.attachHistoryStore(broken)
	if id == "" || c.historyStore != good || c.sessionID != id || c.activeTurn != turn || c.receipt != receipt ||
		len(c.history) != 1 || c.history[0].Content != "saved" || len(c.modelHistory) != 1 || c.modelHistory[0].Content != "saved" ||
		!strings.Contains(c.entries[len(c.entries)-1].text, errCodeStore01) {
		t.Fatal("failed switch must preserve the active session")
	}
}

func TestFriendNotePrivacy(t *testing.T) {
	old := i18n.Setting()
	defer i18n.SetLanguage(old)
	i18n.SetLanguage("ru")
	dir := t.TempDir()
	st := &settingsStore{path: filepath.Join(dir, "settings.json")}
	st.event("APP_START")
	now := time.Date(2026, 12, 28, 12, 34, 0, 0, time.Local)
	private := "sk-secret123456\npassword: hidden\nsomeone@example.org\n+7 999 111 22 33\nC:" + "\\Users\\SecretUser\\file.txt\nмой личный вопрос"
	note := buildFriendNote(friendNoteInfo{code: errCodeAPI500, store: st, component: private, now: now})
	for _, s := range []string{T("sad.note_title"), appVersion, "2026-12-28 12:34", "api", runtime.GOOS + "/" + runtime.GOARCH, "APP_START", errCodeAPI500} {
		if !strings.Contains(note, s) {
			t.Fatalf("missing %q in %q", s, note)
		}
	}
	for _, s := range []string{"sk-", "hidden", "someone", "999", "SecretUser", "личный", "Users"} {
		if strings.Contains(note, s) {
			t.Fatal("private data")
		}
	}
	dirty := note + "\n" + private
	if sanitizeFriendNote(dirty) != note {
		t.Fatal("unsafe export")
	}
	for i, name := range []string{"Отчёт-Китян-2026-12-28.txt", "Отчёт-Китян-2026-12-28-2.txt"} {
		path, err := saveFriendNote(filepath.Join(dir, "absent"), dir, dirty, now)
		mustOK(t, err)
		if path != filepath.Join(dir, name) {
			t.Fatal(path)
		}
		b, err := os.ReadFile(path)
		mustOK(t, err)
		if string(b) != crlf(note) {
			t.Fatal("file content changed")
		}
		if i == 0 {
			mustOK(t, os.WriteFile(path, []byte("original"), 0600))
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "Отчёт-Китян-2026-12-28.txt"))
	mustOK(t, err)
	if string(b) != "original" {
		t.Fatal("overwritten")
	}
}

func TestFriendCrashDialog(t *testing.T) {
	for _, yes := range []bool{false, true} {
		dir := t.TempDir()
		st := &settingsStore{path: filepath.Join(dir, "settings.json")}
		var asked, copied bool
		func() {
			defer recoverPanic(st, "main", func(code, note string) {
				if code != errCodeCrash01 || !strings.Contains(note, code) || strings.Contains(note, "Alice") || strings.Contains(note, "sk-") || strings.Contains(note, "boom") {
					t.Fatal("bad crash report")
				}
				crashDialog(code, note, dir, "", func(_ uintptr, msg, _ string, style uint32) uintptr {
					asked = true
					if style != mbYesNo|mbIconWarning || !strings.Contains(msg, code) {
						t.Fatal("bad prompt")
					}
					if yes {
						return idYes
					}
					return 7
				}, func(s string) bool { copied = s == note; return true })
			})
			panic("boom sk-secret123456 C:" + "\\Users\\Alice\\file.txt")
		}()
		files, err := filepath.Glob(filepath.Join(dir, "*.txt"))
		mustOK(t, err)
		if !asked || copied != yes || len(files) != map[bool]int{true: 1, false: 0}[yes] || st.recentEvents() != errCodeCrash01 {
			t.Fatal("crash handling")
		}
		if yes {
			b, err := os.ReadFile(files[0])
			mustOK(t, err)
			if !strings.Contains(string(b), errCodeCrash01) || strings.Contains(string(b), "Alice") || strings.Contains(string(b), "sk-") {
				t.Fatal("unsafe crash file")
			}
		}
	}
}

type panicTransport struct{}

func (panicTransport) RoundTrip(*http.Request) (*http.Response, error) { panic("private request") }
func TestFriendWorkerRecovery(t *testing.T) {
	c := hiddenChat(t)
	dir := t.TempDir()
	c.mascot.settings = &settingsStore{path: filepath.Join(dir, "settings.json")}
	c.mascot.anim = newAnimEngine(animEnv{})
	c.onAnimEvent = c.mascot.triggerAnimEvent
	c.ks = &keyStore{path: filepath.Join(dir, "key")}
	mustOK(t, c.ks.save("fixture"))
	c.client = &apiClient{endpoint: "http://127.0.0.1/", timeout: time.Second, hc: &http.Client{Transport: panicTransport{}}}
	setWindowText(c.hInput, "private draft")
	c.doSend()
	if !c.busy {
		t.Fatal("request did not start")
	}
	testPumpUntil(t, func() bool { return !c.busy })
	if getWindowText(c.hInput) != "private draft" || !c.mascot.anim.IsSad() || c.friendStore().recentEvents() != errCodeCrash01 || len(c.entries[c.choiceOwner()].choices) != 2 {
		t.Fatal("failed recovery")
	}
	c.backgroundLocal("status.think", func() func() { panic("local") })
	testPumpUntil(t, func() bool {
		return c.friendStore().recentEvents() == errCodeCrash01+", "+errCodeCrash01 && strings.Contains(c.capabilities[c.entries[c.choiceOwner()].choices[0].Action].text, "\nlocal\n")
	})
}

func TestFriendLocaleExports(t *testing.T) {
	old := i18n.Setting()
	defer i18n.SetLanguage(old)
	for lang := range builtinLangNames {
		i18n.SetLanguage(lang)
		note := buildFriendNote(friendNoteInfo{code: errCodeNet01})
		if !strings.HasPrefix(note, T("sad.note_title")+"\n") || !strings.Contains(note, appVersion) || sanitizeFriendNote(note) != note {
			t.Errorf("%s: %q", lang, note)
		}
		name := T("sad.note_filename", "2026-12-28")
		if filepath.Base(name) != name || !strings.HasSuffix(name, "2026-12-28.txt") {
			t.Error(lang, name)
		}
	}
}
