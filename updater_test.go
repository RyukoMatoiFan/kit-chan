package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v1.0.0-dev", "v1.0.0", -1},
		{"v1.0.0", "v1.0.1", -1},
		{"v1.0.1", "v1.0.0", 1},
		{"v1.2.0", "1.2.0", 0},
		{"v1.10.0", "v1.2.9", 1},
		{"v2.0.0-rc.1", "v2.0.0", -1},
		{"v1.0.0-rc.10", "v1.0.0-rc.2", 1},
		{"v1.0.0-rc.2", "v1.0.0-rc.10", -1},
	}
	for _, tc := range cases {
		if got := compareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("compareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestUpdaterSignedManifestAndETag304(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	newBinary := []byte("KIT-CHAN-V1.1.0-BINARY-CONTENT")
	sum := sha256.Sum256(newBinary)
	sumHex := hex.EncodeToString(sum[:])

	manifestBytes, _ := json.Marshal(updateManifest{
		Version:  "v1.1.0",
		SHA256:   sumHex,
		FileName: "Kit-chan.exe",
	})
	sigBytes := ed25519.Sign(priv, manifestBytes)

	var srv *httptest.Server
	var sawIfNoneMatch string
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			if inm := r.Header.Get("If-None-Match"); inm != "" {
				sawIfNoneMatch = inm
				if inm == `"etag-v1.1.0"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			w.Header().Set("ETag", `"etag-v1.1.0"`)
			rel := githubRelease{
				TagName: "v1.1.0",
				Assets: []githubAsset{
					{Name: "manifest.json", BrowserDownloadURL: srv.URL + "/manifest.json"},
					{Name: "manifest.sig", BrowserDownloadURL: srv.URL + "/manifest.sig"},
					{Name: "Kit-chan.exe", BrowserDownloadURL: srv.URL + "/Kit-chan.exe"},
				},
			}
			_ = json.NewEncoder(w).Encode(rel)
		case "/manifest.json":
			_, _ = w.Write(manifestBytes)
		case "/manifest.sig":
			_, _ = w.Write(sigBytes)
		case "/Kit-chan.exe":
			_, _ = w.Write(newBinary)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "Kit-chan.exe")
	if err := os.WriteFile(exePath, []byte("OLD-V1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := &settingsStore{path: filepath.Join(dir, "settings.json")}
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	u := newAppUpdater(updaterConfig{
		CurrentVersion:   "v1.0.0",
		PubKey:           hex.EncodeToString(pub),
		ExePath:          exePath,
		Store:            store,
		Client:           srv.Client(),
		ReleasesURL:      srv.URL + "/releases/latest",
		AllowHTTPForTest: true,
		Now:              func() time.Time { return now },
	})

	var notifiedVer string
	res := u.CheckAndStage(context.Background(), false, func(ver string) { notifiedVer = ver })
	if res.State != updateStateStaged || res.Version != "v1.1.0" {
		t.Fatalf("CheckAndStage = %+v, want staged v1.1.0", res)
	}
	if notifiedVer != "v1.1.0" {
		t.Fatalf("onDownloading ver = %q, want v1.1.0", notifiedVer)
	}
	gotNew, err := os.ReadFile(u.newExePath())
	if err != nil || string(gotNew) != string(newBinary) {
		t.Fatalf("staged .new mismatch: err=%v", err)
	}

	// Second auto check within 24h is skipped.
	now = now.Add(2 * time.Hour)
	res2 := u.CheckAndStage(context.Background(), false, nil)
	if res2.State != updateStateUpToDate {
		t.Fatalf("within 24h should skip, got %+v", res2)
	}

	// After 25h, auto check sends If-None-Match and handles 304 quietly.
	now = now.Add(25 * time.Hour)
	res3 := u.CheckAndStage(context.Background(), false, nil)
	if res3.State != updateStateUpToDate || sawIfNoneMatch != `"etag-v1.1.0"` {
		t.Fatalf("304 check = %+v, sawIfNoneMatch=%q", res3, sawIfNoneMatch)
	}
}

func TestUpdaterRejectsBadSignatureAndBadSHA(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, wrongPriv, _ := ed25519.GenerateKey(rand.Reader)
	bin := []byte("HELLO-NEW")
	sum := sha256.Sum256(bin)
	manifestBytes, _ := json.Marshal(updateManifest{
		Version:  "v1.2.0",
		SHA256:   hex.EncodeToString(sum[:]),
		FileName: "Kit-chan.exe",
	})
	badSig := ed25519.Sign(wrongPriv, manifestBytes)
	goodSig := ed25519.Sign(priv, manifestBytes)

	tamperBinary := false
	useBadSig := true
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v1.2.0",
				Assets: []githubAsset{
					{Name: "manifest.json", BrowserDownloadURL: srv.URL + "/manifest.json"},
					{Name: "manifest.sig", BrowserDownloadURL: srv.URL + "/manifest.sig"},
					{Name: "Kit-chan.exe", BrowserDownloadURL: srv.URL + "/Kit-chan.exe"},
				},
			})
		case "/manifest.json":
			_, _ = w.Write(manifestBytes)
		case "/manifest.sig":
			if useBadSig {
				_, _ = w.Write(badSig)
			} else {
				_, _ = w.Write(goodSig)
			}
		case "/Kit-chan.exe":
			if tamperBinary {
				_, _ = w.Write([]byte("TAMPERED-BINARY"))
			} else {
				_, _ = w.Write(bin)
			}
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "Kit-chan.exe")
	_ = os.WriteFile(exePath, []byte("OLD"), 0o755)

	u := newAppUpdater(updaterConfig{
		CurrentVersion:   "v1.0.0",
		PubKey:           hex.EncodeToString(pub),
		ExePath:          exePath,
		Client:           srv.Client(),
		ReleasesURL:      srv.URL + "/releases/latest",
		AllowHTTPForTest: true,
	})

	// Bad Ed25519 signature must be rejected.
	res := u.CheckAndStage(context.Background(), true, nil)
	if res.State != updateStateError || res.Err == nil || !strings.Contains(res.Err.Error(), "signature") {
		t.Fatalf("expected signature error, got %+v", res)
	}
	if u.hasStagedUpdate() {
		t.Fatal("staged file must not exist after bad signature")
	}

	// Good signature but tampered binary SHA-256 must be rejected.
	useBadSig = false
	tamperBinary = true
	res2 := u.CheckAndStage(context.Background(), true, nil)
	if res2.State != updateStateError || res2.Err == nil || !strings.Contains(res2.Err.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 error, got %+v", res2)
	}
	if u.hasStagedUpdate() {
		t.Fatal("staged file must not exist after SHA-256 mismatch")
	}
}

func TestUpdaterSignedKillSwitchRejectUnsignedAnd404(t *testing.T) {
	bin := []byte("FALLBACK-BINARY-V1.3.0")
	sum := sha256.Sum256(bin)
	sumHex := hex.EncodeToString(sum[:])

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	raw, _ := json.Marshal(updateManifest{Version: "v1.3.0", KillSwitch: true})
	mode := "kill"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "404":
			w.WriteHeader(http.StatusNotFound)
			return
		case "kill":
			switch r.URL.Path {
			case "/releases/latest":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName: "v1.3.0",
					Assets: []githubAsset{
						{Name: "manifest.sig", BrowserDownloadURL: srv.URL + "/manifest.sig"},
						{Name: "manifest.json", BrowserDownloadURL: srv.URL + "/manifest.json"},
					},
				})
			case "/manifest.json":
				w.Write(raw)
			case "/manifest.sig":
				w.Write(ed25519.Sign(priv, raw))
			}
		case "sums":
			switch r.URL.Path {
			case "/releases/latest":
				_ = json.NewEncoder(w).Encode(githubRelease{
					TagName: "v1.3.0",
					Assets: []githubAsset{
						{Name: "SHA256SUMS.txt", BrowserDownloadURL: srv.URL + "/SHA256SUMS.txt"},
						{Name: "Kit-chan.exe", BrowserDownloadURL: srv.URL + "/Kit-chan.exe"},
					},
				})
			case "/SHA256SUMS.txt":
				_, _ = w.Write([]byte(sumHex + "  Kit-chan.exe\n"))
			case "/Kit-chan.exe":
				_, _ = w.Write(bin)
			}
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "Kit-chan.exe")
	_ = os.WriteFile(exePath, []byte("OLD"), 0o755)
	_ = os.WriteFile(exePath+".new", []byte("STALE-NEW"), 0o755)

	u := newAppUpdater(updaterConfig{
		CurrentVersion:   "v1.0.0",
		PubKey:           hex.EncodeToString(pub),
		ExePath:          exePath,
		Client:           srv.Client(),
		ReleasesURL:      srv.URL + "/releases/latest",
		AllowHTTPForTest: true,
	})

	// Kill switch must abort and remove stale .new.
	res := u.CheckAndStage(context.Background(), true, nil)
	if res.State != updateStateKilled {
		t.Fatalf("expected kill_switch state, got %+v", res)
	}
	if _, err := os.Stat(u.newExePath()); !os.IsNotExist(err) {
		t.Fatal("kill_switch should clean up stale .new")
	}

	// An unavailable channel is not evidence of freshness.
	mode = "404"
	res404 := u.CheckAndStage(context.Background(), true, nil)
	if res404.State != updateStateError || res404.Err == nil {
		t.Fatalf("404 should report an error, got %+v", res404)
	}

	mode = "sums"
	if r := u.CheckAndStage(context.Background(), true, nil); r.State != updateStateError || u.hasStagedUpdate() {
		t.Fatal(r)
	}
}

func writeStagedTestBinary(t *testing.T, exePath, version string, content []byte, priv ed25519.PrivateKey) {
	t.Helper()
	if err := os.WriteFile(exePath+".new", content, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	meta, _ := json.Marshal(updateManifest{
		Version:  version,
		SHA256:   hex.EncodeToString(sum[:]),
		FileName: "Kit-chan.exe",
	})
	mustOK(t, os.WriteFile(exePath+".new.manifest.sig", ed25519.Sign(priv, meta), 0600))
	if err := os.WriteFile(exePath+".new.manifest.json", meta, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestApplyStagedUpdateOnBoot(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	mustOK(t, err)
	for _, mode := range []string{"valid", "--updated", "--rollback", "disabled", "noKey", "missing", "signature", "oldBadSignature", "digest", "old", "equal", "killed", "launchError"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			exe := filepath.Join(dir, "Kit-chan.exe")
			putFile(t, exe, "current")
			store := &settingsStore{path: filepath.Join(dir, "settings.json")}
			key := hex.EncodeToString(pub)
			if mode == "noKey" {
				key = ""
			}
			var calls string
			reacquire := func() { calls += "reacquire " }
			cfg := updaterConfig{ExePath: exe, CurrentVersion: "v1.2.1", PubKey: key, Store: store, Reacquire: reacquire,
				Relaunch: func(path string, args ...string) error {
					calls += "launch "
					data, err := os.ReadFile(path)
					if err != nil || string(data) != "current" || path != exe+helperSuffix || len(args) != 3 || args[0] != "--apply-update" || args[1] != exe {
						t.Fatal(path, args, err)
					}
					if mode == "launchError" {
						return os.ErrPermission
					}
					return nil
				},
			}
			u := newAppUpdater(cfg)
			version := "v1.2.2"
			switch mode {
			case "old", "oldBadSignature":
				version = "v1.2.0"
			case "equal":
				version = cfg.CurrentVersion
			}
			if mode != "missing" {
				writeStagedTestBinary(t, exe, version, []byte("next"), priv)
			}
			switch mode {
			case "signature", "oldBadSignature":
				mustOK(t, os.WriteFile(u.sigPath(), make([]byte, ed25519.SignatureSize), 0600))
			case "digest":
				putFile(t, u.newExePath(), "tampered")
			case "killed":
				raw, err := json.Marshal(updateManifest{Version: version, KillSwitch: true})
				mustOK(t, err)
				mustOK(t, os.WriteFile(u.metaPath(), raw, 0600))
				mustOK(t, os.WriteFile(u.sigPath(), ed25519.Sign(priv, raw), 0600))
			}
			before := tree(t, dir)
			ok, err := applyStagedUpdateOnBoot(u, []string{mode}, key, mode == "disabled", func() { calls += "release " }, reacquire, store)
			switch mode {
			case "valid":
				if !ok || err != nil || calls != "release launch " || store.recentEvents() != "UPDATE_BOOT_APPLY" || !u.hasStagedUpdate() {
					t.Fatal(ok, err, calls, store.recentEvents())
				}
			case "--updated", "--rollback", "disabled", "noKey", "missing":
				if ok || err != nil || calls != "" {
					t.Fatal(ok, err, calls)
				}
				assertTree(t, dir, before)
			case "old", "equal":
				if ok || err != nil || calls != "" || store.recentEvents() != "" {
					t.Fatal(ok, err, calls, store.recentEvents())
				}
				for _, path := range []string{u.newExePath(), u.metaPath(), u.sigPath()} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatal(path, err)
					}
				}
			default:
				want := "reacquire "
				if mode == "launchError" {
					want = "release launch reacquire "
				}
				if ok || err == nil || calls != want || store.recentEvents() != "UPDATE_APPLY_FAILED" {
					t.Fatal(ok, err, calls, store.recentEvents())
				}
				for _, path := range []string{u.newExePath(), u.metaPath(), u.sigPath()} {
					if _, err := os.Stat(path); mode == "launchError" && err != nil || mode != "launchError" && !os.IsNotExist(err) {
						t.Fatal(path, err)
					}
				}
			}
		})
	}
}

func TestUpdaterMandatoryEd25519(t *testing.T) {
	dir := t.TempDir()
	store := &settingsStore{path: filepath.Join(dir, "settings.json")}
	exe := filepath.Join(dir, "Kit-chan.exe")
	putFile(t, exe, "old")
	u := newAppUpdater(updaterConfig{CurrentVersion: "v1.0.0", ExePath: exe, Store: store})
	if res := u.CheckAndStage(context.Background(), true, nil); res.State != updateStateError || !strings.Contains(store.recentEvents(), "UPDATE_PUBKEY_MISSING") {
		t.Fatal(res)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	writeStagedTestBinary(t, exe, "v1.1.0", []byte("new"), priv)
	if u.ApplyStagedAndRelaunch(nil) == nil {
		t.Fatal("unsigned installation")
	}
	u.cfg.PubKey = hex.EncodeToString(pub)
	putFile(t, u.sigPath(), "invalid")
	if err := u.ApplyStagedAndRelaunch(nil); err == nil {
		t.Fatal("signature not rechecked")
	}
	u.persistCheckState(time.Now().UTC().Format(time.RFC3339), "tag")
	other := u.cfg
	other.ExePath = filepath.Join(dir, "portable.exe")
	if !newAppUpdater(other).shouldAutoCheck() || u.shouldAutoCheck() || store.load().UpdateChecks[checkPath(other.ExePath)].ETag != "" {
		t.Fatal("cross-install cache")
	}
	for _, startup := range []bool{false, true} {
		writeStagedTestBinary(t, exe, "v1.1.0", []byte("new"), priv)
		held := true
		u.cfg.Reacquire = func() { held = true }
		release := func() { held = false }
		called := false
		u.cfg.Relaunch = func(path string, args ...string) error {
			called = true
			if held || path != exe+helperSuffix || args[0] != "--apply-update" {
				t.Fatal(path, args)
			}
			return os.ErrPermission
		}
		var err error
		if startup {
			_, err = u.HandleStartup(nil, release)
		} else {
			err = u.ApplyStagedAndRelaunch(release)
		}
		if !held || !called || err == nil {
			t.Fatal(held, called, err)
		}
	}
	c := hiddenChat(t)
	m := mascot{chat: c, hwnd: c.hwnd}
	c.runner = &agentRunner{ui: &uiTools{}}
	for _, set := range []func(){func() { c.busy = true }, func() { c.reading = true }, func() { c.coach = &CoachSession{} }, func() { c.runner.ui.active.Store(&highlightOverlay{}) }} {
		set()
		if !c.occupied() || m.canRestart() {
			t.Fatal("unsafe restart")
		}
		c.busy = false
		c.reading = false
		c.coach = nil
		c.runner.ui.active.Store(nil)
	}
	showWindow(c.hwnd, 4)
	if m.canRestart() {
		t.Fatal("visible chat")
	}
}

func TestUpdaterSafetyInvariants(t *testing.T) {
	// 1. Nil receiver must not panic.
	var nilUpdater *appUpdater
	if res := nilUpdater.CheckAndStage(context.Background(), true, nil); res.State != updateStateUpToDate {
		t.Fatalf("nil CheckAndStage = %+v", res)
	}

	// 2. ETag must NOT be persisted when asset download fails.
	dir := t.TempDir()
	exePath := filepath.Join(dir, "Kit-chan.exe")
	_ = os.WriteFile(exePath, []byte("V1"), 0o755)
	store := &settingsStore{path: filepath.Join(dir, "settings.json")}

	failDownload := true
	bin := []byte("V2-BIN")
	sum := sha256.Sum256(bin)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	raw, _ := json.Marshal(updateManifest{Version: "v1.2.0", SHA256: hex.EncodeToString(sum[:])})
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			if r.Header.Get("If-None-Match") == `"etag-v2"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"etag-v2"`)
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v1.2.0",
				Assets: []githubAsset{
					{Name: "manifest.json", BrowserDownloadURL: srv.URL + "/manifest.json"},
					{Name: "manifest.sig", BrowserDownloadURL: srv.URL + "/manifest.sig"},
					{Name: "Kit-chan.exe", BrowserDownloadURL: srv.URL + "/Kit-chan.exe"},
				},
			})
		case "/manifest.json":
			w.Write(raw)
		case "/manifest.sig":
			w.Write(ed25519.Sign(priv, raw))
		case "/Kit-chan.exe":
			if failDownload {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(bin)
		}
	}))
	defer srv.Close()

	u := newAppUpdater(updaterConfig{
		CurrentVersion: "v1.0.0", PubKey: hex.EncodeToString(pub),
		ExePath:          exePath,
		Store:            store,
		Client:           srv.Client(),
		ReleasesURL:      srv.URL + "/releases/latest",
		AllowHTTPForTest: true,
	})
	if res := u.CheckAndStage(context.Background(), false, nil); res.State != updateStateError {
		t.Fatalf("expected error on 500 download, got %+v", res)
	}
	if store.load().UpdateChecks[checkPath(exePath)].ETag != "" {
		t.Fatalf("ETag must not be saved on failed download, got %q", store.load().UpdateChecks[checkPath(exePath)].ETag)
	}
	failDownload = false
	if res := u.CheckAndStage(context.Background(), false, nil); res.State != updateStateStaged {
		t.Fatalf("retry after transient error failed: %+v", res)
	}

	// 3. Truncated/corrupt staged .new must be rejected and cleaned up before swap.
	_ = os.WriteFile(exePath+".new", []byte("X"), 0o755)
	if err := u.ApplyStagedAndRelaunch(nil); err == nil {
		t.Fatal("expected error for truncated .new")
	}
	if u.hasStagedUpdate() {
		t.Fatal("corrupt staged files should be removed")
	}

	// 4. Staged version <= current version must be rejected (no downgrade).
	writeStagedTestBinary(t, exePath, "v0.9.0", []byte("OLD-DOWNGRADE"), priv)
	if err := u.ApplyStagedAndRelaunch(nil); !errors.Is(err, errStagedNotNewer) {
		t.Fatalf("expected staged downgrade error, got %v", err)
	}
	if got, _ := os.ReadFile(exePath); string(got) != "V1" {
		t.Fatalf("exe was overwritten on downgrade: %q", string(got))
	}

	// 5. Relaunch failure must roll back .old -> exe immediately.
	writeStagedTestBinary(t, exePath, "v1.3.0", []byte("UNLAUNCHABLE"), priv)
	u.cfg.Relaunch = func(string, ...string) error { return os.ErrPermission }
	if err := u.ApplyStagedAndRelaunch(nil); err == nil {
		t.Fatal("expected error when Relaunch fails")
	}
	if got, _ := os.ReadFile(exePath); string(got) != "V1" {
		t.Fatalf("exe not restored after Relaunch failure: %q", string(got))
	}
	if store.load().PendingHealthFails != 0 {
		t.Fatalf("PendingHealthFails should be 0 after rollback, got %d", store.load().PendingHealthFails)
	}

	// 6. CheckRedirect blocks HTTPS -> HTTP downgrade.
	uStrict := newAppUpdater(updaterConfig{CurrentVersion: "v1.0.0"})
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/Kit-chan.exe", nil)
	if err := uStrict.cfg.Client.CheckRedirect(req, []*http.Request{req}); err == nil {
		t.Fatal("expected CheckRedirect to block non-HTTPS redirect")
	}
}

func TestReplaceUpdateExe(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "Kit-chan.exe")
	putFile(t, exe, "original")
	putFile(t, exe+".new", "replacement")
	mustOK(t, replaceUpdateExe(exe, exe+".new", exe+".old"))
	for path, want := range map[string]string{exe: "replacement", exe + ".old": "original"} {
		got, err := os.ReadFile(path)
		mustOK(t, err)
		if string(got) != want {
			t.Fatal(path, string(got))
		}
	}
}
