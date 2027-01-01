package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	updateCheckInterval  = 24 * time.Hour
	updateStartupDelay   = 60 * time.Second
	updateHealthConfirm  = 60 * time.Second
	updateIdleApplyAfter = 5 * time.Minute
	updateMaxBinaryBytes = 64 << 20 // 64 MB safety cap
	updateMaxMetaBytes   = 1 << 20  // 1 MB safety cap

	updateMaxRedirects = 10
)

type updateManifest struct {
	Version    string `json:"version"`
	SHA256     string `json:"sha256"`
	FileName   string `json:"file_name,omitempty"`
	KillSwitch bool   `json:"kill_switch,omitempty"`
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

type updateState int

const (
	updateStateUpToDate updateState = iota
	updateStateStaged
	updateStateKilled
	updateStateBusy
	updateStateError
	updateStateBlocked
)

type updateCheckResult struct {
	State   updateState
	Version string
	Err     error
}

type updaterConfig struct {
	Repo             string
	CurrentVersion   string
	PubKey           string // hex or base64 32-byte Ed25519 public key (empty in dev builds)
	ExePath          string
	Store            *settingsStore
	Client           *http.Client
	ReleasesURL      string // optional override for tests
	AllowHTTPForTest bool
	Now              func() time.Time
	Reacquire        func()
	Relaunch         func(exePath string, args ...string) error
}

type appUpdater struct {
	cfg      updaterConfig
	mu       sync.Mutex // guards checking and paused
	stageMu  sync.Mutex // signed staging files
	checking bool
	paused   bool
}

func newAppUpdater(cfg updaterConfig) *appUpdater {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Relaunch == nil {
		cfg.Relaunch = defaultRelaunchExe
	}
	if cfg.ReleasesURL == "" && cfg.Repo != "" {
		cfg.ReleasesURL = fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", cfg.Repo)
	}
	u := &appUpdater{cfg: cfg}
	// Shallow-copy caller's http.Client (never mutate in place) and enforce HTTPS on every redirect hop.
	var hc http.Client
	if cfg.Client != nil {
		hc = *cfg.Client
	} else {
		hc = http.Client{Timeout: 60 * time.Second}
	}
	prevRedirect := hc.CheckRedirect
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= updateMaxRedirects {
			return errors.New("stopped after too many redirects")
		}
		if err := u.validateDownloadURL(req.URL.String()); err != nil {
			return err
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	u.cfg.Client = &hc
	return u
}

func defaultRelaunchExe(exePath string, args ...string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func (u *appUpdater) newExePath() string { return u.cfg.ExePath + ".new" }
func (u *appUpdater) oldExePath() string { return u.cfg.ExePath + ".old" }
func (u *appUpdater) badExePath() string { return u.cfg.ExePath + ".bad" }
func (u *appUpdater) metaPath() string   { return u.newExePath() + ".manifest.json" }
func (u *appUpdater) sigPath() string    { return u.newExePath() + ".manifest.sig" }
func (u *appUpdater) hasStagedUpdate() bool {
	if u == nil || u.cfg.ExePath == "" {
		return false
	}
	for _, p := range []string{u.newExePath(), u.metaPath(), u.sigPath()} {
		f, err := os.Lstat(p)
		if err != nil || !f.Mode().IsRegular() || f.Size() == 0 || f.Size() > updateMaxBinaryBytes || p != u.newExePath() && f.Size() > updateMaxMetaBytes {
			return false
		}
	}
	return true
}

var releasePattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func validRelease(v string) bool {
	sv, ok := parseSemver(v)
	if !ok || !releasePattern.MatchString(v) {
		return false
	}
	for _, id := range strings.Split(sv.pre, ".") {
		if strings.Trim(id, "0123456789") == "" && id != "" {
			if _, err := strconv.Atoi(id); err != nil || len(id) > 1 && id[0] == '0' {
				return false
			}
		}
	}
	return true
}

// compareSemver compares two semantic versions (with optional leading "v" and
// dot-separated prerelease identifiers such as "-dev" or "-rc.10").
// Returns -1 if a < b, 0 if equal, +1 if a > b.
func compareSemver(a, b string) int {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA || !okB {
		return strings.Compare(strings.TrimPrefix(strings.TrimSpace(a), "v"), strings.TrimPrefix(strings.TrimSpace(b), "v"))
	}
	if pa.major != pb.major {
		return cmpInt(pa.major, pb.major)
	}
	if pa.minor != pb.minor {
		return cmpInt(pa.minor, pb.minor)
	}
	if pa.patch != pb.patch {
		return cmpInt(pa.patch, pb.patch)
	}
	// Release > prerelease (e.g. 1.0.0 > 1.0.0-dev).
	switch {
	case pa.pre == "" && pb.pre == "":
		return 0
	case pa.pre == "" && pb.pre != "":
		return 1
	case pa.pre != "" && pb.pre == "":
		return -1
	default:
		return comparePrerelease(pa.pre, pb.pre)
	}
}

func comparePrerelease(a, b string) int {
	sa := strings.Split(a, ".")
	sb := strings.Split(b, ".")
	n := len(sa)
	if len(sb) < n {
		n = len(sb)
	}
	for i := 0; i < n; i++ {
		if sa[i] == sb[i] {
			continue
		}
		na, errA := strconv.Atoi(sa[i])
		nb, errB := strconv.Atoi(sb[i])
		switch {
		case errA == nil && errB == nil:
			if c := cmpInt(na, nb); c != 0 {
				return c
			}
		case errA == nil:
			return -1 // SemVer 2.0: numeric identifiers have lower precedence than non-numeric
		case errB == nil:
			return 1
		default:
			return strings.Compare(sa[i], sb[i])
		}
	}
	return cmpInt(len(sa), len(sb))
}

type semver struct {
	major int
	minor int
	patch int
	pre   string
}

func parseSemver(s string) (semver, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return semver{}, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat := 0
	var err3 error
	if len(parts) == 3 {
		pat, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return semver{}, false
	}
	return semver{major: maj, minor: min, patch: pat, pre: pre}, true
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func decodeEd25519PublicKey(s string) (ed25519.PublicKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == ed25519.PublicKeySize {
		return ed25519.PublicKey(b), nil
	}
	return nil, errors.New("invalid Ed25519 public key encoding")
}

func decodeEd25519Signature(raw []byte) ([]byte, error) {
	if len(raw) == ed25519.SignatureSize {
		return raw, nil
	}
	s := strings.TrimSpace(string(raw))
	if b, err := hex.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == ed25519.SignatureSize {
		return b, nil
	}
	return nil, errors.New("invalid Ed25519 signature encoding")
}

func isValidSHA256Hex(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func (u *appUpdater) signedManifest(raw, sig []byte) (updateManifest, error) {
	var m updateManifest
	key, err := decodeEd25519PublicKey(u.cfg.PubKey)
	if err != nil || len(key) == 0 {
		return m, errors.New("updates disabled: missing or invalid Ed25519 key")
	}
	signature, err := decodeEd25519Signature(sig)
	if err != nil || !ed25519.Verify(key, raw, signature) {
		return m, errors.New("manifest Ed25519 signature verification failed")
	}
	if err = json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if !m.KillSwitch && (!validRelease(m.Version) || !validRelease(u.cfg.CurrentVersion) || !isValidSHA256Hex(m.SHA256) || m.FileName != "" && m.FileName != "Kit-chan.exe") {
		return m, errors.New("invalid signed manifest")
	}
	return m, nil
}

func (u *appUpdater) blocked(version string) bool {
	if u.cfg.Store != nil {
		for _, v := range u.cfg.Store.load().RolledBackVersions {
			if compareSemver(v, version) == 0 {
				return true
			}
		}
	}
	return false
}

func (u *appUpdater) validateDownloadURL(rawURL string) error {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	if parsed.Scheme == "https" {
		return nil
	}
	if u.cfg.AllowHTTPForTest && parsed.Scheme == "http" {
		host := parsed.Hostname()
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			return nil
		}
	}
	return fmt.Errorf("refusing non-HTTPS update URL %q", rawURL)
}

func (u *appUpdater) shouldAutoCheck() bool {
	if u == nil || u.cfg.Store == nil {
		return true
	}
	s := u.cfg.Store.load()
	last, _ := time.Parse(time.RFC3339, s.UpdateChecks[checkPath(u.cfg.ExePath)].Last)
	if last.IsZero() {
		return true
	}
	return u.cfg.Now().Sub(last) >= updateCheckInterval
}

func (u *appUpdater) fetchBytes(ctx context.Context, targetURL string, maxBytes int64) ([]byte, error) {
	if err := u.validateDownloadURL(targetURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Kit-chan/"+u.cfg.CurrentVersion)
	resp, err := u.cfg.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, targetURL)
	}
	lr := io.LimitReader(resp.Body, maxBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("asset exceeds %d bytes", maxBytes)
	}
	return data, nil
}

func (u *appUpdater) downloadAndStageExe(ctx context.Context, targetURL, expectedSHA256 string, raw, sig []byte) error {
	if err := u.validateDownloadURL(targetURL); err != nil {
		return err
	}
	expectedBytes, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(expectedSHA256)))
	if err != nil || len(expectedBytes) != sha256.Size {
		return errors.New("invalid expected SHA-256")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Kit-chan/"+u.cfg.CurrentVersion)
	resp, err := u.cfg.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d downloading update", resp.StatusCode)
	}
	if err := os.MkdirAll(filepath.Dir(u.cfg.ExePath), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(u.cfg.ExePath), ".download-*")
	if err != nil {
		return err
	}
	tmpPath := f.Name()
	defer os.Remove(tmpPath)
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, updateMaxBinaryBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return closeErr
	}
	if n == 0 || n > updateMaxBinaryBytes {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("downloaded update size %d out of bounds", n)
	}
	actual := h.Sum(nil)
	if subtle.ConstantTimeCompare(actual, expectedBytes) != 1 {
		_ = os.Remove(tmpPath)
		return errors.New("update SHA-256 verification failed")
	}

	u.stageMu.Lock()
	defer u.stageMu.Unlock()
	for path, data := range map[string][]byte{u.metaPath(): raw, u.sigPath(): sig} {
		if err := writeAtomicAsset(path, data); err != nil {
			return err
		}
	}
	return os.Rename(tmpPath, u.newExePath())
}

