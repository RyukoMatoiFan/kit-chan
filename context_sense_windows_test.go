package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextBoundary(t *testing.T) {
	e, d, _ := newLedger(t)
	w := windowInfo{"chrome.exe", "PRIVATE-TITLE", "Default"}
	var shell, uia, clip, recent int
	selected := filepath.Join(d, "q.txt")
	p := &senseProviders{
		active: func() (uintptr, windowInfo) { return 1, w },
		explorer: func(context.Context, uintptr) explorerContext {
			shell++
			return explorerContext{d, []string{selected, filepath.Join(d+"-outside", "test")}}
		},
		uia: func(context.Context, uintptr) string { uia++; return "Button " + strings.Repeat("x", 5000) },
		clipboard: func() string {
			clip++
			return "ok " + testCard + " код 123456 sms 9876 otp 4321 sk-example123 eyJhbGciOi.test.jwt password=hunter token=private api_key=foo"
		},
		recent: func(context.Context, *undoEngine, string) []recentHint {
			recent++
			return []recentHint{{"hint.pdf", "exists"}}
		},
	}
	client, requests := localModel(t, func(int) (int, string) { return 200, okReply("done") })
	r := newFSAgentRunner(client, e)
	r.senses = p
	run := func(q string) string {
		out, err := r.Run(context.Background(), evalRequest(q))
		mustOK(t, err)
		wire := decodeRequest(t, requests, false)
		if len(wire.Messages) != 2 || string(wire.Messages[0].Content) != `"fixed"` || wire.Messages[1].Role != "user" || strings.Contains(out.UpdatedHistory[1].Content, "activeApp") {
			t.Fatal("context escaped last user")
		}
		body := string(wire.Messages[1].Content)
		if strings.Contains(body, w.Title) {
			t.Fatal("title leaked")
		}
		return body
	}
	for _, q := range []string{"привет", "«это тут» «скопировала» «куда делся»", "методика"} {
		if !strings.Contains(run(q), "Chrome") {
			t.Fatal("app missing")
		}
	}
	for _, bad := range []windowInfo{{"KeePassXC.exe", "vault", "Default"}, {"1Password.exe", "vault", "Default"}, {"chrome.exe", "Инкогнито", "Default"}, {"msedge.exe", "InPrivate", "Default"}, {"chrome.exe", "СберБанк Онлайн", "Default"}, {"firefox.exe", "Т-Банк", "Default"}, {"chrome.exe", "MetaMask", "Default"}, {"explorer.exe", "ВТБ Онлайн", "Default"}} {
		w = bad
		if strings.Contains(run("куда делся тут буфер"), "activeApp") {
			t.Fatal("private app")
		}
	}
	if shell+uia+clip+recent != 0 {
		t.Fatal(shell, uia, clip, recent)
	}
	w = windowInfo{"explorer.exe", "PRIVATE-TITLE", "Default"}
	scope := &mutationScope{text: "это тут"}
	nav := &turnNavigation{}
	got := r.sense(context.Background(), evalRequest(scope.text), scope, nav)
	if !strings.Contains(got, "selection TrustUser") || !strings.Contains(got, "visible TrustUntrusted") || !nav.tainted || len(got) > 4096 || len(scope.selected) != 1 || scope.selected[0] != selected || !scope.allows(e.Policy, fsArguments{Path: selected}) || scope.allows(e.Policy, fsArguments{Path: filepath.Join(d, "e.txt")}) {
		t.Fatal("trust or scope")
	}
	got = run("скопировал из буфера")
	if !strings.Contains(got, "clipboard TrustUntrusted") || !strings.Contains(got, "[redacted]") {
		t.Fatal("missing clipboard")
	}
	for _, secret := range []string{testCard, "123456", "9876", "4321", "example123", "eyJ", "hunter", "private", "foo"} {
		if strings.Contains(got, secret) {
			t.Error("redaction failed")
		}
	}
	if !strings.Contains(run("потеряла документ"), "hint.pdf") || shell != 1 || uia != 1 || clip != 1 || recent != 1 {
		t.Fatal(shell, uia, clip, recent)
	}
}
