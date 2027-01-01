//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// Windows normally puts t.TempDir under LocalAppData, which must stay
// denied even with an explicit allowlist. Keep fixtures on the repo volume.
var testRemote atomic.Bool

func TestMain(m *testing.M) {
	remoteActive = testRemote.Load
	checkLockingAppsFunc = func(string) ([]string, error) { return nil, nil }
	recyclePathFunc = os.Remove // Test fixtures only. Never invoke the desktop shell in tests.
	if tmpDir := os.TempDir(); !validLocalPath(tmpDir) || deniedPath(tmpDir) || insidePath(tmpDir, os.Getenv("LOCALAPPDATA")) {
		path, err := filepath.Abs(".private/tmp/file-tests")
		if err != nil {
			panic(err)
		}
		if err = os.MkdirAll(path, 0700); err != nil {
			panic(err)
		}
		if err = os.Setenv("TMP", path); err != nil {
			panic(err)
		}
		if err = os.Setenv("TEMP", path); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	colorRenderer.Close()
	_ = os.Stdout.Sync()
	_ = os.Stderr.Sync()
	// On Windows, ExitProcess kills background COM/WinRT/Direct2D threads before
	// DllMain(DLL_PROCESS_DETACH), which can deadlock test teardown in both -race
	// and CGO_ENABLED=0 runs after testing.M.Run() has already reported all results.
	h, _, _ := kernel32.NewProc("GetCurrentProcess").Call()
	kernel32.NewProc("TerminateProcess").Call(h, uintptr(code))
	os.Exit(code)
}

// Exercise the same native approval path as the chat. The raw dispatcher
// must reject even well-formed mutations without a card.
func dispatchWithApproval(t *testing.T, tools fsTools, call toolCall) (chatMessage, error) {
	t.Helper()
	ctx := context.Background()
	msg, err := tools.Execute(ctx, call)
	if mutationSize(call) == 0 {
		return msg, err
	}
	if err == nil {
		t.Fatal("unconfirmed mutation")
	}
	r := newFSAgentRunner(nil, tools.Engine)
	var card agentOutcome
	if err = r.pauseMutation(&card, call, undoStep{}, 0, nil); err != nil {
		return msg, err
	}
	_, err = r.resolveConfirmation(ctx, card.ConfirmationID, "", true)
	return msg, err
}

func TestFSToolsDispatch(t *testing.T) {
	e, d, _ := newLedger(t)
	tools := fsTools{Engine: e}
	path := func(name string) string { return filepath.Join(d, name) }
	invoke := func(name string, args any) (string, error) {
		t.Helper()
		raw, err := json.Marshal(args)
		mustOK(t, err)
		msg, err := dispatchWithApproval(t, tools, toolCall{ID: "test", Type: "function", Function: toolFunction{Name: name, Arguments: string(raw)}})
		if msg.Role != "tool" || msg.ToolCallID != "test" || msg.Name != name {
			t.Fatal("missing tool metadata")
		}
		return msg.Content, err
	}
	defs := harnessFSToolDefs()
	names := map[string]bool{}
	for _, def := range defs {
		if def.Type != "function" || !json.Valid(def.Function.Parameters) || names[def.Function.Name] {
			t.Fatal("bad tool schema")
		}
		names[def.Function.Name] = true
	}
	if len(names) != 11 {
		t.Fatal(names)
	}
	run := func(name string, args any) string {
		t.Helper()
		if !names[name] {
			t.Fatal(name)
		}
		delete(names, name)
		s, err := invoke(name, args)
		mustOK(t, err)
		return s
	}
	putFile(t, path(".env"), "secret")
	putFile(t, path("card.txt"), "4111111111111111")
	putFile(t, path("a/b/c/d/found.txt"), "yes")
	putFile(t, path("a/b/c/d/e/deeper.txt"), "no")
	putFile(t, filepath.Join(d+"-outside", "escape.txt"), "no")
	search := path("search")
	mustOK(t, os.Mkdir(search, 0700))
	makeJunction(t, filepath.Join(search, "link"), d+"-outside")
	folders := run("list_allowed_folders", map[string]any{})
	if !strings.Contains(folders, filepath.Base(d)) {
		t.Fatal(folders)
	}
	list := run("list_folder", map[string]string{"path": d})
	if !strings.Contains(list, "card.txt") || strings.Contains(list, ".env") || strings.Contains(list, "link") {
		t.Fatal(list)
	}
	found := run("find_files", map[string]any{"path": d, "pattern": "*.txt", "depth": 4})
	if !strings.Contains(found, "found.txt") || strings.Contains(found, "deeper") || strings.Contains(found, "escape") {
		t.Fatal(found)
	}
	if s := run("read_text_file", map[string]string{"path": path("card.txt")}); s != "[redacted]" {
		t.Fatal("unsafe read")
	}
	for _, name := range []string{".env", "large.txt", "binary.txt"} {
		if name == "large.txt" {
			putFile(t, path(name), strings.Repeat("x", maxToolText+1))
		}
		if name == "binary.txt" {
			putFile(t, path(name), "a\x00b")
		}
		_, err := invoke("read_text_file", map[string]string{"path": path(name)})
		wantError(t, err, errPrivacyBlocked)
	}
	if s := run("pc_diagnostics", map[string]bool{"network": false}); s == "" {
		t.Fatal("empty diagnostics")
	}
	if s := run("suggest_safe_action", map[string]string{"action": actionOpenWiFi}); !strings.Contains(s, actionOpenWiFi) {
		t.Fatal(s)
	}
	_, err := invoke("suggest_safe_action", map[string]string{"action": "reveal_file", "path": path("card.txt")})
	mustOK(t, err)
	for name, args := range map[string]any{
		"suggest_safe_action": map[string]string{"action": "ms-settings:arbitrary"},
		"find_files":          map[string]any{"path": d, "pattern": "*", "depth": 5},
		"pc_diagnostics":      map[string]string{"endpoint": "untrusted"},
		"edit_text_file":      map[string]string{"path": path("e.txt")},
		"unknown":             map[string]string{},
	} {
		if _, err = invoke(name, args); err == nil {
			t.Fatal(name)
		}
	}
	putFile(t, path("e.txt"), "\uFEFFold\r\n")
	work := path("mutations")
	mustOK(t, os.Mkdir(work, 0700))
	for _, name := range []string{"e.txt", "m.txt", "q.txt"} {
		mustOK(t, os.Rename(path(name), filepath.Join(work, name)))
	}
	d = work
	before := tree(t, d)
	run("create_file", map[string]string{"path": path("fresh.txt"), "text": "hello"})
	run("create_folder", map[string]string{"path": path("created")})
	run("move_or_rename_files", map[string]any{"moves": []fileMove{{path("m.txt"), path("dest.txt")}}})
	run("quarantine_files", map[string]any{"paths": []string{path("q.txt")}})
	run("edit_text_file", map[string]string{"path": path("e.txt"), "text": "new\n"})
	got := tree(t, d)
	if got["e.txt"] != "file:\uFEFFnew\r\n" || got["created"] != "dir" || got["q.txt"] != "" || got["dest.txt"] != before["m.txt"] {
		t.Fatal(got)
	}
	listTx, err := e.ListRecent(5)
	mustOK(t, err)
	if len(listTx) != 5 || len(names) != 0 {
		t.Fatal(names)
	}
	for _, m := range listTx {
		_, err = e.Restore(m.TxID)
		mustOK(t, err)
	}
	assertTree(t, d, before)
}

func TestFSToolsLimits(t *testing.T) {
	e, d, _ := newLedger(t)
	many := make([]undoOpSpec, 51)
	_, err := e.ExecuteBatch(many)
	wantError(t, err, errBatchLimit)
	p := filepath.Join(d, "large.bin")
	f, err := os.Create(p)
	mustOK(t, err)
	var n uint32
	mustOK(t, syscall.DeviceIoControl(syscall.Handle(f.Fd()), 0x900c4, nil, 0, nil, 0, &n, nil))
	mustOK(t, f.Truncate(maxBatchBytes))
	mustOK(t, f.Close())
	small := filepath.Join(d, "q.txt")
	_, err = e.ExecuteBatch([]undoOpSpec{{Kind: opQuarantine, SrcPath: small}, {Kind: opQuarantine, SrcPath: p}})
	wantError(t, err, errBatchLimit)
	if _, err = os.Stat(small); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

func TestFSToolsNoRemoval(t *testing.T) {
	for _, name := range []string{"fs_tools_windows.go", "undo_engine.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		mustOK(t, err)
		for _, imp := range f.Imports {
			if imp.Path.Value == "\"os/exec\"" {
				t.Fatal(name)
			}
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if sel.Sel.Name == "Remove" || sel.Sel.Name == "RemoveAll" && fn.Name.Name != "prune" {
						t.Fatal(name, fn.Name)
					}
				}
				return true
			})
		}
	}
}

