//go:build windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

func TestAutostartOptOutRoundTrip(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	for _, optOut := range []bool{true, false} {
		_, err := st.update(func(s *appSettings) {
			s.Autostart, s.AutostartOptOut = !optOut, optOut
		})
		mustOK(t, err)
		raw, err := os.ReadFile(st.path)
		mustOK(t, err)
		if s := st.load(); s.AutostartOptOut != optOut || s.Autostart == optOut || strings.Contains(string(raw), `"autostart_opt_out"`) != optOut {
			t.Fatal("autostart preference did not round-trip")
		}
	}
}

func TestSettingsStoreAtomicAndDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	st := &settingsStore{path: path}

	// Missing file -> sensible defaults.
	s := st.load()
	if !s.LargeText {
		t.Fatal("default LargeText = false, want true")
	}
	if !s.F1Hotkey {
		t.Fatal("default F1Hotkey = false, want true")
	}
	if s.Language != "auto" {
		t.Fatalf("default Language = %q, want auto", s.Language)
	}
	if s.MascotX != nil || s.MascotY != nil {
		t.Fatal("default MascotX/Y should be nil")
	}

	// Save & round-trip.
	s.MascotX = int32Ptr(320)
	s.MascotY = int32Ptr(480)
	s.QuietMode = true
	s.LargeText = false
	s.Language = "ja"
	s.Autostart = true
	s.F1Hotkey = false
	s.UpdateETag = `"abc123"`
	s.LastUpdateCheck = "2026-12-25T10:00:00Z"
	s.PendingHealthFails = 1
	if err := st.save(s); err != nil {
		t.Fatalf("save: %v", err)
	}

	got := st.load()
	if got.MascotX == nil || *got.MascotX != 320 || got.MascotY == nil || *got.MascotY != 480 {
		t.Fatalf("mascot pos = (%v,%v), want (320,480)", got.MascotX, got.MascotY)
	}
	if !got.QuietMode || got.LargeText || got.Language != "ja" || !got.Autostart || got.F1Hotkey || got.UpdateETag != `"abc123"` || got.PendingHealthFails != 1 {
		t.Fatalf("roundtrip mismatch: %+v", got)
	}
	if got.lastUpdateCheckTime().IsZero() {
		t.Fatal("lastUpdateCheckTime failed to parse RFC3339")
	}

	// Corrupt JSON falls back cleanly to defaults.
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallback := st.load()
	if !fallback.LargeText || fallback.Language != "auto" {
		t.Fatalf("corrupt fallback = %+v", fallback)
	}

	// Non-ErrNotExist read error (e.g. path is a directory) must abort update() rather than overwrite.
	dirAsFile := filepath.Join(dir, "dir_as_settings")
	if err := os.Mkdir(dirAsFile, 0o755); err != nil {
		t.Fatal(err)
	}
	badSt := &settingsStore{path: dirAsFile}
	if _, err := badSt.update(func(s *appSettings) { s.QuietMode = true }); err == nil {
		t.Fatal("expected update() error when settings path is unreadable")
	}
}

func TestSettingsStoreConcurrentUpdates(t *testing.T) {
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.update(func(s *appSettings) {
				s.PendingHealthFails++
			})
			if err != nil {
				t.Errorf("concurrent update failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := st.load().PendingHealthFails; got != 16 {
		t.Fatalf("PendingHealthFails = %d, want 16", got)
	}
}

func TestAutostartRegistryRoundTrip(t *testing.T) {
	subKey := fmt.Sprintf(`Software\Kit-chan-Test-%d`, time.Now().UnixNano())
	valName := "Kit-chan-Test"
	t.Cleanup(func() {
		procRegDeleteKey.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16ptr(subKey))))
	})

	if isAutostartEnabledAt(subKey, valName) {
		t.Fatal("expected autostart false before setting")
	}
	fakeExe := filepath.Join(t.TempDir(), "Kit chan.exe")
	mustOK(t, os.WriteFile(fakeExe, []byte("test"), 0600))
	if err := setAutostartAt(subKey, valName, true, fakeExe); err != nil {
		t.Fatalf("enable autostart: %v", err)
	}
	if !isAutostartEnabledAt(subKey, valName) {
		t.Fatal("expected autostart true after enabling")
	}
	if err := setAutostartAt(subKey, valName, false, ""); err != nil {
		t.Fatalf("disable autostart: %v", err)
	}
	if isAutostartEnabledAt(subKey, valName) {
		t.Fatal("expected autostart false after disabling")
	}
}

