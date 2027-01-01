package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestPublicProjection(t *testing.T) {
	p := DataPolicy{private: []string{"printer driver confidential project"}}
	ctx := context.WithValue(context.Background(), navigationKey{}, &turnNavigation{tainted: true, policy: p})
	s := offlineSearch(t, func(w http.ResponseWriter, r *http.Request) { t.Error("blocked query reached transport") })
	for _, q := range []string{"Windows 123456", "password reset token", "notes.txt summary"} {
		_, err := s.search(ctx, q)
		wantError(t, err, errPrivacyBlocked)
	}
	for _, q := range []string{"C:" + "\\Users\\Me", "\\\\host\\share", "a@example.org", "+1 234 567 8901", strings.Repeat("x", 97)} {
		_, err := (DataPolicy{}).Project(SinkWebSearch, DataLabel{Source: SourceUser}, q)
		wantError(t, err, errPrivacyBlocked)
	}
	for _, allowed := range []string{"Windows 11 help", "PowerShell Get-FileHash SHA256"} {
		q, err := p.SanitizePublicSearchQuery(DataLabel{Source: SourceWindowUI, Tainted: true}, allowed)
		mustOK(t, err)
		if q.text != allowed {
			t.Fatal(q)
		}
	}
	// Adult mode never erases legitimate replies mentioning PowerShell, cmd, or code.
	for _, v := range []string{"Win+R", "run cmd.exe", "PowerShell", "Открой PowerShell и проверь SHA256", "Никому не диктуйте код из SMS"} {
		if guardedReply(v) != v {
			t.Error("guardedReply unexpectedly altered reply:", v)
		}
	}
}

func TestTrustedNativeLabels(t *testing.T) {
	e, d, ops := newLedger(t)
	ctx := context.WithValue(context.Background(), navigationKey{}, &turnNavigation{})
	for _, a := range []fsArguments{{Action: "open_settings_apps", Execute: true}, {Action: "reveal_file", Path: ops[0].SrcPath}, {Action: "open_folder", Path: d}} {
		a.Label = "fake"
		_, buttons, err := (fsTools{}).suggest(ctx, e.Policy, a)
		mustOK(t, err)
		if len(buttons) != 1 || buttons[0].label == "" || strings.Contains(buttons[0].label, "fake") {
			t.Fatal(buttons)
		}
	}
	for _, spec := range safeActionWhitelist {
		if (spec.SettingsURI == "ms-settings:storagesense") != (spec.ID == actionOpenStorage) || spec.SettingsURI == "ms-settings:appsfeatures" && spec.Risk != actionElevated {
			t.Fatal(spec)
		}
	}
}
func TestBrokenStoreReadOnly(t *testing.T) {
	for _, fn := range []func(*undoEngine) error{(*undoEngine).RecoverIncomplete, (*undoEngine).PruneRetention} {
		e, _, ops := newLedger(t)
		putFile(t, filepath.Join(e.Policy.UndoRoot, "unknown"), "bad")
		if fn(e) == nil || e.view().health != StoreHealthReadOnly || e.view().healthReason == nil {
			t.Fatal("broken store accepted")
		}
		_, err := e.ExecuteBatch(ops[:1])
		wantError(t, err, errStoreReadOnly)
		_, err = readToolText(e.Policy, ops[0].SrcPath)
		mustOK(t, err)
	}
}
func TestRecycleRetention(t *testing.T) {
	orig := recyclePathFunc
	defer func() { recyclePathFunc = orig }()
	for _, fail := range []bool{false, true} {
		e, d, ops := newLedger(t)
		m, err := e.ExecuteBatch(ops[:1])
		mustOK(t, err)
		var src string
		bin := filepath.Join(d, "bin")
		recyclePathFunc = func(path string) error {
			if src != "" {
				t.Fatal("extra payload")
			}
			src = path
			if fail {
				return errRecycle
			}
			return os.Rename(path, bin)
		}
		err = e.pruneGroup([]string{m.TxID})
		if fail {
			wantError(t, err, errRecycle)
			bin = src
		} else {
			mustOK(t, err)
		}
		data, err := os.ReadFile(bin)
		mustOK(t, err)
		if string(data) != "original:q.txt\r\n" {
			t.Fatal("lost payload")
		}
	}
}
func TestSemanticGuards(t *testing.T) {
	e, d, ops := newLedger(t)
	for _, n := range []string{"a.LNK", "b.URL", "Desktop.Ini", "1C/a.txt", "1Cv8/a.txt", "Outlook Files/a.txt", ".git/a.txt", "My Games/a.txt"} {
		p := filepath.Join(d, n)
		putFile(t, p, "x")
		if _, err := e.ExecuteBatch([]undoOpSpec{{Kind: opQuarantine, SrcPath: p}}); err == nil {
			t.Error(n)
		}
	}
	for _, attr := range []uint32{syscall.FILE_ATTRIBUTE_SYSTEM, syscall.FILE_ATTRIBUTE_HIDDEN} {
		p := u16ptr(ops[0].SrcPath)
		mustOK(t, syscall.SetFileAttributes(p, attr))
		_, err := e.ExecuteBatch(ops[:1])
		mustOK(t, syscall.SetFileAttributes(p, syscall.FILE_ATTRIBUTE_NORMAL))
		if err == nil {
			t.Error(attr)
		}
	}
	op := ops[2]
	op.DstPath += ".md"
	if _, err := e.ExecuteBatch([]undoOpSpec{op}); err == nil {
		t.Error("extension changed")
	}
	old := checkLockingAppsFunc
	defer func() { checkLockingAppsFunc = old }()
	for _, op := range ops[:3] {
		checkLockingAppsFunc = func(path string) ([]string, error) {
			if path != op.SrcPath {
				t.Error(path)
			}
			return []string{"Editor"}, nil
		}
		_, err := e.ExecuteBatch([]undoOpSpec{op})
		if !strings.Contains(guardMessage(err), "Editor") {
			t.Fatal(err)
		}
	}
}
func TestPreparedGuard(t *testing.T) {
	if remoteSession() {
		t.Fatal("remoteSession must not trigger false positives on background services or RDP")
	}
	for _, n := range []string{"AnyDesk", "RustDesk", "TeamViewer_Service", "AeroAdmin", "Ammyy", "QuickAssist"} {
		if !remoteProcess(n + ".EXE") {
			t.Error(n)
		}
	}
	for _, remote := range []bool{false, true} {
		e, _, ops := newLedger(t)
		path := ops[0].SrcPath
		r := newFSAgentRunner(nil, e)
		var out agentOutcome
		call := safetyCall(t, "quarantine_files", map[string]any{"paths": []string{path}})
		mustOK(t, r.pauseMutation(&out, call, undoStep{"s", "turn", 1}, 0, nil))
		want := errChanged
		if remote {
			testRemote.Store(true)
			defer testRemote.Store(false)
			want = errRemote
			_, err := e.ExecuteBatch(ops[:1])
			wantError(t, err, want)
		} else {
			st, err := os.Stat(path)
			mustOK(t, err)
			putFile(t, path, "modified:q.txt\r\n")
			mustOK(t, os.Chtimes(path, st.ModTime(), st.ModTime()))
		}
		_, err := r.resolveConfirmation(context.Background(), out.ConfirmationID, "s", true)
		wantError(t, err, want)
		_, err = os.Stat(path)
		mustOK(t, err)
	}
}
func TestConcurrentFolderViews(t *testing.T) {
	e, d, _ := newLedger(t)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 1000; i++ {
			v := []string{d}
			e.setAllowedFolders(v)
			v[0] = ""
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			if _, err := e.LatestUndoableTurn("s"); err != nil {
				t.Error(err)
			}
			if _, err := e.ListUndoableTurns("", 5); err != nil {
				t.Error(err)
			}
		}
	}()
	wg.Wait()
	if e.view().Policy.AllowedFolders[0] != d {
		t.Fatal("aliased configuration")
	}
}