func TestPrivacyToolMessages(t *testing.T) {
	raw := "4111111111111111"
	src := []chatMessage{{Role: "tool", Content: raw, ToolCalls: []toolCall{{Function: toolFunction{Arguments: raw}}}}}
	out := sanitizeOutgoingMessages(src)
	if src[0].Content != raw || src[0].ToolCalls[0].Function.Arguments != raw || out[0].Content != "[redacted]" || out[0].ToolCalls[0].Function.Arguments != "[redacted]" {
		t.Fatal("unsafe copy")
	}
}

func TestUndoResumePartialRestore(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	id := commitOps(t, e, ops)
	e.Hooks.CrashAfter = func(stage string, i int) error {
		if stage == "op_reverted" && i == 2 {
			return crashSignal
		}
		return nil
	}
	_, err := e.Restore(id)
	if !errors.Is(err, crashSignal) {
		t.Fatal(err)
	}
	e.Hooks = undoEngineHooks{}
	mustOK(t, e.RecoverIncomplete())
	assertTree(t, d, before)
}

func TestUndoBetweenSyscallAndWAL(t *testing.T) {
	for _, stage := range []string{"after_mutation", "after_revert"} {
		for i := 0; i < 5; i++ {
			t.Run(stage+"/"+string(rune('0'+i)), func(t *testing.T) {
				e, d, ops := newLedger(t)
				before := tree(t, d)
				e.Hooks.CrashAfter = func(s string, index int) error {
					if s == stage && i == index {
						return crashSignal
					}
					return nil
				}
				var err error
				if stage == "after_revert" {
					_, err = e.Restore(commitOps(t, e, ops))
				} else {
					_, err = e.ExecuteBatch(ops)
				}
				wantError(t, err, crashSignal)
				fresh := undoEngine{Policy: e.Policy}
				mustOK(t, fresh.RecoverIncomplete())
				mustOK(t, fresh.RecoverIncomplete())
				assertTree(t, d, before)
			})
		}
	}
}

