//go:build windows

// Kit-chan: a lightweight desktop whale-girl companion for Windows.
// Pure Go + Win32 via syscall — no CGO, no Electron/WebView2, single executable.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

var (
	appVersion   = "v1.5.1-dev"
	updateRepo   = "RyukoMatoiFan/kit-chan"
	updatePubKey = ""
)

func configuredUndo(cfg appSettings) *undoEngine {
	return &undoEngine{Policy: policyOptions{UndoRoot: filepath.Join(appDataDir(), "undo"), AllowedFolders: cfg.AllowedFolders}, RetentionDays: cfg.UndoRetentionDays}
}
func (c *chatWindow) occupied() bool {
	if c.capturing || c.busy || c.committing || c.reading || c.checkingKey || c.checkingRemote || c.coach != nil || c.coachHidden || c.overlay() != nil || c.playBar.hwnd != 0 || c.tts.IsSpeaking() || c.followupPromptOpen || c.pendingSend {
		return true
	}
	if r := c.runner; r != nil {
		r.stateMu.Lock()
		defer r.stateMu.Unlock()
		return r.rewinding || r.activeCancel != nil || r.pending != nil && time.Now().Before(r.pending.expires)
	}
	return false
}

func (m *mascot) canRestart() bool {
	c := m.chat
	return !m.modal && c != nil && !c.occupied() && !isWindowVisible(c.hwnd) && isWindowEnabled(c.hwnd) && isWindowEnabled(m.hwnd) && userIdleDuration() >= updateIdleApplyAfter
}