func writeAtomicAsset(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".manifest-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

var errStagedNotNewer = errors.New("staged update is not newer")

func (u *appUpdater) verifyStagedLocked() (updateManifest, error) {
	if !u.hasStagedUpdate() {
		return updateManifest{}, errors.New("missing signed update")
	}
	raw, err := os.ReadFile(u.metaPath())
	if err != nil {
		return updateManifest{}, err
	}
	sig, err := os.ReadFile(u.sigPath())
	if err != nil {
		return updateManifest{}, err
	}
	meta, err := u.signedManifest(raw, sig)
	if err != nil {
		return updateManifest{}, err
	}
	if u.blocked(meta.Version) {
		return updateManifest{}, errors.New("blocked release")
	}
	if meta.KillSwitch {
		return updateManifest{}, errors.New("staged update killed")
	}
	if compareSemver(meta.Version, u.cfg.CurrentVersion) <= 0 {
		return updateManifest{}, fmt.Errorf("%w: %q <= %q", errStagedNotNewer, meta.Version, u.cfg.CurrentVersion)
	}
	expectedBytes, err := hex.DecodeString(strings.ToLower(strings.TrimSpace(meta.SHA256)))
	if err != nil || len(expectedBytes) != sha256.Size {
		return updateManifest{}, errors.New("invalid staged meta SHA-256")
	}
	f, err := os.Open(u.newExePath())
	if err != nil {
		return updateManifest{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, updateMaxBinaryBytes+1))
	if err != nil {
		return updateManifest{}, err
	}
	if n == 0 || n > updateMaxBinaryBytes {
		return updateManifest{}, fmt.Errorf("staged binary size %d out of bounds", n)
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), expectedBytes) != 1 {
		return updateManifest{}, errors.New("staged binary SHA-256 mismatch")
	}
	return meta, nil
}