func TestUndoPrevalidateAll(t *testing.T) {
	e, d, ops := newLedger(t)
	first := commitOps(t, e, ops[1:2])
	path := manifestPath(e, first)
	m := readManifest(t, path)
	m.State = txCaptured
	data, err := json.Marshal(m)
	mustOK(t, err)
	putFile(t, path, string(data))
	interrupted(t, e, ops[2:], "before_commit", -1)
	putFile(t, filepath.Join(filepath.Dir(path), "payload", "0"), "invalid")
	before := tree(t, filepath.Dir(d))
	wantError(t, e.RecoverIncomplete(), errManifestTampered)
	assertTree(t, filepath.Dir(d), before)
}

func TestPrivacyEscapedArguments(t *testing.T) {
	raw := "{\"text\":\"\\u0034111111111111111\",\"value\":4111111111111111,\"n\":123}"
	got := redactArguments(raw)
	if !json.Valid([]byte(got)) || strings.Count(got, "[redacted]") != 2 || !strings.Contains(got, "123") {
		t.Fatal("escaped arguments leaked")
	}
}

func TestPolicyRestartManager(t *testing.T) {
	_, d := fixture(t)
	p := filepath.Join(d, "closed.txt")
	putFile(t, p, "closed")
	_, err := CheckLockingApps(p)
	mustOK(t, err)
}