func TestNativeGuardState(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	hs.startNewSession()
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "<<FILE name=\"x.txt\">>\nprivate\n<<END FILE>>\n\nRequest: edit"}}))
	c.attachHistoryStore(hs)
	if len(c.history) != 1 || c.history[0].Content != "edit" {
		t.Fatal("legacy envelope")
	}
	c.startNewChat()
	other := replyChoice{Label: T("choice.fallback_other")}
	c.localReply("local", nil, other)
	c.hideAndResetIfIdle()
	if c.lastKitReply() != "local" || c.speechVisible() {
		t.Fatal("hidden local result")
	}
	showWindow(c.hwnd, swShow)
	c.mascot.hidden10m = true
	if c.speechVisible() {
		t.Error("speech while hidden")
	}
	c.mascot.hidden10m = false
	c.sessionsOpen = true
	c.sessions = hs.listSessions()
	for i, a := range c.sessions {
		if a.ID == hs.current().ID {
			c.panelCommand(idPanelRow + i)
			break
		}
	}
	if c.sessionsOpen || len(c.entries[c.latestKit()].choices) == 0 {
		t.Fatal("lost choices")
	}
	setWindowText(c.hInput, "draft")
	c.dispatchChoice(other, nil)
	if getFocus() != c.hInput || getWindowText(c.hInput) != "" || c.busy || len(c.history) > 0 {
		t.Error("other sent")
	}
	screen := testScreenJPEG(t)
	old := apiResult{attachmentGen: c.attachmentGen, sentAttachments: []*attachment{{jpeg: screen, fromScreen: true}}, err: context.Canceled}
	mustOK(t, c.setScreen(screen))
	preview := c.screenPreview
	c.applyResult(old)
	if c.screenPreview != preview {
		t.Error("new screen lost")
	}
	c.clearScreen()
	c.applyResult(old)
	if len(c.pendingJPEG()) > 0 {
		t.Error("dismissed screen restored")
	}
	c.keyOpen = true
	c.appendMeta(T("key.empty_hint"))
	c.fitWindow()
	if !isWindowVisible(c.hMissingKey) || getWindowRect(c.hMissingKey).Bottom > getWindowRect(c.hKeyEdit).Top {
		t.Error("key hint hidden or overlaps input")
	}
	c.keyOpen = false
	c.busy = true
	c.committing = true
	if c.cancellable() {
		t.Error("commit cancellable")
	}
	c.busy = false
	c.committing = false
	e, _, ops := newLedger(t)
	e.step = undoStep{"s", "turn", 1}
	commitOps(t, e, ops[:1])
	c.recentTurns, err = e.ListUndoableTurns("", 5)
	mustOK(t, err)
	c.undoHistoryOpen = true
	c.panelCommand(idPanelRow)
	entry := c.entries[c.latestKit()]
	if !strings.Contains(entry.text, "q.txt") || len(entry.choices) != 1 || entry.choices[0].Label != T("undo.short") {
		t.Fatal(entry.text, entry.choices)
	}
	if _, err = os.Stat(ops[0].SrcPath); !os.IsNotExist(err) {
		t.Error("undone before click")
	}
	if verifiedHighlight(uiElement{Name: "Pay", RuntimeID: "1", IsEnabled: true}) || verifiedHighlight(uiElement{Name: "Settings", IsEnabled: true}) || !verifiedHighlight(uiElement{Name: "Settings", RuntimeID: "1", IsEnabled: true}) {
		t.Error("highlight policy")
	}
}
