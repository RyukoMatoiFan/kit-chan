package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func temporaryRun(t *testing.T) string {
	sub := fmt.Sprintf(`Software\Kit-chan-Test-%d`, time.Now().UnixNano())
	t.Cleanup(func() { procRegDeleteKey.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16ptr(sub)))) })
	return sub
}
func TestAutostartChecksRealPath(t *testing.T) {
	sub := temporaryRun(t)
	exe := filepath.Join(t.TempDir(), "A B.exe")
	mustOK(t, setAutostartAt(sub, autostartValueName, true, exe))
	if isAutostartEnabledAt(sub, autostartValueName) {
		t.Fatal("missing executable")
	}
	putFile(t, exe, "exe")
	if !isAutostartEnabledAt(sub, autostartValueName, strings.ToUpper(exe)) || isAutostartEnabledAt(sub, autostartValueName, exe+"2") {
		t.Fatal("path comparison")
	}
	mustOK(t, writeRun(sub, autostartValueName, fmt.Sprintf("%q --other", exe)))
	if isAutostartEnabledAt(sub, autostartValueName) {
		t.Fatal("unexpected arguments")
	}
}
func TestInstallLocalDowngradeGuardAndRollback(t *testing.T) {
	dir := t.TempDir()
	sub := temporaryRun(t)
	plan := localInstall{src: filepath.Join(dir, "src.exe"), dst: filepath.Join(dir, "dst.exe"), link: filepath.Join(dir, "A.lnk"), subKey: sub, version: "v1.1.0", readVersion: func(string) (string, error) { return "v1.2.0", nil }}
	putFile(t, plan.src, "new")
	putFile(t, plan.dst, "previous")
	putFile(t, plan.link, "original")
	mustOK(t, writeRun(sub, autostartValueName, "previous"))
	before := tree(t, dir)
	wantError(t, plan.run(), errDowngrade)
	assertTree(t, dir, before)
	plan.version = "v1.3.0"
	plan.launch = func(path string) error {
		if !isAutostartEnabledAt(sub, autostartValueName, path) {
			t.Fatal("autostart missing")
		}
		return os.ErrPermission
	}
	wantError(t, plan.run(), os.ErrPermission)
	assertTree(t, dir, before)
	if raw, err := readRun(sub, autostartValueName); err != nil || raw != "previous" {
		t.Fatal(raw, err)
	}
	plan.link = filepath.Join(plan.src, "broken.lnk")
	if plan.run() == nil {
		t.Fatal("bad shortcut accepted")
	}
	assertTree(t, dir, before)
}
func TestAutoInstallSkips(t *testing.T) {
	for _, arg := range []string{"--portable", "--apply-update", "--version", "--list-undo", "--restore", "--updated", "--rollback", "--installed", "isolated", "same"} {
		opts := autoInstallOptions{CurrentExe: "download.exe", TargetExe: "installed.exe", Args: []string{arg}, IsolatedTest: arg == "isolated"}
		if arg == "same" {
			opts.CurrentExe = "INSTALLED.exe"
		}
		if ok, err := autoInstallIfNeeded(opts); ok || err != nil {
			t.Fatal(arg, ok, err)
		}
	}
}

func TestAutoInstallLifecycle(t *testing.T) {
	for _, mode := range []string{"install", "optOut", "noDesktop", "newer", "newerLaunchError", "copyError", "launchError"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "Downloads", "Kit-chan.exe")
			dst := filepath.Join(dir, "Local", "Kit-chan.exe")
			desk := filepath.Join(dir, "Desktop")
			link := filepath.Join(desk, "Kit-chan.lnk")
			sub := temporaryRun(t)
			store := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
			newer := strings.HasPrefix(mode, "newer")
			fail := strings.HasSuffix(mode, "Error")
			if mode != "copyError" {
				putFile(t, src, "download")
			}
			if newer || fail {
				putFile(t, dst, "previous")
				putFile(t, link, "previous link")
				mustOK(t, writeRun(sub, autostartValueName, "previous"))
			}
			before := tree(t, dir)
			var calls string
			opts := autoInstallOptions{
				CurrentExe: src, TargetExe: dst, DesktopDir: desk, Store: store, SubKey: sub,
				AutostartOptOut: mode == "optOut", Version: "v1.2.1",
				ReadVersion: func(string) (string, error) {
					if newer {
						return "v1.3.0", nil
					}
					return "v1.2.0", nil
				},
				Release:   func() { calls += "release " },
				Reacquire: func() { calls += "reacquire " },
				Relaunch: func(path string, args ...string) error {
					calls += "launch "
					if path != dst || (newer && len(args) != 0) || (!newer && (len(args) != 1 || args[0] != "--installed")) {
						t.Fatal(path, args)
					}
					if fail {
						return os.ErrPermission
					}
					return nil
				},
			}
			if mode == "noDesktop" {
				opts.DesktopDir = ""
			}
			ok, err := autoInstallIfNeeded(opts)
			wantCalls, event := "release launch ", "AUTO_INSTALL_OK"
			if newer {
				event = "AUTO_INSTALL_LAUNCH_EXISTING"
			}
			if fail {
				event = "AUTO_INSTALL_FAILED"
				if mode == "copyError" {
					wantCalls = ""
				} else {
					wantCalls += "reacquire "
				}
			}
			if ok == fail || (err != nil) != fail || calls != wantCalls || store.recentEvents() != event {
				t.Fatal(ok, err, calls, store.recentEvents())
			}
			raw, err := readRun(sub, autostartValueName)
			mustOK(t, err)
			if newer || fail {
				assertTree(t, dir, before)
				if raw != "previous" {
					t.Fatal(raw)
				}
				return
			}
			for _, path := range []string{src, dst} {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != "download" {
					t.Fatal(path, err)
				}
			}
			if opts.AutostartOptOut && raw != "" || !opts.AutostartOptOut && !isAutostartEnabledAt(sub, autostartValueName, dst) {
				t.Fatal(raw)
			}
			if info, err := os.Stat(link); mode == "noDesktop" && !os.IsNotExist(err) || mode != "noDesktop" && (err != nil || info.Size() == 0) {
				t.Fatal("shortcut", err)
			}
		})
	}
}

