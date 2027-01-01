package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWindowCaptureScope(t *testing.T) {
	mr := rect{-500, -50, 0, 500}
	frame := rect{-180, 20, 0, 100}
	snap := &uiSnapshot{WindowRect: rect{-180, 20, 50, 100}, PasswordRects: []rect{{-140, 20, -110, 100}}, Elements: []uiElement{{ID: 1, IsEnabled: true, Rect: rect{-100, 20, -65, 80}}}}
	calls := 0
	mask := func(r rect) ([]rect, error) {
		if r != frame {
			t.Fatal(r)
		}
		calls++
		if calls == 1 {
			return []rect{{-200, 20, -150, 100}}, nil
		}
		return []rect{{-30, 20, 30, 100}}, nil
	}
	read := func(r rect) (*image.RGBA, error) {
		if r != frame {
			t.Fatal(r)
		}
		img := image.NewRGBA(image.Rect(0, 0, int(r.w()), int(r.h())))
		draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
		return img, nil
	}
	data, err := captureWindowFrame(snap, mr, true, read, mask, func(_ *uiSnapshot, r rect) error {
		if r != mr {
			t.Fatal(r)
		}
		return nil
	})
	mustOK(t, err)
	img, err := jpeg.Decode(bytes.NewReader(data))
	mustOK(t, err)
	if img.Bounds() != image.Rect(0, 0, 180, 80) || calls != 2 {
		t.Fatal(img.Bounds(), calls)
	}
	for _, x := range []int{10, 55, 80, 170, 130} {
		r, _, _, _ := img.At(x, 0).RGBA()
		if (r > 32768) != (x == 130) {
			t.Error(x, r)
		}
	}
}

func TestRemoteRATRussianCatalog(t *testing.T) {
	for _, n := range strings.Fields("RuDesktop assistant safib RMS rutserv rfusclient LiteManager romserver romviewer AnyViewer Getscreen HopToDesk Splashtop ScreenConnect NetSupport client32 remoting_host QuickAssist") {
		if !remoteProcess(n+".EXE") || !remotePattern.MatchString(n+".exe") {
			t.Error(n)
		}
	}
	for _, n := range []string{"Ассистент Сафиб", "Remote Utilities", "Chrome Remote Desktop"} {
		if !remotePattern.MatchString(n) {
			t.Error(n)
		}
	}
	if remoteProcess("assistantNotes.exe") || classifyWindowSafety(windowInfo{"notepad.exe", "Ассистент по работе — Assistant", "Default"}) != WindowSafe {
		t.Fatal("ordinary assistant")
	}
	e, _, _ := newLedger(t)
	testRemote.Store(true)
	defer testRemote.Store(false)
	wantError(t, e.RecoverIncomplete(), errRemote)
	if e.view().health != StoreHealthReadOnly {
		t.Fatal("remote write enabled")
	}
	testRemote.Store(false)
	mustOK(t, e.allowMutation())
	if e.view().health != StoreHealthReady {
		t.Fatal("still locked")
	}
}

func TestRedactSMSCodesAndAccounts(t *testing.T) {
	for _, v := range []string{"код 1234", "пароль: 12345678", "12345 — пин", "Code is 123456", "OTP 1234", "SMS: 1234", "СМС 1234", "код подтверждения 1234", "40817810099910004312", "30101810400000000225", "user+1@example.org", "СНИЛС 12345678901", "snils: 12345678901"} {
		got := RedactOutgoingText(v)
		if !strings.Contains(got, "[redacted]") || strings.ContainsAny(got, "0123456789@") {
			t.Error(v, got)
		}
	}
	for _, v := range []string{"2026-12-28 v1.2.3456", "order 12345678", "12345678901", "штрихкод 12345"} {
		if RedactOutgoingText(v) != v {
			t.Error(v)
		}
	}
}

func TestPrivateRussianNameCaseInsensitive(t *testing.T) {
	for _, s := range []string{"Пароли.docx", "Паспорт.jpg", "Выписка.pdf", "ИНН.txt", "Полис.doc", "Договор.pdf"} {
		if !privateRussianName.MatchString(s) {
			t.Error(s)
		}
	}
	if privateRussianName.MatchString("длинный.txt") {
		t.Fatal("matched substring")
	}
}

func TestControlRiskBoundariesAndTranslate(t *testing.T) {
	for _, s := range []string{"Formats", "Regional format", "Перевести страницу", "Перевести страницу на русский", "Перевести на английский", "Перевести на …", "Payment options", "Buyers", "Sender"} {
		if controlRisk(s) != riskNormal {
			t.Error(s)
		}
	}
	for _, s := range []string{"Format", "Pay", "Перевести", "Перевести деньги", "Перевести средства", "Перевести на карту", "Купить", "Buy", "Отправить", "Send", "Разрешить", "Allow", "Получить выплату", "Получить компенсацию"} {
		if controlRisk(s) != riskBlock {
			t.Error(s)
		}
	}
	call := safetyCall(t, "highlight_ui_element", map[string]any{"snapshot_id": "s", "element_id": 1, "hint_text": "Продиктуйте код из SMS"})
	_, err := (&uiTools{}).Execute(context.Background(), call)
	wantError(t, err, errDangerousControl)
}

func TestScamHomoglyphsAndIDN(t *testing.T) {
	if !nearSite("банк", "банж") || !nearSite("сбер", "сбре") || nearSite("банк", "банкнота") {
		t.Fatal("rune distance")
	}
	if unicodeHost("xn--sberbnk-6fg.ru") != "sberbаnk.ru" {
		t.Fatal("IDN")
	}
	for _, h := range []string{"sberbаnk.ru", "gоsuslugi.ru", "xn--sberbnk-6fg.ru"} {
		if domainReason(h) != "scam.similar" {
			t.Error(h, domainReason(h))
		}
	}
}