func (u *appUpdater) clearStagedLocked() {
	_ = os.Remove(u.newExePath())
	_ = os.Remove(u.metaPath())
	_ = os.Remove(u.sigPath())
}

func (u *appUpdater) persistCheckState(nowStr, newETag string) {
	if u.cfg.Store == nil {
		return
	}
	_, _ = u.cfg.Store.update(func(s *appSettings) {
		// Unscoped legacy validators cannot safely be attributed to this copy.
		s.LastUpdateCheck, s.UpdateETag = "", ""
		if s.UpdateChecks == nil {
			s.UpdateChecks = make(map[string]updateCheckState)
		}
		path := checkPath(u.cfg.ExePath)
		s.UpdateChecks[path] = updateCheckState{newETag, nowStr}
	})
}

func (u *appUpdater) CheckAndStage(ctx context.Context, force bool, onDownloading func(ver string)) (result updateCheckResult) {
	if u == nil {
		return updateCheckResult{State: updateStateUpToDate}
	}
	if strings.TrimSpace(u.cfg.PubKey) == "" {
		u.cfg.Store.event("UPDATE_PUBKEY_MISSING")
		return updateCheckResult{State: updateStateError, Err: errors.New("updates disabled: missing Ed25519 key")}
	}
	defer func() {
		switch result.State {
		case updateStateError:
			u.cfg.Store.event("UPDATE_CHECK_FAILED")
		case updateStateStaged:
			u.cfg.Store.event("UPDATE_CHECK_OK")
			u.cfg.Store.event("UPDATE_STAGED")
		case updateStateBlocked:
			u.cfg.Store.event("UPDATE_BLOCKED_VERSION")
		}
	}()
	if _, err := decodeEd25519PublicKey(u.cfg.PubKey); err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	if u.cfg.ReleasesURL == "" || u.cfg.ExePath == "" {
		return updateCheckResult{State: updateStateUpToDate, Version: u.cfg.CurrentVersion}
	}
	u.mu.Lock()
	if u.checking || u.paused {
		u.mu.Unlock()
		return updateCheckResult{State: updateStateBusy, Version: u.cfg.CurrentVersion}
	}
	u.checking = true
	u.mu.Unlock()
	defer func() {
		u.mu.Lock()
		u.checking = false
		u.mu.Unlock()
	}()

	if !force && !u.shouldAutoCheck() {
		return updateCheckResult{State: updateStateUpToDate, Version: u.cfg.CurrentVersion}
	}
	if err := u.validateDownloadURL(u.cfg.ReleasesURL); err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}

	var prevETag string
	if u.cfg.Store != nil {
		prevETag = u.cfg.Store.load().UpdateChecks[checkPath(u.cfg.ExePath)].ETag
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.cfg.ReleasesURL, nil)
	if err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	req.Header.Set("User-Agent", "Kit-chan/"+u.cfg.CurrentVersion)
	req.Header.Set("Accept", "application/vnd.github+json")
	if !force && prevETag != "" {
		req.Header.Set("If-None-Match", prevETag)
	}

	resp, err := u.cfg.Client.Do(req)
	if err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	defer resp.Body.Close()

	nowStr := u.cfg.Now().UTC().Format(time.RFC3339)

	// Only a validated cache hit confirms an unchanged release.
	if resp.StatusCode == http.StatusNotModified {
		u.cfg.Store.event("UPDATE_CHECK_OK")
		u.persistCheckState(nowStr, prevETag)
		return updateCheckResult{State: updateStateUpToDate, Version: u.cfg.CurrentVersion}
	}
	if resp.StatusCode != http.StatusOK {
		return updateCheckResult{State: updateStateError, Err: fmt.Errorf("releases API HTTP %d", resp.StatusCode)}
	}

	rawRel, err := io.ReadAll(io.LimitReader(resp.Body, updateMaxMetaBytes))
	if err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	var rel githubRelease
	if err := json.Unmarshal(rawRel, &rel); err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	newETag := strings.TrimSpace(resp.Header.Get("ETag"))

	assets := map[string]githubAsset{}
	for _, a := range rel.Assets {
		assets[strings.ToLower(a.Name)] = a
	}

	ma, ok := assets["manifest.json"]
	sa, signed := assets["manifest.sig"]
	if !ok || !signed {
		return updateCheckResult{State: updateStateError, Err: errors.New("manifest.json and manifest.sig required")}
	}
	raw, err := u.fetchBytes(ctx, ma.BrowserDownloadURL, updateMaxMetaBytes)
	if err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	sig, err := u.fetchBytes(ctx, sa.BrowserDownloadURL, 4096)
	if err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	manifest, err := u.signedManifest(raw, sig)
	if err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}
	if manifest.KillSwitch {
		u.stageMu.Lock()
		u.clearStagedLocked()
		u.stageMu.Unlock()
		u.persistCheckState(nowStr, "")
		return updateCheckResult{State: updateStateKilled}
	}
	targetVer := manifest.Version
	if u.blocked(targetVer) {
		u.persistCheckState(nowStr, "")
		return updateCheckResult{State: updateStateBlocked, Version: targetVer}
	}
	if compareSemver(targetVer, u.cfg.CurrentVersion) <= 0 {
		u.cfg.Store.event("UPDATE_CHECK_OK")
		u.persistCheckState(nowStr, newETag)
		return updateCheckResult{State: updateStateUpToDate, Version: u.cfg.CurrentVersion}
	}
	targetFile := "Kit-chan.exe"
	exeAsset, ok := assets[strings.ToLower(targetFile)]
	if !ok {
		return updateCheckResult{State: updateStateError, Err: fmt.Errorf("release missing asset %s", targetFile)}
	}

	if onDownloading != nil {
		onDownloading(targetVer)
	}
	if err := u.downloadAndStageExe(ctx, exeAsset.BrowserDownloadURL, manifest.SHA256, raw, sig); err != nil {
		return updateCheckResult{State: updateStateError, Err: err}
	}

	// Only persist ETag and LastUpdateCheck AFTER verification and staging succeed.
	u.persistCheckState(nowStr, newETag)

	return updateCheckResult{State: updateStateStaged, Version: targetVer}
}