func TestUninstallProtectsUndo(t *testing.T) {
	for _, mode := range []string{"restore", "desktop", "mixed", "unknown", "corrupt", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			e, d, ops := newLedger(t)
			root := filepath.Dir(e.Policy.UndoRoot)
			desk := t.TempDir()
			sub := temporaryRun(t)
			exe := filepath.Join(root, "Kit-chan.exe")
			link := filepath.Join(desk, "Kit-chan.lnk")
			putFile(t, exe, "exe")
			putFile(t, link, "link")
			mustOK(t, setAutostartAt(sub, autostartValueName, true, exe))
			putFile(t, filepath.Join(root, "key.dat"), "protected")
			putFile(t, filepath.Join(root, "history.json"), "history")
			batch := ops[:1]
			if mode == "mixed" {
				batch = ops[:2]
			}
			id := commitOps(t, e, batch)
			if mode == "conflict" {
				putFile(t, ops[0].SrcPath, "later")
			}
			if mode == "corrupt" {
				putFile(t, filepath.Join(e.dir(id), "manifest.json"), "broken")
			}
			if mode == "unknown" {
				putFile(t, filepath.Join(e.dir(id), "payload", "extra"), "keep")
			}
			plan := uninstallPlan{root, desk, sub, e, mode == "desktop", mode == "desktop", mode == "desktop", removeIfPresent}
			err := plan.run()
			if mode == "corrupt" || mode == "unknown" {
				if err == nil || !isAutostartEnabledAt(sub, autostartValueName, exe) {
					t.Fatal("unsafe cleanup")
				}
				if _, err = os.Stat(slot(e.dir(id), "", 0)); err != nil {
					t.Fatal(err)
				}
				return
			}
			mustOK(t, err)
			if isAutostartEnabledAt(sub, autostartValueName) {
				t.Fatal("run entry left")
			}
			for _, p := range []string{link, exe, e.Policy.UndoRoot} {
				if _, err = os.Stat(p); !os.IsNotExist(err) {
					t.Fatal(p, err)
				}
			}
			for _, p := range []string{"key.dat", "history.json"} {
				if _, err = os.Stat(filepath.Join(root, p)); os.IsNotExist(err) != (mode == "desktop") {
					t.Fatal(p, err)
				}
			}
			got := tree(t, d)
			if mode == "desktop" {
				got = tree(t, desk)
			}
			found := false
			for _, v := range got {
				if v == "file:original:q.txt\r\n" {
					found = true
				}
			}
			if !found {
				t.Fatal(got)
			}
			if mode == "mixed" && !strings.Contains(got["e.txt"], "edited") {
				t.Fatal("unrelated edit undone")
			}
			if mode == "conflict" && got["q.txt"] != "file:later" {
				t.Fatal("later writer overwritten")
			}
		})
	}
}
func TestAppLogRotationAndNoPII(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	st.event("APP_START")
	for i := 0; i < 4; i++ {
		mustOK(t, os.Truncate(st.logPath(), logLimit))
		st.event("UPDATE_STAGED")
	}
	for _, bad := range []string{"sk-private", "APP_START\nsecret", "C:" + "\\Users\\Example\\notes.txt", "message body"} {
		st.event(bad)
	}
	files, err := os.ReadDir(filepath.Dir(st.logPath()))
	mustOK(t, err)
	if len(files) != 3 {
		t.Fatal(files)
	}
	for _, suffix := range []string{"", ".1", ".2"} {
		raw, err := os.ReadFile(st.logPath() + suffix)
		mustOK(t, err)
		if len(raw) > logLimit || !strings.HasSuffix(strings.TrimRight(string(raw), "\x00"), " UPDATE_STAGED\n") {
			t.Fatal("untrusted data or invalid rotation")
		}
	}
	putFile(t, st.logPath(), "date secret\ndate APP_START\n")
	if st.recentEvents() != "APP_START, UPDATE_STAGED, UPDATE_STAGED" {
		t.Fatal("unsafe clipboard")
	}
}
func TestSettingsCorruptBackup(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	putFile(t, st.path, "{broken")
	if st.load().FirstRunSeen {
		t.Fatal("defaults")
	}
	_, err := st.update(func(s *appSettings) { s.FirstRunSeen = true })
	mustOK(t, err)
	b, err := os.ReadFile(st.path + ".corrupt")
	mustOK(t, err)
	if string(b) != "{broken" || st.recentEvents() != "SETTINGS_CORRUPT_BACKUP" {
		t.Fatal("backup missing")
	}
}
func TestKeyBalanceCheckGenerationAndNetworkError(t *testing.T) {
	c := hiddenChat(t)
	c.keyCheckGen = 2
	c.checkingKey = true
	n := len(c.entries)
	c.balanceResult(1, nil, &apiError{Kind: errKindInvalidKey})
	if !c.checkingKey || len(c.entries) != n {
		t.Fatal("stale result")
	}
	for _, err := range []error{errors.New("private"), &apiError{Kind: errKindNetwork}, &apiError{Kind: errKindServer}, &apiError{Kind: errKindTimeout}, &apiError{Kind: errKindParse}} {
		c.balanceResult(2, nil, err)
		n++
		if len(c.entries) != n || c.checkingKey || strings.Contains(c.entries[n-1].text, "private") || c.entries[n-1].text == "" {
			t.Fatal(err)
		}
	}
}