func TestNoviceAlwaysConfirmAndCancelReport(t *testing.T) {
	e, d, ops := newLedger(t)
	for _, q := range []string{"Что такое файл?", "Что такое папка?", "What is a file?"} {
		if detectTask(q).intent != "" {
			t.Error(q)
		}
	}
	if detectTask("Найди скачанный файл").intent != "files" {
		t.Fatal("action")
	}
	before := tree(t, d)
	call := safetyCall(t, "edit_text_file", map[string]string{"path": ops[1].SrcPath, "text": "edited"})
	r := newFSAgentRunner(safetyModel(t, "done", []toolCall{call}), e)
	ctx := context.Background()
	out, err := r.Run(ctx, agentRequest{APIKey: "fixture", SessionID: "s", UserText: "edit"})
	mustOK(t, err)
	if out.ConfirmationID == "" || out.LastTx != nil || !strings.Contains(out.editDiff, "original:e.txt") || !strings.Contains(out.editDiff, "edited") {
		t.Fatal(out.Reply, out.editDiff)
	}
	for _, m := range out.UpdatedHistory {
		if strings.Contains(m.Content, "original:e.txt") {
			t.Fatal("preview exposed")
		}
	}
	assertTree(t, d, before)
	out, err = r.resolveConfirmation(ctx, out.ConfirmationID, "s", true)
	mustOK(t, err)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.applyResult(apiResult{outcome: out, err: context.Canceled})
	entry := c.entries[c.latestKit()]
	if entry.turn == nil || entry.turn.FileCount != 1 || entry.text != T("chat.cancelled_changes", 1, 0) || cancelledTurn(agentOutcome{TurnID: "other"}, entry.turn) != nil {
		t.Fatal(entry.text)
	}
	mustOK(t, r.RewindTurn(entry.turn))
	assertTree(t, d, before)
}

func TestRecyclePackageAtomicityFaultInjection(t *testing.T) {
	e, d, ops := newLedger(t)
	m, err := e.ExecuteBatch(ops[:2])
	mustOK(t, err)
	orig, remote := recyclePathFunc, remoteActive
	defer func() { recyclePathFunc = orig; remoteActive = remote }()
	checks := 0
	var attempts []string
	remoteActive = func() bool { checks++; return false }
	root := e.dir(".init-" + m.TxID)
	recyclePathFunc = func(path string) error {
		attempts = append(attempts, filepath.Base(path))
		if readManifest(t, filepath.Join(root, m.TxID, "manifest.json")).State != txRecycling {
			t.Fatal("missing durable phase")
		}
		if len(attempts) == 2 {
			return errRecycle
		}
		return os.Rename(path, filepath.Join(d, "recycled-"+filepath.Base(path)))
	}
	wantError(t, e.pruneGroup([]string{m.TxID}), errRecycle)
	if checks != 3 || len(attempts) != 2 {
		t.Fatal(checks, attempts)
	}
	fresh := &undoEngine{Policy: e.Policy}
	mustOK(t, fresh.RecoverIncomplete())
	mustOK(t, fresh.RecoverIncomplete())
	// Quarantine, edit snapshot and ReplaceFile backup. Only the failed snapshot retries.
	if _, err = os.Stat(root); !os.IsNotExist(err) || strings.Join(attempts, ",") != "0,1,1,old_1" {
		t.Fatal(err, attempts)
	}
	if preRecycle(0, 0, 0) == 0 || preRecycle(0, 0x80, 0) != 0 {
		t.Fatal("permanent delete gate")
	}
}

func TestUpdaterHTTP404AndUIReady(t *testing.T) {
	if os.Getenv("KIT_TEST_HANG") == "1" {
		time.Sleep(time.Minute)
		return
	}
	dir := t.TempDir()
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	u := newAppUpdater(updaterConfig{CurrentVersion: "v1.0.0", PubKey: strings.Repeat("12", 32), ExePath: filepath.Join(dir, "kit.exe"), Store: &settingsStore{path: filepath.Join(dir, "settings.json")}, Client: srv.Client(), ReleasesURL: srv.URL, AllowHTTPForTest: true})
	if res := u.CheckAndStage(context.Background(), true, nil); res.State != updateStateError || res.Err == nil || !strings.Contains(res.Err.Error(), "404") {
		t.Fatal(res)
	}
	h, name, err := createReadyEvent()
	mustOK(t, err)
	defer syscall.CloseHandle(h)
	t.Setenv(readyEnv, name)
	if uiReady(h) {
		t.Fatal("premature ready")
	}
	signalUpdateReady()
	if !uiReady(h) {
		t.Fatal("ready lost")
	}
	t.Setenv("KIT_TEST_HANG", "1")
	cmd := exec.Command(os.Args[0], "-test.run=^TestUpdaterHTTP404AndUIReady$")
	if err := watchProcess(cmd, 300*time.Millisecond); !errors.Is(err, os.ErrDeadlineExceeded) || cmd.ProcessState == nil {
		t.Fatal(err)
	}
}

func TestSearchChallenge(t *testing.T) {
	for _, status := range []int{202, 301, 302} {
		s := offlineSearch(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/html" {
				t.Error("followed challenge")
			}
			w.Header().Set("Location", "/other")
			w.WriteHeader(status)
		})
		_, err := s.search(context.Background(), "help")
		wantError(t, err, errSearchUnavailable)
		if toolResult(toolCall{}, chatMessage{}, err).Content != T("search.unavailable") {
			t.Fatal(status)
		}
	}
}