type startupUpdateOutcome struct{ Relaunched bool }

func applyStagedUpdateOnBoot(updater *appUpdater, args []string, pubKey string, noUpdate bool, release, reacquire func(), store *settingsStore) (bool, error) {
	if noUpdate || strings.TrimSpace(pubKey) == "" || updater == nil {
		return false, nil
	}
	// HandleStartup skips recovery launches and missing packages. Verification
	// clears invalid staging, while transient helper failures leave it for retry.
	released := false
	outcome, err := updater.HandleStartup(args, func() {
		released = true
		if release != nil {
			release()
		}
	})
	if errors.Is(err, errStagedNotNewer) {
		return false, nil
	}
	if err != nil {
		// ApplyStagedAndRelaunch already reacquires after a failed helper launch.
		if reacquire != nil && (!released || updater.cfg.Reacquire == nil) {
			reacquire()
		}
		store.event("UPDATE_APPLY_FAILED")
		return false, err
	}
	if outcome.Relaunched {
		store.event("UPDATE_BOOT_APPLY")
	}
	return outcome.Relaunched, nil
}

func (u *appUpdater) HandleStartup(args []string, release func()) (startupUpdateOutcome, error) {
	if hasArg(args, "--updated") || hasArg(args, "--rollback") || !u.hasStagedUpdate() {
		return startupUpdateOutcome{}, nil
	}
	err := u.ApplyStagedAndRelaunch(release)
	return startupUpdateOutcome{err == nil}, err
}

