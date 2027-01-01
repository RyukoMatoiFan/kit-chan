//go:build windows

package main

import (
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivacyRedaction(t *testing.T) {
	for _, s := range []string{"4111111111111111", "4111 1111 1111 1111", "4222222222222", "4000000000000000006", "sk-" + strings.Repeat("x", 40), "ghp_" + strings.Repeat("a", 36), "gho_" + strings.Repeat("b", 36), "AIza" + strings.Repeat("c", 35), "Bearer " + strings.Repeat("d", 32), "-----BEGIN " + "RSA PRIVATE KEY-----\nZmFrZQ==\n-----END " + "RSA PRIVATE KEY-----"} {
		t.Run("secret", func(t *testing.T) {
			if RedactOutgoingText("a "+s+" b") != "a [redacted] b" {
				t.Fatal("expected one complete replacement")
			}
		})
	}
	t.Run("numbers", func(t *testing.T) {
		s := "order 12345, invalid 4111111111111112"
		if RedactOutgoingText(s) != s {
			t.Fatal("ordinary numbers changed")
		}
	})
}

func TestPrivacyWindows(t *testing.T) {
	safe := windowInfo{"notepad.exe", "Блокнот", "Default"}
	for _, c := range []struct {
		w    windowInfo
		want windowSafety
	}{
		{safe, WindowSafe},
		{windowInfo{"browser.exe", "Сбербанк Онлайн", "Default"}, WindowBlockedSensitive},
		{windowInfo{"keepassxc.exe", "Vault", "Default"}, WindowBlockedSensitive},
		{windowInfo{"cmd.exe", "Console", "Default"}, WindowSafe},
		{windowInfo{"consent.exe", "UAC", "Default"}, WindowBlockedSensitive},
		{windowInfo{"notepad.exe", "Блокнот", "SecureDesktop"}, WindowBlockedSecureDesktop},
	} {
		t.Run(c.w.Process, func(t *testing.T) {
			if got := classifyWindowSafety(c.w); got != c.want {
				t.Errorf("classification %d want %d", got, c.want)
			}
			var want error
			if c.want != WindowSafe {
				want = errPrivacyBlocked
			}
			wantError(t, inspectVisibleWindowsOnMonitor([]windowInfo{safe, c.w}), want)
		})
	}
}

func TestPrivacyFiles(t *testing.T) {
	p, d := fixture(t)
	for _, name := range []string{".env", "vault.kdbx", "password.txt", "notes.txt"} {
		t.Run(name, func(t *testing.T) {
			f := filepath.Join(d, name)
			putFile(t, f, "example")
			var want error = errPrivacyBlocked
			if name == "notes.txt" {
				want = nil
			}
			wantError(t, PrivacyCheckFile(p, f), want)
		})
	}
	t.Run("attachment", func(t *testing.T) {
		f := filepath.Join(d, "password.txt")
		putFile(t, f, "example")
		text, _, _, _, err := readAttachmentEx(f)
		wantError(t, err, errPrivacyBlocked)
		if text != "" {
			t.Fatal("attachment leaked")
		}
	})
}

func TestPrivacyMask(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 9, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 9; x++ {
			img.SetRGBA(x, y, color.RGBA{uint8(20 + x), uint8(30 + y), 100, 255})
		}
	}
	original := append([]byte(nil), img.Pix...)
	maskPasswordRectsRGBA(img, -100, 20, []rect{{-98, 21, -94, 25}, {-101, 26, -99, 29}})
	fill := img.RGBAAt(2, 1)
	for y := 0; y < 8; y++ {
		for x := 0; x < 9; x++ {
			i := img.PixOffset(x, y)
			before := color.RGBA{original[i], original[i+1], original[i+2], 255}
			got := img.RGBAAt(x, y)
			if (x >= 2 && x < 6 && y >= 1 && y < 5) || (x == 0 && y >= 6) {
				if got == before || got.A != 255 || got != fill {
					t.Fatalf("unmasked pixel %d,%d", x, y)
				}
			} else if got != before {
				t.Fatalf("outside pixel changed %d,%d", x, y)
			}
		}
	}
}