func TestResolveUserPathAliasesAndTraversal(t *testing.T) {
	root := t.TempDir()
	downloads := filepath.Join(root, "Downloads")
	desktop := filepath.Join(root, "Desktop")
	undo := filepath.Join(root, "undo")
	mustOK(t, os.MkdirAll(filepath.Join(downloads, "kit-chan-live-test"), 0700))
	mustOK(t, os.MkdirAll(desktop, 0700))
	putFile(t, filepath.Join(downloads, "kit-chan-live-test", "note.txt"), "hello")
	putFile(t, filepath.Join(root, "outside.txt"), "secret")

	e := &undoEngine{
		Policy: policyOptions{
			KnownFolders:            []string{desktop, downloads},
			UndoRoot:                undo,
			DisableRegistrySyncScan: true,
		},
	}
	tools := fsTools{Engine: e}
	invoke := func(name string, args any) (string, error) {
		t.Helper()
		raw, err := json.Marshal(args)
		mustOK(t, err)
		msg, err := dispatchWithApproval(t, tools, toolCall{ID: "alias", Type: "function", Function: toolFunction{Name: name, Arguments: string(raw)}})
		return msg.Content, err
	}

	// Logical roots (EN + RU + ~/ prefix) must resolve cleanly and hide host username prefix.
	for _, p := range []string{
		"Downloads\\kit-chan-live-test",
		"Загрузки\\kit-chan-live-test",
		"~/Downloads/kit-chan-live-test",
		"%USERPROFILE%\\Downloads\\kit-chan-live-test",
	} {
		out, err := invoke("list_folder", map[string]string{"path": p})
		mustOK(t, err)
		if !strings.Contains(out, "Downloads\\\\kit-chan-live-test\\\\note.txt") || strings.Contains(out, root) {
			t.Fatalf("alias %q returned unexpected output: %s", p, out)
		}
	}

	// Russian Desktop alias and create + move via logical paths must commit and undo cleanly.
	_, err := invoke("create_folder", map[string]string{"path": "Загрузки\\kit-chan-live-test\\Архив"})
	mustOK(t, err)
	_, err = invoke("move_or_rename_files", map[string]any{
		"moves": []fileMove{{
			From: "Загрузки\\kit-chan-live-test\\note.txt",
			To:   "Загрузки\\kit-chan-live-test\\Архив\\note.txt",
		}},
	})
	mustOK(t, err)
	if _, err := os.Stat(filepath.Join(downloads, "kit-chan-live-test", "Архив", "note.txt")); err != nil {
		t.Fatalf("moved file missing: %v", err)
	}
	if out, err := invoke("list_folder", map[string]string{"path": "Рабочий стол"}); err != nil || !strings.Contains(out, "Paths") {
		t.Fatalf("desktop alias failed: %v %s", err, out)
	}

	// Traversal and ADS attacks via logical aliases must still be strictly denied.
	for _, bad := range []string{
		"Downloads\\..\\outside.txt",
		"Загрузки\\kit-chan-live-test\\..\\..\\outside.txt",
		"Downloads\\kit-chan-live-test\\note.txt:ads",
	} {
		_, err := invoke("read_text_file", map[string]string{"path": bad})
		wantError(t, err, errPrivacyBlocked)
		_, err = invoke("quarantine_files", map[string]any{"paths": []string{bad}})
		wantError(t, err, errPolicyDenied)
	}
}

