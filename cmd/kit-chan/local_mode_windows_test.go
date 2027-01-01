package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineLocalDetectTaskWithoutKey(t *testing.T) {
	c := chatWindow{runner: &agentRunner{}}
	for q, want := range map[string]string{"нет звука": "no_sound", "пропал интернет": "no_wifi", "нет вайфая": "no_wifi", "принтер не печатает": "printer_issue", "мало места": "low_disk", "сделай шрифт побольше": "larger_text", "текст крупнее": "larger_text", "найди скачанный документ": "files", "где мой файл": "files", "это не обман?": "scam", "проверь сообщение на обман": "scam", "открой браузер": "open_app", "открой калькулятор": "open_app", "открой телеграм": "open_app"} {
		if got := detectTask(q).intent; got != want || !c.localRequest(q) {
			t.Error(q, got)
		}
	}
	for _, q := range []string{"что такое файл?", "открой калькулятор /c", "переименуй файл", "напиши статью про звук"} {
		if c.localRequest(q) {
			t.Error(q)
		}
	}
	ui := hiddenChat(t)
	ui.runner = &agentRunner{}
	ui.resetConversation()
	setWindowText(ui.hInput, "это не обман? AnyDesk")
	if ui.keyOpen || ui.privacyLabel() != T("privacy.local") {
		t.Fatal("offline startup")
	}
	ui.doSend()
	testPumpUntil(t, func() bool { return ui.latestKit() >= 0 })
	if ui.keyOpen || ui.busy || len(ui.modelHistory) != 0 || getWindowText(ui.hInput) != "" {
		t.Fatal("local request reached key or AI path")
	}
	setWindowText(ui.hInput, "напишите письмо")
	ui.doSend()
	if !ui.keyOpen || !ui.pendingSend {
		t.Fatal("missing cloud setup")
	}
}
func TestAppLauncherCatalogAndSafety(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range appCatalog {
		if seen[a.id] || requestedApp("open "+a.id) != a.id {
			t.Error(a.id)
		}
		seen[a.id] = true
	}
	if len(seen) != 16 {
		t.Fatal(seen)
	}
	root := t.TempDir()
	exe := filepath.Join(root, "calc.exe")
	putFile(t, exe, "fixture")
	for path, want := range map[string]bool{exe: true, exe + " /c": false, exe + ":ads": false, root + "\\" + "..\\calc.exe": false, filepath.Join(t.TempDir(), "calc.exe"): false, "\\\\server\\calc.exe": false} {
		if trustedApp(path, "calc.exe", []string{root}) != want {
			t.Error(path)
		}
	}
	if _, err := parseFSArgs(toolFunction{Name: "open_app", Arguments: "{\"app\":\"calculator\",\"args\":\"/c\"}"}); err == nil {
		t.Fatal("arguments accepted")
	}
	if _, err := (fsTools{Engine: &undoEngine{}}).Execute(context.Background(), toolCall{Function: toolFunction{Name: "open_app", Arguments: "{\"app\":\"cmd\"}"}}); !errors.Is(err, errToolArgs) {
		t.Fatal(err)
	}
}
func TestPerVolumeUndoEngineSecondVolume(t *testing.T) {
	e, d, ops := newLedger(t)
	other := d + "-outside"
	root := filepath.Join(filepath.Dir(d), ".kitchan-undo-test")
	primary := e.Policy.UndoRoot
	e.Policy.AllowedFolders = []string{other}
	e.Policy.volumeRoot = func(path string) string {
		if insidePath(path, other) {
			return root
		}
		return primary
	}
	a, err := e.ExecuteBatch(ops[1:2])
	mustOK(t, err)
	file := filepath.Join(other, "note.txt")
	putFile(t, file, "initial")
	b, err := e.ExecuteBatch([]undoOpSpec{{Kind: opEditFile, SrcPath: file, NewContent: []byte("new")}})
	mustOK(t, err)
	if _, err = os.Stat(filepath.Join(root, b.TxID)); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(primary, b.TxID)); !os.IsNotExist(err) {
		t.Fatal("wrong root")
	}
	if err = e.RecoverIncomplete(); err != nil {
		t.Fatal(err)
	}
	list, err := e.ListRecent(0)
	mustOK(t, err)
	turns, err := e.ListUndoableTurns("", 0)
	mustOK(t, err)
	if len(list) != 2 || len(turns) != 2 {
		t.Fatal(len(list), len(turns))
	}
	_, err = e.ExecuteBatch([]undoOpSpec{{Kind: opMoveRename, SrcPath: file, DstPath: filepath.Join(d, "other.txt")}})
	if !errors.Is(err, errCrossVolume) {
		t.Fatal(err)
	}
	_, err = e.RestoreTurn(b.TxID)
	mustOK(t, err)
	data, err := os.ReadFile(file)
	mustOK(t, err)
	if string(data) != "initial" {
		t.Fatal("restore")
	}
	_, err = e.Restore(a.TxID)
	mustOK(t, err)
	if verifyStoreACL(d) == nil {
		t.Fatal("inherited ACL accepted")
	}
}
func TestFixedWelcomeStarterOrderAndNoGDIEmoji(t *testing.T) {
	c := chatWindow{starterHits: map[string]int{"family": 900}}
	for i, it := range c.orderedWelcomeStarters() {
		if it.key != []string{"files", "scam", "screen", "sort", "more"}[i] {
			t.Fatal(it)
		}
	}
	c.welcomeMore = true
	a := c.orderedWelcomeStarters()
	if len(a) != 6 || a[4].key != "pc_help" || a[5].key != "family" {
		t.Fatal(a)
	}
	for _, lang := range expectedBuiltinLocales {
		for k, s := range loadEmbeddedLocale(lang) {
			for _, r := range s {
				if r >= 0x1f300 && r <= 0x1faff || r >= 0x2600 && r <= 0x27bf || r == 0xfe0f {
					t.Error(lang, k, r)
				}
			}
		}
	}
}
func TestErrorMappingHumanReadable(t *testing.T) {
	for _, err := range []error{errCrossVolume, errSyncRootBlocked, errHardLinkBlocked, errWindowGone, errHighlightUnverified, errDangerousControl, errPolicyDenied, errRemote, errUIAUnavailable, (&apiClient{}).httpErrorMsg(401, ""), (&apiClient{}).httpErrorMsg(402, ""), (&apiClient{}).httpErrorMsg(429, ""), &apiError{Kind: errKindNetwork}} {
		msg := humanError(fmt.Errorf("wrapped: %w", err))
		if len([]rune(msg)) < 20 || strings.Contains(msg, "%!") {
			t.Error(err, msg)
		}
	}
}
func TestAllLocalesKeyParity(t *testing.T) {
	en := loadEmbeddedLocale("en")
	for _, lang := range expectedBuiltinLocales {
		loc := loadEmbeddedLocale(lang)
		if len(loc) != len(en) {
			t.Error(lang, len(loc))
		}
		for k := range en {
			if strings.TrimSpace(loc[k]) == "" {
				t.Error(lang, k)
			}
		}
	}
}