func TestPrivacyHistory(t *testing.T) {
	h := historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	mustOK(t, h.save([]chatMessage{{Role: "user", Content: "card 4111111111111111"}}))
	data, err := os.ReadFile(h.path)
	mustOK(t, err)
	if strings.Contains(string(data), "4111111111111111") || !strings.Contains(string(data), "card [redacted]") {
		t.Fatal("history is not sanitized")
	}
}

func TestPrivacyBackgroundMaskingAndReasons(t *testing.T) {
	safe := windowInfo{"explorer.exe", "Загрузки", "Default"}
	term := windowInfo{"windowsterminal.exe", "PowerShell", "Default"}
	vault := windowInfo{"keepassxc.exe", "Vault", "Default"}
	secure := windowInfo{"notepad.exe", "Блокнот", "SecureDesktop"}

	if safety, _ := classifyWindowReason(term); safety != WindowSafe {
		t.Fatalf("terminal safety = %d, want WindowSafe", safety)
	}
	if _, key := classifyWindowReason(vault); key != "agent.private" {
		t.Fatalf("vault reason = %q", key)
	}
	if _, key := classifyWindowReason(secure); key != "agent.private_secure" {
		t.Fatalf("secure reason = %q", key)
	}

	// Visible background password manager beside active safe window -> masked, not blocked.
	masks, err := sensitiveRectsFromScan([]scannedWindow{
		{info: safe, bounds: rect{0, 0, 800, 600}, occluder: rect{0, 0, 800, 600}, canCover: true},
		{info: vault, bounds: rect{800, 0, 1200, 600}, occluder: rect{800, 0, 1200, 600}, canCover: true},
	})
	mustOK(t, err)
	if len(masks) != 1 || masks[0] != (rect{800, 0, 1200, 600}) {
		t.Fatalf("expected visible background password manager mask, got %+v", masks)
	}

	// Fully occluded background password manager under opaque safe window -> zero masks.
	masks, err = sensitiveRectsFromScan([]scannedWindow{
		{info: safe, bounds: rect{0, 0, 1920, 1080}, occluder: rect{0, 0, 1920, 1080}, canCover: true},
		{info: vault, bounds: rect{100, 100, 900, 700}, occluder: rect{100, 100, 900, 700}, canCover: true},
	})
	mustOK(t, err)
	if len(masks) != 0 {
		t.Fatalf("expected occluded password manager to be skipped, got %+v", masks)
	}

	// Layered/transparent window above password manager must NOT occlude it.
	masks, err = sensitiveRectsFromScan([]scannedWindow{
		{info: safe, bounds: rect{0, 0, 1920, 1080}, occluder: rect{0, 0, 1920, 1080}, canCover: false},
		{info: vault, bounds: rect{100, 100, 900, 700}, occluder: rect{100, 100, 900, 700}, canCover: true},
	})
	mustOK(t, err)
	if len(masks) != 1 {
		t.Fatalf("expected password manager under non-occluding window to be masked, got %+v", masks)
	}

	// Secure desktop still hard-blocks.
	_, err = sensitiveRectsFromScan([]scannedWindow{
		{info: secure, bounds: rect{0, 0, 800, 600}},
	})
	wantError(t, err, errPrivacyBlocked)
	if privacyReasonKey(err) != "agent.private_secure" {
		t.Fatalf("secure error key = %q", privacyReasonKey(err))
	}

	// Binary/large unreadable file wraps errPrivacyBlocked but is distinguished from window pause.
	unreadable := wrapPrivacyError("agent.file_unreadable")
	wantError(t, unreadable, errPrivacyBlocked)
	if !isUnreadableFileError(unreadable) {
		t.Fatal("expected unreadable file error flag")
	}
}