func TestOpenFolderSafeActionAndErrorKey(t *testing.T) {
	root := t.TempDir()
	desktop := filepath.Join(root, "Desktop")
	outside := filepath.Join(root, "Outside")
	mustOK(t, os.MkdirAll(desktop, 0700))
	mustOK(t, os.MkdirAll(outside, 0700))
	policy := policyOptions{
		KnownFolders:            []string{desktop},
		UndoRoot:                filepath.Join(root, "undo"),
		DisableRegistrySyncScan: true,
	}
	eng := &undoEngine{Policy: policy}
	tools := fsTools{Engine: eng}

	var explored string
	origExplore := shellExplore
	shellExplore = func(_ uintptr, dir string) error {
		explored = dir
		return nil
	}
	defer func() { shellExplore = origExplore }()

	origLang := i18n.Language()
	i18n.SetLanguage("ru")
	defer i18n.SetLanguage(origLang)

	for _, action := range []string{"open_folder", "reveal_file"} {
		explored = ""
		raw, _ := json.Marshal(map[string]string{"action": action, "path": desktop})
		msg, err := tools.Execute(context.Background(), toolCall{
			ID:       "1",
			Type:     "function",
			Function: toolFunction{Name: "suggest_safe_action", Arguments: string(raw)},
		})
		mustOK(t, err)
		if len(msg.localActions) != 1 || !strings.Contains(msg.localActions[0].label, "Открыть папку") {
			t.Fatalf("%s unexpected localActions: %+v", action, msg.localActions)
		}
		if err := msg.localActions[0].openFile(policy, 0); err != nil {
			t.Fatalf("%s openFile failed: %v", action, err)
		}
		if explored == "" {
			t.Fatalf("%s did not invoke shellExplore", action)
		}
	}

	// Directories must never be opened with kind="open" (only "explore").
	wantError(t, (localAction{kind: "open", path: desktop}).openFile(policy, 0), errPolicyDenied)

	// Disallowed folder must produce file_denied reason, never private window pause.
	raw, _ := json.Marshal(map[string]string{"action": "open_folder", "path": outside})
	_, err := tools.Execute(context.Background(), toolCall{
		ID:       "2",
		Type:     "function",
		Function: toolFunction{Name: "suggest_safe_action", Arguments: string(raw)},
	})
	wantError(t, err, errPrivacyBlocked)
	if key := privacyReasonKey(err); key != "agent.file_denied" {
		t.Fatalf("privacyReasonKey = %q, want agent.file_denied", key)
	}
}

func TestNavigationDirect(t *testing.T) {
	p, d := fixture(t)
	desktop := filepath.Join(d, "Desktop")
	file := filepath.Join(desktop, "report.pdf")
	putFile(t, file, "sample")
	p.KnownFolders = []string{desktop}
	tools := fsTools{Engine: &undoEngine{Policy: p}}
	explore, reveal, settings := shellExplore, shellReveal, shellOpenSettings
	defer func() { shellExplore, shellReveal, shellOpenSettings = explore, reveal, settings }()
	var got string
	shellExplore = func(_ uintptr, path string) error { got = "folder:" + path; return nil }
	shellReveal = func(path string) error { got = "file:" + path; return nil }
	shellOpenSettings = func(_ uintptr, path string) error { got = path; return nil }
	for _, tc := range []struct{ action, path, want string }{
		{"open_folder", "Desktop", "folder:" + desktop}, {"reveal_file", "Рабочий стол", "folder:" + desktop}, {"reveal_file", file, "file:" + file}, {actionOpenSound, "", "ms-settings:sound"},
	} {
		got = ""
		args := map[string]any{"action": tc.action, "execute": true}
		if tc.path != "" {
			args["path"] = tc.path
		}
		ctx := context.WithValue(context.Background(), navigationKey{}, &turnNavigation{})
		msg, err := tools.Execute(ctx, safetyCall(t, "suggest_safe_action", args))
		mustOK(t, err)
		if strings.Contains(msg.Content, filepath.Base(filepath.Dir(d))) {
			t.Fatal("path disclosed in tool result")
		}
		if got != tc.want || len(msg.localActions) != 0 || !strings.Contains(msg.Content, "\"executed\":true") {
			t.Fatal(tc, got, msg.Content)
		}
	}
	got = ""
	for _, args := range []map[string]any{{"action": "open_folder", "path": file}, {"action": "open_folder", "path": d}, {"action": "ms-settings:arbitrary"}} {
		args["execute"] = true
		_, err := tools.Execute(context.WithValue(context.Background(), navigationKey{}, &turnNavigation{}), safetyCall(t, "suggest_safe_action", args))
		if !errors.Is(err, errPolicyDenied) && !errors.Is(err, errPrivacyBlocked) {
			t.Fatal(args, err)
		}
	}
	wantError(t, executeWhitelistedSettingsAction(0, "ms-settings:arbitrary"), errPolicyDenied)
	if got != "" {
		t.Fatal(got)
	}
}