func main() {
	isolatedTest := os.Getenv("KITCHAN_STORE") != "" || os.Getenv("KITCHAN_SELFTEST") != ""
	var settingsSt *settingsStore
	if !isolatedTest {
		settingsSt = defaultSettingsStore()
	}
	defer recoverPanic(settingsSt, "main", func(code, note string) {
		// EmptyClipboard needs an owner even if the chat window has already closed.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		crashDialog(code, note, desktopDir(), friendDocuments(), messageBox, func(text string) bool {
			h, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16ptr("STATIC"))), 0, wsPopup, 0, 0, 1, 1, 0, 0, 0, 0)
			if h == 0 {
				return false
			}
			defer procDestroyWindow.Call(h)
			return copyTextToClipboard(h, text)
		})
	})
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version":
			fmt.Fprintln(os.Stdout, appVersion)
			return
		case "--apply-update":
			if err := applyUpdateHelper(os.Args[2:]); err != nil {
				settingsSt.event("UPDATE_APPLY_FAILED")
				settingsSt.event(errCodeUpd01)
				os.Exit(1)
			}
			return
		}
	}
	args := os.Args[1:]
	portable := hasArg(args, "--portable")
	silent := hasArg(args, "--updated") || hasArg(args, "--rollback")

	if len(os.Args) > 1 && (os.Args[1] == "--list-undo" || os.Args[1] == "--restore") {
		if err := runUndoCLI(configuredUndo(defaultSettingsStore().load()), os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Single-instance mutex: second launch rescues/activates existing instance.
	var (
		instMutex   uintptr
		instMutexMu sync.Mutex
	)
	releaseSingleInstance := func() {
		instMutexMu.Lock()
		defer instMutexMu.Unlock()
		if instMutex != 0 {
			procCloseHandle.Call(instMutex)
			instMutex = 0
		}
	}
	reacquireSingleInstance := func() {
		if os.Getenv("KITCHAN_ALLOW_MULTI") == "1" {
			return
		}
		instMutexMu.Lock()
		defer instMutexMu.Unlock()
		if instMutex == 0 {
			h, already := acquireSingleInstance()
			if !already {
				instMutex = h
			}
		}
	}
	if os.Getenv("KITCHAN_ALLOW_MULTI") != "1" {
		var already bool
		instMutex, already = acquireSingleInstance()
		if already {
			return
		}
		defer releaseSingleInstance()
	}

	// Per-monitor DPI awareness v2 so mascot and bubble stay crisp across monitors.
	if r, _, _ := procSetProcessDpiAwareCtx.Call(dpiAwarenessContextPerMonitorAwareV2); r == 0 {
		procSetProcessDPIAware.Call()
	}

	var (
		bootUpdateErr error
		cfg           = defaultAppSettings()
		updater       *appUpdater
		exePath       string
	)
	if !isolatedTest {
		settingsSt.event("APP_START")
		cfg = settingsSt.load()
		exePath, _ = os.Executable()
		if exePath != "" {
			// Do not silently self-copy or write HKCU\Run on startup — that matches
			// antivirus dropper heuristics. Offer installation explicitly inside chat.
			if hasArg(args, "--installed") && !cfg.AutostartOptOut {
				_, _ = settingsSt.update(func(s *appSettings) {
					if !s.AutostartOptOut {
						s.Autostart = true
					}
				})
			}
			updater = newAppUpdater(updaterConfig{
				Repo: updateRepo, Reacquire: reacquireSingleInstance,
				CurrentVersion: appVersion,
				PubKey:         updatePubKey,
				ExePath:        exePath,
				Store:          settingsSt,
			})
			if !silent {
				cleanupRemovedExeTemps(os.TempDir())
				helper := exePath + helperSuffix
				if digest, err := fileDigest(helper); err == nil {
					for _, path := range []string{exePath, updater.oldExePath()} {
						if original, err := fileDigest(path); err == nil && digest == original {
							_ = os.Remove(helper)
							break
						}
					}
				}
			}
			if updatePubKey == "" {
				settingsSt.event("UPDATE_PUBKEY_MISSING")
			}
			var relaunched bool
			if relaunched, bootUpdateErr = applyStagedUpdateOnBoot(updater, args, updatePubKey, os.Getenv("KITCHAN_NO_UPDATE") == "1", releaseSingleInstance, reacquireSingleInstance, settingsSt); relaunched {
				return
			}
		}
	}

	// Auto-detect Windows UI language with English fallback, then apply persisted choice.
	if isolatedTest && os.Getenv("KITCHAN_LOCALE") != "" {
		cfg.Language = os.Getenv("KITCHAN_LOCALE")
	}
	i18n.SetLanguage(cfg.Language)

	engine := configuredUndo(cfg)
	var undoErr error
	if !isolatedTest {
		undoErr = engine.RecoverIncomplete()
		if undoErr == nil {
			undoErr = engine.PruneRetention()
		}
	} else {
		engine.Policy = policyOptions{KnownFolders: []string{}}
		engine.setHealth(StoreHealthUnavailable, errNoUndoStore)
	}
	stopFG := startForegroundTracker()
	defer stopFG()

	var prof userProfile
	if !isolatedTest {
		prof = loadUserProfile(defaultProfilePath())
		if prof.Language != "" && cfg.Language == "auto" {
			i18n.SetLanguage(prof.Language)
		}
	} else {
		prof = userProfile{AddressForm: "formal"}
	}

	art, err := loadArtwork()
	if err != nil {
		fatal("cannot load embedded artwork: " + err.Error())
	}
	m, err := newMascot(art)
	if err != nil {
		fatal("cannot create mascot window: " + err.Error())
	}
	m.quietMode = cfg.QuietMode
	if cfg.MascotX != nil && cfg.MascotY != nil {
		m.moveTo(*cfg.MascotX, *cfg.MascotY)
		m.ensureVisibleOnMonitor()
		_ = m.renderCurrent()
	}
	m.tray = newTrayIcon(m.hwnd)

	ks := defaultKeyStore()
	client := newAPIClientWithSettings(cfg)
	if !isolatedTest {
		client.onUsage = func(provider, model, endpoint string, u tokenUsage) {
			settingsSt.recordUsage(provider, model, endpoint, u, time.Now())
		}
	}
	chat, err := newChatWindow(m, ks, client)
	if err != nil {
		fatal("cannot create chat window: " + err.Error())
	}
	chat.runner = newFSAgentRunner(chat.client, engine)
	chat.runner.senses = desktopSenses()
	if !isolatedTest {
		chat.remote = remoteActive()
		procSetTimer.Call(chat.hwnd, timerGuard, 3000, 0)
	}
	chat.runner.ui.owner = chat.hwnd
	defer chat.dismissOverlay()
	chat.modes = agentModes{cfg.ThinkingMode, cfg.WebSearchMode, cfg.PCToolsDisabled}
	chat.speakAuto, chat.speechRate = cfg.SpeakAuto, cfg.SpeechRate
	chat.tts = newSpeechPlayer(openSAPI, func(bool) { postMsg(chat.hwnd, wmSpeech, 0, 0) }, func() { postMsg(chat.hwnd, wmSpeech, 1, 0) })
	defer close(chat.tts.quit)
	chat.setLargeText(cfg.LargeText)
	if !isolatedTest {
		chat.profilePath = defaultProfilePath()
	}
	chat.profileDismissed = cfg.ProfilePromptDismissed
	chat.setProfile(prof)
	chat.setStarterHits(cfg.StarterHits)
	chat.onAnimEvent = m.triggerAnimEvent
	if !isolatedTest {
		m.settings = settingsSt
		chat.attachHistoryStore(defaultHistoryStore())
		if bootUpdateErr != nil {
			chat.showSadError(errCodeUpd01, "", "updater")
		}
		if undoErr != nil && !errors.Is(undoErr, errRemote) {
			chat.showSadError(errCodeStore01, T("guard.store"), "store")
		}
	} else if dir := os.Getenv("KITCHAN_DATA_DIR"); filepath.IsAbs(dir) && os.Getenv("KITCHAN_STORE") != "" && filepath.Dir(ks.path) == filepath.Clean(dir) {
		// Isolated history requires an explicit sandbox beside the key file.
		chat.profilePath = filepath.Join(dir, "profile.json")
		chat.setProfile(loadUserProfile(chat.profilePath))
		chat.attachHistoryStore(defaultHistoryStore())
	}
	m.chat = chat
	if !isolatedTest {
		m.setF1HotkeyEnabled(cfg.F1Hotkey)
		m.setHideFromCapture(cfg.HideFromCapture)
	}

	appCtx, appCancel := context.WithCancel(context.Background())
	defer appCancel()
	m.onDestroy = appCancel

	// Wire settings, autostart, local install, and auto-updater hooks.
	if !isolatedTest && settingsSt != nil {
		chat.saveModes = func(m agentModes) error {
			_, err := settingsSt.update(func(s *appSettings) {
				s.ThinkingMode, s.WebSearchMode, s.PCToolsDisabled = m.thinking, m.web, m.pcDisabled
			})
			return err
		}
		chat.saveSpeech = func(auto bool, rate int) {
			_, _ = settingsSt.update(func(s *appSettings) { s.SpeakAuto = auto; s.SpeechRate = rate })
		}
		chat.onStarterUsed = func(key string) {
			_, _ = settingsSt.update(func(s *appSettings) {
				if s.StarterHits == nil {
					s.StarterHits = make(map[string]int)
				}
				s.StarterHits[key]++
			})
		}
		m.onPositionChanged = func(x, y int32) {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.MascotX = int32Ptr(x)
				s.MascotY = int32Ptr(y)
			})
		}
		m.onQuietChanged = func(on bool) {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.QuietMode = on
			})
		}
		m.onLargeTextToggle = func(on bool) {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.LargeText = on
			})
		}
		m.onHideFromCaptureChanged = func(on bool) {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.HideFromCapture = on
			})
		}
		m.onLanguageChanged = func(setting string) {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.Language = setting
			})
		}
		m.isAutostartOn = isAutostartEnabled
		m.onAutostartToggle = func() {
			next := !isAutostartEnabled()
			if err := setAutostartEnabled(next, exePath); err != nil {
				m.openChat()
				chat.showSadError(errCodeSys01, T("sad.autostart_failed"), "autostart")
				return
			}
			_, _ = settingsSt.update(func(s *appSettings) {
				s.Autostart = next
				s.AutostartOptOut = !next
			})
		}
		m.onF1HotkeyChanged = func(on bool) {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.F1Hotkey = on
			})
		}
		m.canInstallLocal = func() bool {
			return canInstallLocal(exePath, installedExePath())
		}
		m.onAbout = func() { m.about(updater, engine) }
		ready := func() bool {
			if m.modal || chat.occupied() || !updater.pauseChecks() {
				messageBox(m.hwnd, T("app.busy"), T("app.name"), mbOK)
				return false
			}
			return true
		}
		m.onUninstall = func() {
			if ready() {
				if m.uninstall(engine) {
					appCancel()
				} else {
					updater.resumeChecks()
				}
			}
		}
		m.onInstallLocal = func() {
			if !ready() {
				return
			}
			defer updater.resumeChecks()
			target := installedExePath()
			if !m.canInstallLocal() {
				return
			}
			desk := desktopDir()
			plan := localInstall{src: exePath, dst: target, version: appVersion, readVersion: installedVersion, launch: func(path string) error {
				releaseSingleInstance()
				if err := defaultRelaunchExe(path, "--installed"); err != nil {
					reacquireSingleInstance()
					return err
				}
				return nil
			}}
			if !settingsSt.load().AutostartOptOut {
				plan.subKey = autostartRunSubKey
			}
			if desk != "" {
				plan.link = filepath.Join(desk, "Kit-chan.lnk")
			}
			if err := plan.run(); err != nil {
				settingsSt.event("INSTALL_FAILED")
				msg := T("install.failed", T("app.cannot_save"))
				if errors.Is(err, errDowngrade) {
					msg = T("install.newer")
				}
				messageBox(m.hwnd, msg, T("app.name"), mbOK|mbIconError)
				return
			}
			settingsSt.event("INSTALL_LOCAL_OK")
			procDestroyWindow.Call(m.hwnd)
		}
		chat.installPromptAvailable = !portable && !cfg.InstallPromptDismissed && shouldAutoInstall(args, isolatedTest, exePath, installedExePath())
		chat.onInstallPromptNow = m.onInstallLocal
		chat.onInstallPromptNever = func() {
			_, _ = settingsSt.update(func(s *appSettings) {
				s.InstallPromptDismissed = true
			})
		}
		m.onUpdateIdleTimer = func() {
			if updater == nil || !updater.hasStagedUpdate() {
				procKillTimer.Call(m.hwnd, uintptr(timerUpdateIdle))
				return
			}
			if !m.canRestart() || !updater.pauseChecks() {
				return
			}
			procKillTimer.Call(m.hwnd, uintptr(timerUpdateIdle))
			if err := updater.ApplyStagedAndRelaunch(releaseSingleInstance); err == nil {
				procDestroyWindow.Call(m.hwnd)
			} else {
				updater.resumeChecks()
				settingsSt.event("UPDATE_APPLY_FAILED")
				reacquireSingleInstance()
				chat.showSadError(errCodeUpd01, "", "updater")
			}
		}
		updatePanic := func(code, note string) {
			if appCtx.Err() == nil {
				runOnUI(chat.hwnd, func() { chat.showFriendNote(code, "", note) })
			}
		}
		m.onCheckUpdates = func() {
			m.openChat()
			if updater == nil || updatePubKey == "" || os.Getenv("KITCHAN_NO_UPDATE") == "1" {
				chat.addEntry(eMeta, T("update.disabled"))
				return
			}
			chat.addEntry(eMeta, T("update.checking"))
			go func() {
				defer recoverPanic(settingsSt, "updater", updatePanic)
				res := updater.CheckAndStage(appCtx, true, func(ver string) {
					if appCtx.Err() != nil || !isWindow(chat.hwnd) {
						return
					}
					runOnUI(chat.hwnd, func() {
						chat.addEntry(eMeta, T("update.downloading", ver))
					})
				})
				if appCtx.Err() != nil || !isWindow(chat.hwnd) {
					return
				}
				runOnUI(chat.hwnd, func() {
					switch res.State {
					case updateStateStaged:
						chat.addEntry(eMeta, T("update.ready", res.Version))
						procSetTimer.Call(m.hwnd, uintptr(timerUpdateIdle), 60_000, 0)
					case updateStateBlocked:
						chat.addEntry(eMeta, T("update.blocked", res.Version))
					case updateStateBusy:
						// Another check is already in progress; keep the existing notice.
					case updateStateUpToDate, updateStateKilled:
						chat.addEntry(eMeta, T("update.none", appVersion))
					default:
						if !errors.Is(res.Err, context.Canceled) {
							chat.showSadError(errCodeUpd01, T("update.failed"), "updater")
						}
					}
				})
			}()
		}

		if !cfg.FirstRunSeen && !silent {
			if _, err := settingsSt.update(func(s *appSettings) { s.FirstRunSeen = true }); err == nil {
				m.firstRun()
			}
			if !isWindow(m.hwnd) {
				return
			}
		}

		// Background automatic update check: 60s startup delay, then hourly tick
		// gated by the 24h interval and ETag conditional requests.
		if updater != nil && updatePubKey != "" && os.Getenv("KITCHAN_NO_UPDATE") != "1" {
			go func() {
				runCheck := func() {
					defer recoverPanic(settingsSt, "updater", updatePanic)
					res := updater.CheckAndStage(appCtx, false, nil)
					if res.State == updateStateStaged && appCtx.Err() == nil && isWindow(chat.hwnd) {
						runOnUI(chat.hwnd, func() {
							procSetTimer.Call(m.hwnd, uintptr(timerUpdateIdle), 60_000, 0)
						})
					}
				}
				timer := time.NewTimer(updateStartupDelay)
				defer timer.Stop()
				select {
				case <-appCtx.Done():
					return
				case <-timer.C:
				}
				runCheck()
				ticker := time.NewTicker(time.Hour)
				defer ticker.Stop()
				for {
					select {
					case <-appCtx.Done():
						return
					case <-ticker.C:
						runCheck()
					}
				}
			}()
		}
	}

	postMsg(chat.hwnd, wmAppInvoke, stashUICall(func() {
		if hasArg(os.Args, "--updated") {
			signalUpdateReady()
		}
		maybeRunSelfTest(chat)
	}), 0)

	var msg wmsg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if r == 0 || r == ^uintptr(0) {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func fatal(msg string) {
	messageBox(0, msg, T("app.startup_failed"), mbOK|mbIconError)
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(1)
}