func (u *appUpdater) ApplyStagedAndRelaunch(release func()) error {
	if u == nil || u.cfg.ExePath == "" {
		return errors.New("no executable")
	}
	u.stageMu.Lock()
	defer u.stageMu.Unlock()
	if strings.TrimSpace(u.cfg.PubKey) == "" {
		u.cfg.Store.event("UPDATE_PUBKEY_MISSING")
		return errors.New("updates disabled")
	}
	if _, err := u.verifyStagedLocked(); err != nil {
		u.clearStagedLocked()
		u.persistCheckState("", "")
		return err
	}
	helper := u.cfg.ExePath + helperSuffix
	if err := copyFileAtomic(u.cfg.ExePath, helper); err != nil {
		return err
	}
	if release != nil {
		release()
	}
	if err := u.cfg.Relaunch(helper, "--apply-update", u.cfg.ExePath, strconv.Itoa(os.Getpid())); err != nil {
		if u.cfg.Reacquire != nil {
			u.cfg.Reacquire()
		}
		_ = os.Remove(helper)
		return err
	}
	return nil
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}
func (u *appUpdater) pauseChecks() bool {
	if u == nil {
		return true
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.checking || u.paused {
		return false
	}
	u.paused = true
	return true
}
func (u *appUpdater) resumeChecks() {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.paused = false
}