func TestNavigationLocales(t *testing.T) {
	for _, lang := range strings.Fields("de en es fr ja ko pt ru zh") {
		d := loadEmbeddedLocale(lang)
		if d["recent.focus_window"] == "" {
			t.Error(lang)
		}
		for k, uri := range map[string]string{"bluetooth": "bluetooth", "notifications": "notifications", "apps": "appsfeatures", "startup": "startupapps", "language": "regionlanguage", "microphone": "privacy-microphone", "camera": "privacy-webcam", "default_apps": "defaultapps", "power": "powersleep"} {
			spec := safeActionWhitelist["open_settings_"+k]
			if spec.SettingsURI != "ms-settings:"+uri || spec.LabelKey != "pchelp.action_"+k || d[spec.LabelKey] == "" {
				t.Error(lang, k)
			}
		}
		for _, key := range strings.Fields("prompt.chat_system prompt.harness prompt.pchelp_system") {
			for _, part := range []string{"suggest_safe_action", "execute: true", "execute: false", "list_open_windows", "[[CHOICE:"} {
				if !strings.Contains(d[key], part) || strings.Contains(d[key], "|ACTION:") {
					t.Error(lang, key, part)
				}
			}
		}
	}
}

func TestFindFilesMultiPatternAndBFS(t *testing.T) {
	e, d, _ := newLedger(t)
	tools := fsTools{Engine: e}
	putFile(t, filepath.Join(d, "a.jpg"), "1")
	putFile(t, filepath.Join(d, "b.PNG"), "2")
	putFile(t, filepath.Join(d, "sub", "c.heic"), "3")
	putFile(t, filepath.Join(d, "sub", "skip.txt"), "4")

	msg, err := tools.Execute(context.Background(), safetyCall(t, "find_files", map[string]any{
		"path":    d,
		"pattern": "*.jpg; *.png ; *.heic",
		"depth":   2,
	}))
	mustOK(t, err)
	for _, want := range []string{"a.jpg", "b.PNG", "c.heic"} {
		if !strings.Contains(msg.Content, want) {
			t.Fatalf("expected %s in %s", want, msg.Content)
		}
	}
	if strings.Contains(msg.Content, "skip.txt") {
		t.Fatalf("unexpected skip.txt in %s", msg.Content)
	}
	for _, bad := range []string{";;;", "*.jpg;../escape", "*.jpg;["} {
		if _, err := tools.Execute(context.Background(), safetyCall(t, "find_files", map[string]any{
			"path": d, "pattern": bad, "depth": 1,
		})); err == nil {
			t.Fatalf("expected invalid pattern %q to fail", bad)
		}
	}
}

func TestNestedRenameScope(t *testing.T) {
	p, d := fixture(t)
	from := filepath.Join(d, "Work", "report.docx")
	to := filepath.Join(d, "Work", "report_final.docx")
	move := func(src, dst string) fsArguments { return fsArguments{Moves: []fileMove{{From: src, To: dst}}} }
	for _, s := range []mutationScope{
		{text: "Переименуй это в report_final.docx", selected: []string{from}},
		{text: "Переименуй report.docx в report_final.docx", shown: []string{from}},
	} {
		if !s.allows(p, move(from, to)) {
			t.Fatal("nested rename denied")
		}
		if s.allows(p, fsArguments{Paths: []string{to}}) || s.allows(p, move(from, to+".bak")) || s.allows(p, move(from, filepath.Join(d, "Other", "report_final.docx"))) {
			t.Fatal("scope widened")
		}
	}
	s := mutationScope{text: "Переименуй это в «Archive»", selected: []string{d}}
	if s.allows(p, move(d, filepath.Join(filepath.Dir(d), "Archive"))) {
		t.Fatal("escaped policy root")
	}
}
