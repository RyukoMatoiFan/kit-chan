package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Overlay only the test builds. Observe the actual chat HWND after all startup
// hooks and before the normal message pump. No crash switch ships to users.
func TestUpdaterWindowsIntegration(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profile")
	exe := filepath.Join(profile, "Kit-chan.exe")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	mustOK(t, err)
	source, err := os.ReadFile("main.go")
	mustOK(t, err)
	hook := `maybeRunSelfTest(chat)
 if hasArg(os.Args,"--installed") && os.Getenv("KITCHAN_NO_UPDATE")=="1" {
 if m.canInstallLocal() || !updater.hasStagedUpdate(){os.Exit(4)}
 procDestroyWindow.Call(m.hwnd)
 return
 }
 if isWindowVisible(chat.hwnd){os.WriteFile(filepath.Join(appDataDir(),"visible"),[]byte("visible"),0600)}
 if hasArg(os.Args,"--updated") || hasArg(os.Args,"--rollback"){
 if hasArg(os.Args,"--rollback"){os.WriteFile(filepath.Join(appDataDir(),"restored"),[]byte("ok"),0600)}
 os.WriteFile(filepath.Join(appDataDir(),appVersion+"-started"),[]byte("started"),0600)
 if appVersion=="v1.0.2"{os.Exit(1)}
 procDestroyWindow.Call(m.hwnd)
 return
 }
 os.Exit(3)`
	mainPath, err := filepath.Abs("main.go")
	mustOK(t, err)
	replacement := filepath.Join(dir, "instrumented.go")
	putFile(t, replacement, strings.Replace(string(source), "maybeRunSelfTest(chat)", hook, 1))
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{mainPath: replacement}})
	mustOK(t, err)
	overlay := filepath.Join(dir, "overlay.json")
	mustOK(t, os.WriteFile(overlay, data, 0600))
	env := append(os.Environ(), "KITCHAN_DATA_DIR="+profile, "LOCALAPPDATA="+dir, "KITCHAN_STORE=", "KITCHAN_SELFTEST=", "KITCHAN_NO_UPDATE=0", "KITCHAN_ALLOW_MULTI=1", "KITCHAN_HEALTH_CONFIRM_MS=8000")
	build := func(path, v string) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-overlay", overlay, "-ldflags", "-H=windowsgui -X main.appVersion="+v+" -X main.updatePubKey="+hex.EncodeToString(pub), "-o", path, ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v %s", v, err, out)
		}
	}
	version := func(want string) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, "--version")
		cmd.Env = env
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != want {
			t.Fatalf("GUI --version = %q, %v, want %s", out, err, want)
		}
	}
	build(exe, "v1.0.0")
	version("v1.0.0")
	if resource, err := installedVersion(exe); err != nil || !validRelease(resource) {
		t.Fatal(resource, err)
	}
	st := &settingsStore{path: filepath.Join(profile, "settings.json")}
	var broken []byte
	for _, v := range []string{"v1.0.1", "v1.0.2"} {
		candidate := filepath.Join(dir, "candidate.exe")
		build(candidate, v)
		b, err := os.ReadFile(candidate)
		mustOK(t, err)
		broken = b
		writeStagedTestBinary(t, exe, v, b, priv)
		if v == "v1.0.1" {
			// Close normally with updates disabled, then boot from the same signed files.
			_, err := st.update(func(s *appSettings) {
				s.FirstRunSeen = true
				s.AutostartOptOut = true
			})
			mustOK(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			cmd := exec.CommandContext(ctx, exe, "--installed")
			cmd.Env = append(env, "KITCHAN_NO_UPDATE=1")
			err = cmd.Run()
			cancel()
			mustOK(t, err)
			if s := st.load(); s.Autostart || !s.AutostartOptOut {
				t.Fatal("installed launch overrode autostart opt-out")
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, exe)
		cmd.Env = env
		err = cmd.Run()
		cancel()
		mustOK(t, err)
		event := "UPDATE_APPLIED"
		if v == "v1.0.2" {
			event = "UPDATE_ROLLBACK"
		}
		deadline := time.Now().Add(20 * time.Second)
		for {
			_, started := os.Stat(filepath.Join(profile, v+"-started"))
			_, helperErr := os.Stat(exe + helperSuffix)
			if started == nil && strings.Contains(st.recentEvents(), event) && (os.IsNotExist(helperErr) || os.Remove(exe+helperSuffix) == nil) {
				if _, err := os.Stat(filepath.Join(profile, "restored")); v != "v1.0.2" || err == nil {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s timeout: %s", v, st.recentEvents())
			}
			time.Sleep(50 * time.Millisecond)
		}
		version("v1.0.1")
		if _, err = os.Stat(filepath.Join(profile, "visible")); !os.IsNotExist(err) {
			t.Fatal("chat opened")
		}
		if _, err = os.Stat(exe + ".new.manifest.sig"); !os.IsNotExist(err) {
			t.Fatal("signature left behind")
		}
		if v == "v1.0.1" {
			if len(st.load().RolledBackVersions) != 0 {
				t.Fatal("normal exit rolled back")
			}
		} else {
			if _, err = os.Stat(exe + ".bad"); err != nil {
				t.Fatal(err)
			}
		}
	}
	sum := sha256.Sum256(broken)
	raw := []byte(fmt.Sprintf(`{"version":"v1.0.2","sha256":"%x"}`, sum))
	var downloads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			w.Write(raw)
		case "/manifest.sig":
			w.Write(ed25519.Sign(priv, raw))
		case "/Kit-chan.exe":
			downloads.Add(1)
		default:
			var release githubRelease
			for _, name := range []string{"manifest.json", "manifest.sig", "Kit-chan.exe"} {
				release.Assets = append(release.Assets, githubAsset{Name: name, BrowserDownloadURL: "http://" + r.Host + "/" + name})
			}
			json.NewEncoder(w).Encode(release)
		}
	}))
	defer server.Close()
	u := newAppUpdater(updaterConfig{ExePath: exe, CurrentVersion: "v1.0.1", PubKey: hex.EncodeToString(pub), ReleasesURL: server.URL, AllowHTTPForTest: true, Store: st})
	if r := u.CheckAndStage(context.Background(), true, nil); r.State != updateStateBlocked || downloads.Load() != 0 {
		t.Fatal(r, downloads.Load())
	}
}