func TestInstallLocalAndCOMShortcut(t *testing.T) {
	dir := t.TempDir()
	srcExe := filepath.Join(dir, "portable", "Kit-chan.exe")
	dstExe := filepath.Join(dir, "installed", "Kit-chan.exe")
	lnkPath := filepath.Join(dir, "desktop", "Kit-chan.lnk")

	if err := os.MkdirAll(filepath.Dir(srcExe), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("MZ-dummy-kitchan-exe")
	if err := os.WriteFile(srcExe, payload, 0o755); err != nil {
		t.Fatal(err)
	}

	if !canInstallLocal(srcExe, dstExe) {
		t.Fatal("canInstallLocal should be true for different paths")
	}
	if canInstallLocal(dstExe, dstExe) {
		t.Fatal("canInstallLocal should be false when already installed")
	}

	if err := installLocalFiles(srcExe, dstExe, lnkPath); err != nil {
		t.Fatalf("installLocalFiles: %v", err)
	}
	gotExe, err := os.ReadFile(dstExe)
	if err != nil || string(gotExe) != string(payload) {
		t.Fatalf("copied exe mismatch: err=%v len=%d", err, len(gotExe))
	}
	lnkData, err := os.ReadFile(lnkPath)
	if err != nil {
		t.Fatalf("shortcut missing: %v", err)
	}
	// Shell Link binary format header starts with HeaderSize = 0x0000004C.
	if len(lnkData) < 76 || lnkData[0] != 0x4C || lnkData[1] != 0x00 || lnkData[2] != 0x00 || lnkData[3] != 0x00 {
		t.Fatalf("invalid .lnk header (len=%d)", len(lnkData))
	}
}

func TestRetentionSaveBounds(t *testing.T) {
	st := settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	for days, want := range map[int]int{0: 1, -10: 1, 365: 365, 366: 365} {
		mustOK(t, st.save(appSettings{UndoRetentionDays: days}))
		raw, err := os.ReadFile(st.path)
		mustOK(t, err)
		if !strings.Contains(string(raw), fmt.Sprintf(`"undo_retention_days": %d`, want)) {
			t.Fatal(string(raw))
		}
	}
}

func TestAgentModePersistence(t *testing.T) {
	st := settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	mustOK(t, os.WriteFile(st.path, []byte(`{"large_text":true}`), 0600))
	s := st.load()
	if s.ThinkingMode != "auto" || s.WebSearchMode != "auto" || s.PCToolsDisabled {
		t.Fatal("legacy defaults")
	}
	c := chatWindow{saveModes: func(m agentModes) error {
		_, err := st.update(func(s *appSettings) {
			s.ThinkingMode, s.WebSearchMode, s.PCToolsDisabled = m.thinking, m.web, m.pcDisabled
		})
		return err
	}}
	c.changeMode(idThinking)
	if c.modes.thinking != "fast" {
		t.Fatal(c.modes)
	}
	c.changeMode(idThinking)
	c.changeMode(idWebSearch)
	c.changeMode(idPCTools)
	s = st.load()
	if s.ThinkingMode != "deep" || s.WebSearchMode != "off" || !s.PCToolsDisabled || !s.LargeText {
		t.Fatal("settings not persisted")
	}
	c.changeMode(idThinking)
	if c.modes.thinking != "auto" {
		t.Fatal(c.modes)
	}
}
