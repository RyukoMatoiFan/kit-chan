package main

import (
	"context"
	"strings"
	"testing"
)

func TestScamSignals(t *testing.T) {
	for _, s := range []string{"xn--evil.ru", "gоogle.com", "sberbanк.ru", "sberbamk.ru", "gosuslugl.ru", "online.sberbank.ru.bad.com", "vbt.ru", "bank-login.example", "https://" + strings.Join([]string{"10", "1", "1", "1"}, ".") + ":8080/a", "AnyDesk", "RustDesk", "TeamViewer", "Ammyy", "AeroAdmin", "Supremo", "UltraViewer", "код из СМС", "продиктуйте код", "срочно", "безопасный счёт", "служба безопасности", "следователь", "центробанк", "заблокирован", "подтвердите перевод", "urgent", "SMS code", "safe account"} {
		if v, _ := checkScamSignals(s); v != scamAlert {
			t.Error(s)
		}
	}
	for _, h := range knownSites {
		if v, _ := checkScamSignals(h); v != scamCaution {
			t.Error(h)
		}
	}
	defer i18n.SetLanguage(i18n.Setting())
	for _, lang := range expectedBuiltinLocales {
		i18n.SetLanguage(lang)
		for _, s := range []string{"hello", "AnyDesk"} {
			_, r := checkScamSignals(s)
			for _, bad := range []string{"100%", "безопасно", "totally safe", "garantiert sicher", "完全安全", "絶対に安全", "완전히 안전", "totalmente seguro", "entièrement sûr"} {
				if strings.Contains(strings.ToLower(r), bad) {
					t.Fatal(lang, r)
				}
			}
		}
	}
}
func TestAddressOnly(t *testing.T) {
	for _, exe := range strings.Fields("chrome msedge firefox opera browser brave vivaldi") {
		w := windowInfo{Process: exe + ".exe", Title: "1Password — Sign in", Desktop: "Default"}
		if !browserAllowed(w) || classifyWindowSafety(w) == WindowSafe {
			t.Fatal(exe)
		}
		w.Desktop = "Winlogon"
		if browserAllowed(w) {
			t.Fatal("secure desktop")
		}
	}
	if addressControl(false, 50004, 0, 0, "urlbar-input", "") || addressControl(true, 50004, 1, 0, "urlbar-input", "") || addressControl(true, 50004, 0, 0, "other", "") || !addressControl(true, 50004, 0, 0, "urlbar-input", "") {
		t.Fatal("address gate")
	}
	if s := cleanBrowserURL("https://user:pass@example.org/help?secret=1#fragment"); s != "https://example.org/help" {
		t.Fatal(s)
	}
	if s := cleanBrowserURL(strings.Join([]string{"file://", "C:", "Users", "me"}, "/")); s != "" {
		t.Fatal(s)
	}
}
func TestScamToolFinal(t *testing.T) {
	e, _, _ := newLedger(t)
	call := safetyCall(t, "check_scam_signals", map[string]string{"text": "AnyDesk"})
	r := newFSAgentRunner(safetyModel(t, "100% безопасно", []toolCall{call}), e)
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "?"})
	mustOK(t, err)
	if !strings.Contains(out.Reply, T("scam.alert")) || strings.Contains(out.Reply, "100%") || len(out.localActions) != 2 || out.localActions[0].kind != "shared_code" || out.localActions[1].kind != "family" {
		t.Fatal(out.Reply)
	}
}
