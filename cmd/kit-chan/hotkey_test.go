//go:build windows

package main

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestF1HotkeyFullscreenAutoPauseAndContention(t *testing.T) {
	fullscreen := false
	busy := false
	regCalls := 0
	unregCalls := 0

	m := &mascot{
		hwnd:           0x1234,
		isFullscreenFn: func() bool { return fullscreen },
		registerF1Fn: func(uintptr) bool {
			regCalls++
			return !busy
		},
		unregisterF1Fn: func(uintptr) {
			unregCalls++
		},
	}

	// Enable -> registers immediately when not fullscreen.
	m.f1HotkeyEnabled = true
	m.syncF1Hotkey()
	if !m.f1HotkeyRegistered || regCalls != 1 || unregCalls != 0 {
		t.Fatalf("enable: registered=%v reg=%d unreg=%d", m.f1HotkeyRegistered, regCalls, unregCalls)
	}

	// Repeated sync while steady is a no-op.
	m.syncF1Hotkey()
	if regCalls != 1 || unregCalls != 0 {
		t.Fatalf("steady sync should be no-op: reg=%d unreg=%d", regCalls, unregCalls)
	}

	// Entering fullscreen releases F1 so games/presentations keep it.
	fullscreen = true
	m.syncF1Hotkey()
	if m.f1HotkeyRegistered || unregCalls != 1 {
		t.Fatalf("fullscreen pause failed: registered=%v unreg=%d", m.f1HotkeyRegistered, unregCalls)
	}

	// Leaving fullscreen while another app temporarily holds F1 fails gracefully and retries later.
	fullscreen = false
	busy = true
	m.syncF1Hotkey()
	if m.f1HotkeyRegistered || regCalls != 2 {
		t.Fatalf("contention should leave unregistered: registered=%v reg=%d", m.f1HotkeyRegistered, regCalls)
	}

	// Once contention clears, next sync re-acquires F1.
	busy = false
	m.syncF1Hotkey()
	if !m.f1HotkeyRegistered || regCalls != 3 {
		t.Fatalf("re-acquire failed: registered=%v reg=%d", m.f1HotkeyRegistered, regCalls)
	}

	// Disabling unregisters cleanly.
	m.f1HotkeyEnabled = false
	m.syncF1Hotkey()
	if m.f1HotkeyRegistered || unregCalls != 2 {
		t.Fatalf("disable failed: registered=%v unreg=%d", m.f1HotkeyRegistered, unregCalls)
	}
}

func TestF1HotkeyOpenFocusAndToggle(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	art, err := loadArtwork()
	if err != nil {
		t.Fatal(err)
	}
	m, err := newMascot(art)
	if err != nil {
		t.Fatal(err)
	}
	defer unregisterTestClass(t, mascotClass)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(m.hwnd)

	ks := &keyStore{path: filepath.Join(t.TempDir(), "fake-key.dat")}
	if err := ks.save("sk-test-hotkey"); err != nil {
		t.Fatal(err)
	}
	srv, _ := newFakeAPI(t, 200, okReply("ok"), 0)
	client := &apiClient{endpoint: srv.URL, model: "deepseek-chat", timeout: 5 * time.Second, hc: srv.Client()}
	c, err := newChatWindow(m, ks, client)
	if err != nil {
		t.Fatal(err)
	}
	m.chat = c

	fullscreen := false
	fg := uintptr(0)
	m.isFullscreenFn = func() bool { return fullscreen }
	m.registerF1Fn = func(uintptr) bool { return true }
	m.unregisterF1Fn = func(uintptr) {}
	m.getForegroundFn = func() uintptr { return fg }
	m.setF1HotkeyEnabled(true)

	// 1) Hidden chat -> F1 opens it.
	if isWindowVisible(c.hwnd) {
		t.Fatal("chat should start hidden")
	}
	m.handleF1Hotkey()
	if !isWindowVisible(c.hwnd) {
		t.Fatal("F1 should open hidden chat")
	}

	// 2) Visible chat, NOT foreground (covered by another app) -> F1 keeps it open and raises it.
	fg = 0x9999
	m.handleF1Hotkey()
	if !isWindowVisible(c.hwnd) {
		t.Fatal("F1 should keep covered chat open when raising it")
	}

	// 3) Visible chat AND foreground -> F1 toggles (hides) it.
	fg = c.hwnd
	m.handleF1Hotkey()
	if isWindowVisible(c.hwnd) {
		t.Fatal("F1 should hide chat when already focused")
	}

	// 4) Mascot hidden for 10 min -> F1 unhides mascot and opens chat.
	m.hideFor10Min()
	if isWindowVisible(m.hwnd) {
		t.Fatal("mascot should be hidden after hideFor10Min")
	}
	fg = 0
	m.handleF1Hotkey()
	if !isWindowVisible(m.hwnd) || m.hidden10m {
		t.Fatal("F1 should unhide mascot")
	}
	if !isWindowVisible(c.hwnd) {
		t.Fatal("F1 should open chat after unhiding mascot")
	}

	// 5) Fullscreen app active -> F1 does not toggle or reopen.
	showWindow(c.hwnd, swHide)
	fullscreen = true
	m.handleF1Hotkey()
	if isWindowVisible(c.hwnd) {
		t.Fatal("F1 must not open chat while fullscreen app is active")
	}
	if m.f1HotkeyRegistered {
		t.Fatal("F1 registration should be released when fullscreen detected")
	}
}