func TestPartialSearchAndCloudButtons(t *testing.T) {
	e, d, _ := newLedger(t)
	a := fsArguments{Query: "nothing_like_this", searchBudget: 1}
	msg, buttons, err := recentResult(context.Background(), e, a)
	mustOK(t, err)
	if msg != T("recent.partial") || len(buttons) != 1 || buttons[0].search == nil {
		t.Fatal(msg, buttons)
	}
	msg, _, err = recentResult(context.Background(), e, *buttons[0].search)
	mustOK(t, err)
	if msg != T("recent.empty") {
		t.Fatal(msg)
	}
	e.Policy.SyncRoots = []string{d}
	call := safetyCall(t, "create_file", map[string]string{"path": filepath.Join(d, "cloud.txt"), "text": "sample"})
	r := newFSAgentRunner(safetyModel(t, "done", []toolCall{call}), e)
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", SessionID: "s", UserText: "create"})
	mustOK(t, err)
	if out.Reply != T("guard.sync") || out.ConfirmationID != "" || len(out.localActions) != 2 || out.localActions[0].label != T("guard.show_folder") || out.localActions[0].kind != "reveal" || out.localActions[1].kind != "family" {
		t.Fatal(out.Reply, out.localActions)
	}
}

func TestLocalFileQueries(t *testing.T) {
	c := chatWindow{runner: &agentRunner{}}
	for input, want := range map[string]string{"Найди файл отчёт": "отчёт", "Где мой документ паспорт": "паспорт", "Find file budget.xlsx": "budget.xlsx", "Найди «отчёт» пожалуйста": "отчёт", "Find file \"Tax 2025\" please": "Tax 2025", "найди файл": "", "find recent files": "", T("start.find"): ""} {
		if !c.localRequest(input) || localTask(input) != "files" || localFileQuery(input) != want {
			t.Errorf("%q => %q", input, localFileQuery(input))
		}
	}
}
func TestLocalUnicodeScamCue(t *testing.T) {
	if got := localScamBody("İS THİS A SCAM? ПрИвет"); got != "ПрИвет" {
		t.Fatal(got)
	}
}
func TestVendorAppRoots(t *testing.T) {
	local, roaming := t.TempDir(), t.TempDir()
	t.Setenv("LocalAppData", local)
	t.Setenv("AppData", roaming)
	for path, want := range map[string]bool{filepath.Join(local, "Yandex/YandexBrowser/Application/browser.exe"): true, filepath.Join(roaming, "Telegram Desktop/Telegram.exe"): true, filepath.Join(roaming, "Zoom/bin/Zoom.exe"): true, filepath.Join(local, "Viber/Viber.exe"): true, filepath.Join(local, "WhatsApp/WhatsApp.exe"): true, filepath.Join(local, "Temp/Telegram.exe"): false, filepath.Join(roaming, "evil/Telegram.exe"): false} {
		putFile(t, path, "fixture")
		id := map[string]string{"browser.exe": "yandex", "Telegram.exe": "telegram", "Zoom.exe": "zoom", "Viber.exe": "viber", "WhatsApp.exe": "whatsapp"}[filepath.Base(path)]
		if trustedApp(path, filepath.Base(path), appRoots(id)) != want {
			t.Error(path)
		}
	}
}
func TestScamESIASubdomain(t *testing.T) {
	for host, want := range map[string]string{"indonesia.travel": "", "polynesia.com": "", "esia-gosuslugi.ru": "scam.similar"} {
		if got := domainReason(host); got != want {
			t.Error(host, got)
		}
	}
}
func TestRecycleRemoteMidBatch(t *testing.T) {
	old, remote := recyclePathFunc, remoteActive
	defer func() { recyclePathFunc = old; remoteActive = remote }()
	d := t.TempDir()
	putFile(t, filepath.Join(d, "a"), "a")
	b := filepath.Join(d, "b")
	putFile(t, b, "b")
	n := 0
	remoteActive = func() bool { return n > 0 }
	recyclePathFunc = func(path string) error { n++; return os.Remove(path) }
	wantError(t, recyclePackage(d), errRemote)
	if _, err := os.Stat(b); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

func TestReleaseDefaults(t *testing.T) {
	res, err := os.ReadFile(filepath.Join("..", "..", "tools", "mkres", "main.go"))
	mustOK(t, err)
	if appVersion != "v1.5.1-dev" || !strings.Contains(string(res), "flag.String(\"version\", \"1.5.1\"") {
		t.Fatal("version mismatch")
	}
}