func TestReleasePanel(t *testing.T) {
	c := hiddenChat(t)
	m := mascot{hwnd: c.hwnd}
	title := fmt.Sprintf("Test-%d", time.Now().UnixNano())
	postMsg(c.hwnd, wmAppInvoke, stashUICall(func() {
		h, _, _ := procFindWindowW.Call(0, uintptr(unsafe.Pointer(u16ptr(title))))
		if h == 0 {
			t.Error("dialog not created")
			return
		}
		user32.NewProc("CheckDlgButton").Call(h, 10, 1)
		postMsg(h, wmCommand, 3, 0)
	}), 0)
	id, flags := m.panel(title, panelItem{0, panelText, 20, "Text"}, panelItem{10, panelCheck, 20, "Option"}, panelItem{12, panelRadio, 20, "Restore"}, panelItem{13, panelRadio, 20, "Desktop"}, panelItem{3, 0, 20, "OK"})
	if id != 3 || flags != 5 || m.modal {
		t.Fatal(id, flags)
	}
}

func TestWALFailureAfterMutation(t *testing.T) {
	for _, stage := range []string{"after_mutation", "before_commit"} {
		t.Run(stage, func(t *testing.T) {
			e, d, ops := newLedger(t)
			before := tree(t, d)
			var lock *os.File
			e.Hooks.CrashAfter = func(s string, _ int) error {
				if s == stage {
					files, err := filepath.Glob(filepath.Join(e.Policy.UndoRoot, "*", "manifest.json"))
					mustOK(t, err)
					lock, err = os.Open(files[0]) // Deny delete sharing during WAL replacement.
					mustOK(t, err)
				}
				return nil
			}
			_, err := e.ExecuteBatch(ops[:1])
			if lock == nil {
				t.Fatal("mutation not reached", err)
			}
			mustOK(t, lock.Close())
			if err == nil || e.view().health != StoreHealthReadOnly {
				t.Fatal("failed WAL did not block writes", err)
			}
			mustOK(t, e.RecoverIncomplete())
			assertTree(t, d, before)
			mustOK(t, e.rescueHeldFiles(""))
		})
	}
}

func TestUninstallCapturedDirectory(t *testing.T) {
	for _, extra := range []bool{false, true} {
		e, _, ops := newLedger(t)
		ctx, cancel := context.WithCancel(context.Background())
		e.Hooks.CrashAfter = func(stage string, _ int) error {
			if stage == "captured" {
				cancel()
			}
			return nil
		}
		_, err := e.ExecuteBatchContext(ctx, ops[4:])
		cancel()
		wantError(t, err, context.Canceled)
		files, err := filepath.Glob(filepath.Join(e.Policy.UndoRoot, "*", "manifest.json"))
		mustOK(t, err)
		if len(files) != 1 || readManifest(t, files[0]).State != txRolledBack || e.view().health != StoreHealthReady {
			t.Fatal("incomplete rollback")
		}
		witness := slot(filepath.Dir(files[0]), "new_", 0)
		info, err := os.Stat(witness)
		mustOK(t, err)
		if !info.IsDir() {
			t.Fatal(witness)
		}
		if extra {
			putFile(t, filepath.Join(witness, "foreign"), "keep")
		}
		plan := uninstallPlan{root: filepath.Dir(e.Policy.UndoRoot), desktop: t.TempDir(), subKey: temporaryRun(t), engine: e, removeExe: removeIfPresent}
		err = plan.run()
		if extra {
			wantError(t, err, errManifestTampered)
		} else {
			mustOK(t, err)
		}
	}
}

func TestInterruptedDrop(t *testing.T) {
	for _, mode := range []string{"recover", "rescue", "empty", "foreign"} {
		t.Run(mode, func(t *testing.T) {
			e, _, ops := newLedger(t)
			id := commitOps(t, e, ops[:2])
			drop := e.dir(".drop-" + id)
			mustOK(t, os.Rename(e.dir(id), drop))
			mustOK(t, os.Remove(slot(drop, "", 0)))
			if mode == "foreign" {
				putFile(t, filepath.Join(drop, "payload", "unknown"), "keep")
				wantError(t, e.RecoverIncomplete(), errManifestTampered)
				return
			}
			if mode == "empty" {
				tx := readManifest(t, filepath.Join(drop, "manifest.json"))
				files, err := transactionFiles(drop, &tx)
				mustOK(t, err)
				for _, path := range files[:len(files)-1] {
					mustOK(t, os.Remove(path))
				}
			}
			if mode != "rescue" {
				mustOK(t, e.RecoverIncomplete())
			}
			mustOK(t, e.rescueHeldFiles(t.TempDir()))
			if _, err := os.Stat(e.Policy.UndoRoot); !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}

func TestRescueNameCollisions(t *testing.T) {
	e, d, ops := newLedger(t)
	desk := t.TempDir()
	src := ops[0].SrcPath
	want := fixtureSnapshot(t, src)
	wantError(t, durableCopy(src, src, want), os.ErrExist)
	want.Size++
	wantError(t, durableCopy(src, filepath.Join(d, "copy.txt"), want), errChanged)
	batch := ops[:1:1]
	for i := 1; i <= 3; i++ {
		path := filepath.Join(d, fmt.Sprint(i), "q.txt")
		putFile(t, path, fmt.Sprint(i))
		batch = append(batch, undoOpSpec{Kind: opQuarantine, SrcPath: path})
	}
	commitOps(t, e, batch)
	mustOK(t, e.rescueHeldFiles(desk))
	for _, root := range []string{d, desk} {
		for path := range tree(t, root) {
			if strings.HasPrefix(filepath.Base(path), "copy-") {
				t.Fatal(path)
			}
		}
	}
	if got := len(tree(t, desk)); got != len(batch)+2 {
		t.Fatal(got)
	}
}

func TestStageRunningExeRemovalAndCleanup(t *testing.T) {
	installDir := filepath.Join(t.TempDir(), "Kit-chan")
	tempDir := t.TempDir()
	mustOK(t, os.MkdirAll(installDir, 0700))

	// Copy the currently running test binary into installDir and open a locked
	// handle on it (simulating a running EXE that cannot be unlinked directly,
	// while Windows allows renaming on the same volume).
	self, err := os.Executable()
	mustOK(t, err)
	exePath := filepath.Join(installDir, "Kit-chan.exe")
	mustOK(t, copyFileAtomic(self, exePath))

	staged, err := stageRunningExeRemoval(exePath, tempDir)
	mustOK(t, err)
	if !strings.HasPrefix(filepath.Base(staged), removedExePrefix) || !strings.HasSuffix(staged, removedExeSuffix) {
		t.Fatalf("unexpected staged name: %s", staged)
	}
	if !sameWindowsPath(filepath.Dir(staged), tempDir) {
		t.Fatalf("expected staged file in %s, got %s", tempDir, staged)
	}
	if _, err := os.Stat(exePath); !os.IsNotExist(err) {
		t.Fatalf("original exe should be gone: %v", err)
	}
	// Install directory is now empty and can be removed synchronously without PowerShell.
	mustOK(t, os.Remove(installDir))

	// Unrelated files in tempDir must never be touched by cleanupRemovedExeTemps.
	keep := filepath.Join(tempDir, "keep-me.exe")
	putFile(t, keep, "keep")
	cleanupRemovedExeTemps(tempDir)
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatalf("staged removed exe should be cleaned up: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("unrelated temp file was deleted: %v", err)
	}
}
