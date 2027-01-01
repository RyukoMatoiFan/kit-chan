//go:build windows && selftest

package main

// Self-test driver, enabled only via environment variables (used with a
// local mock API — never with real credentials):
//
//	KITCHAN_SELFTEST=<log file>      enable and append progress lines
//	KITCHAN_SELFTEST_FILE=<path>     .txt/.md file to attach
//	KITCHAN_AUTOSAVE=<path>          write the proposal copy here
//	KITCHAN_SHOTDIR=<dir>            optional PrintWindow PNG captures
//	KITCHAN_SELFTEST_NOKEY=1         skip the pre-stored key: exercise the
//	                                inline onboarding panel + pending resume
//	(plus KITCHAN_API_URL, KITCHAN_MODEL, KITCHAN_STORE elsewhere)
//
// It drives the real UI thread through runOnUI: open chat, exercise the
// first-send key panel, attach file, send, wait for the proposal, save a
// copy, verify the original is untouched, run a plain chat turn, try the
// synthetic screenshot preview and inline history panels, then
// close the app.

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"
)

const selfTestKey = "selftest-fake-key-000000"

var selfTestLog atomic.Value // *os.File

func stlog(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	if f, ok := selfTestLog.Load().(*os.File); ok && f != nil {
		fmt.Fprintf(f, "%s %s\n", time.Now().Format("15:04:05.000"), line)
	}
}

func maybeRunSelfTest(c *chatWindow) {
	if os.Getenv("KITCHAN_SELFTEST") != "" {
		go runSelfTest(c)
	}
}

func selfTestAutoSavePath() string {
	return os.Getenv("KITCHAN_AUTOSAVE")
}

// selftestSyntheticScreenJPEG builds a deterministic fake screenshot; the real
// desktop is never captured by tests.
func selftestSyntheticScreenJPEG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 64, 36))
	for y := 0; y < 36; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(60 + y*4), 180, 255})
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80})
	return buf.Bytes()
}

func runSelfTest(c *chatWindow) {
	logPath := os.Getenv("KITCHAN_SELFTEST")
	if logPath == "1" {
		logPath = filepath.Join(os.TempDir(), "kitchan-selftest.log")
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		os.Exit(1)
	}
	selfTestLog.Store(f)
	defer f.Close()

	fail := func(format string, a ...any) {
		stlog("FAIL "+format, a...)
		time.Sleep(200 * time.Millisecond)
		os.Exit(1)
	}

	stlog("self-test started")
	time.Sleep(700 * time.Millisecond)

	shotDir := os.Getenv("KITCHAN_SHOTDIR")
	if shotDir != "" {
		os.MkdirAll(shotDir, 0o755)
	}
	shot := func(name string) {
		if shotDir == "" {
			return
		}
		// Raise the bubble over desktop clutter and let DWM compose a
		// frame — then capture real pixels (PrintWindow misses
		// owner-drawn children in some environments).
		runOnUI(c.hwnd, func() {
			procSetWindowPos.Call(c.hwnd, ^uintptr(0), 0, 0, 0, 0,
				uintptr(swpNoMove|swpNoSize|swpNoActivate))
			procInvalidateRect.Call(c.hwnd, 0, 0)
		})
		time.Sleep(200 * time.Millisecond)
		runOnUI(c.hwnd, func() {
			captureWindow(c.hwnd, filepath.Join(shotDir, name))
		})
		stlog("captured %s", name)
	}

	if os.Getenv("KITCHAN_SELFTEST_NOKEY") != "1" {
		// Before opening the chat, store a throwaway key through the real DPAPI path.
		runOnUI(c.hwnd, func() {
			if err := c.ks.save(selfTestKey); err != nil {
				fail("keystore save error: %v", err)
			}
		})
		if got, err := c.ks.load(); err != nil || got != selfTestKey {
			fail("keystore roundtrip failed: err=%v", err)
		}
		stlog("keystore roundtrip OK")
	}
	// 1. Open the chat beside the mascot.
	runOnUI(c.hwnd, func() { c.mascot.toggleChat() })
	time.Sleep(300 * time.Millisecond)
	if !isWindowVisible(c.hwnd) {
		fail("chat window did not become visible")
	}
	stlog("chat opened")
	if shotDir != "" {
		runOnUI(c.hwnd, func() {
			captureWindow(c.mascot.hwnd, filepath.Join(shotDir, "mascot.png"))
		})
	}
	shot("01-open.png")

	waitReply := func(what string) string {
		deadline := time.Now().Add(45 * time.Second)
		last := ""
		for time.Now().Before(deadline) {
			time.Sleep(200 * time.Millisecond)
			runOnUI(c.hwnd, func() {
				if n := len(c.history); n > 0 && c.history[n-1].Role == "assistant" {
					last = c.history[n-1].Content
				}
			})
			if last != "" {
				break
			}
		}
		if last == "" {
			fail("no assistant reply for %s", what)
		}
		return last
	}

	if os.Getenv("KITCHAN_SELFTEST_NOKEY") == "1" {
		// 2a. Onboarding: first send without a key opens the inline panel,
		// keeps the draft, and resumes once a key is saved.
		var panelOK, draftKept bool
		runOnUI(c.hwnd, func() {
			setWindowText(c.hInput, "Say привет.")
			c.doSend()
			panelOK = c.keyOpen && c.pendingSend &&
				getWindowLongPtr(c.hKeyEdit, gwlStyle)&esPassword != 0
			draftKept = strings.TrimSpace(getWindowText(c.hInput)) == "Say привет."
		})
		if !panelOK {
			fail("first send did not open the masked key panel")
		}
		if !draftKept {
			fail("draft was lost while asking for the key")
		}
		stlog("key panel opened; draft preserved")
		shot("02-onboarding.png")

		var resumed bool
		runOnUI(c.hwnd, func() {
			setWindowText(c.hKeyEdit, selfTestKey)
			c.keyPanelSave()
			resumed = c.busy && !c.keyOpen
		})
		if !resumed {
			fail("pending send did not resume after saving the key")
		}
		reply := waitReply("onboarding resume")
		if !strings.Contains(reply, "привет") {
			fail("unexpected onboarding reply")
		}
		stlog("pending send resumed; reply %q", reply)
		// Exactly one user turn must be in the outgoing history (no dup).
		var userTurns int
		runOnUI(c.hwnd, func() {
			for _, m := range c.history {
				if m.Role == "user" {
					userTurns++
				}
			}
		})
		if userTurns != 1 {
			fail("expected 1 user turn after resume, got %d", userTurns)
		}
		shot("03-reply.png")
	}

	// 3. Attach the test file.
	file := os.Getenv("KITCHAN_SELFTEST_FILE")
	if file == "" {
		fail("KITCHAN_SELFTEST_FILE not set")
	}
	origBytes, err := os.ReadFile(file)
	if err != nil {
		fail("cannot read test file: %v", err)
	}
	origHash := sha256.Sum256(origBytes)
	var attachErr error
	var attachName string
	var attachLen int
	runOnUI(c.hwnd, func() {
		attachErr = c.attachPath(file)
		if len(c.files()) > 0 {
			attachName = c.files()[0].name
			attachLen = len(c.files()[0].text)
		}
	})
	if attachErr != nil {
		fail("attachPath: %v", attachErr)
	}
	if attachName != filepath.Base(file) {
		fail("attachment state not set")
	}
	stlog("attached %s (%d bytes)", attachName, attachLen)

	// 4. Send an instruction (incl. Russian text) with the file.
	var busy bool
	runOnUI(c.hwnd, func() {
		setWindowText(c.hInput, "Rewrite the file shouting. Ответь по-русски в конце файла.")
		c.doSend()
		busy = c.busy
	})
	if !busy {
		fail("request did not start")
	}
	stlog("sent file request; waiting for chat reply…")

	// 5. Wait for the file reply in the main chat transcript.
	deadline := time.Now().Add(45 * time.Second)
	var replyText string
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		runOnUI(c.hwnd, func() {
			if !c.busy {
				replyText = c.lastKitReply()
			}
		})
		if replyText != "" {
			break
		}
	}
	if replyText == "" {
		fail("no file reply arrived within 45s")
	}
	stlog("file reply received in chat (%d bytes)", len(replyText))

	// Diagnostics: are the children inside the bubble and it inside the
	// work area?
	var layoutOK bool
	runOnUI(c.hwnd, func() {
		wr := getWindowRect(c.hwnd)
		wa := c.wa()
		layoutOK = wr.Left >= wa.Left && wr.Top >= wa.Top &&
			wr.Right <= wa.Right && wr.Bottom <= wa.Bottom
		cr := getClientRect(c.hwnd)
		for _, h := range c.allChildren() {
			if !isWindowVisible(h) || h == c.hAccInput {
				continue
			}
			r := childRect(c.hwnd, h)
			if r.Left < -1 || r.Top < -1 || r.Right > cr.Right+1 || r.Bottom > cr.Bottom+1 {
				stlog("ctl %d outside client: %d,%d..%d,%d (client %dx%d)",
					h, r.Left, r.Top, r.Right, r.Bottom, cr.Right, cr.Bottom)
				layoutOK = false
			}
		}
	})
	if !layoutOK {
		fail("layout escaped the bubble or the work area")
	}
	shot("04-file-reply.png")
	if ms := os.Getenv("KITCHAN_SELFTEST_PAUSE"); ms != "" {
		if d, err := time.ParseDuration(ms); err == nil {
			stlog("pausing %s for external capture", d)
			time.Sleep(d)
		}
	}

	// 7. The original file must be untouched.
	nowBytes, err := os.ReadFile(file)
	if err != nil {
		fail("reread original: %v", err)
	}
	if sha256.Sum256(nowBytes) != origHash {
		fail("original file was modified")
	}
	stlog("original file unchanged (sha256 verified)")

	// 8. Synthetic screenshot preview (never a real capture), then remove.
	var prevOK bool
	runOnUI(c.hwnd, func() {
		if err := c.setScreen(selftestSyntheticScreenJPEG()); err != nil {
			return
		}
		prevOK = len(c.pendingJPEG()) != 0 && c.screenPreview != nil &&
			isWindowVisible(c.hScreenPreview)
	})
	if !prevOK {
		fail("synthetic screenshot preview did not attach")
	}
	stlog("screenshot preview attached")
	shot("05-preview.png")
	runOnUI(c.hwnd, func() { c.clearScreen() })

	// 9. Plain chat turn (no attachment).
	var histBefore int
	runOnUI(c.hwnd, func() {
		c.clearAttach()
		setWindowText(c.hInput, "Say привет.")
		c.doSend()
		if !c.busy {
			fail("plain chat did not start")
		}
		histBefore = len(c.history)
	})
	lastReply := ""
	deadline = time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		runOnUI(c.hwnd, func() {
			if n := len(c.history); n > histBefore && c.history[n-1].Role == "assistant" {
				lastReply = c.history[n-1].Content
			}
		})
		if lastReply != "" {
			break
		}
	}
	if lastReply == "" {
		fail("no assistant reply for plain chat")
	}
	if !strings.Contains(lastReply, "привет") {
		fail("reply does not contain 'привет': %q", lastReply)
	}
	stlog("plain chat reply received")
	if os.Getenv("KITCHAN_SELFTEST_NOKEY") != "1" {
		shot("03-reply.png")
	}

	// 10. Check all turns and both inline panels without resizing.
	runOnUI(c.hwnd, func() {
		fixed := getWindowRect(c.hwnd)
		wa := c.wa()
		availH := wa.h() - max(2*c.px(transMargin), 48)
		capH := max(min(c.px(chatMinH), availH), min(c.px(chatMaxH), wa.h()*72/100, availH))
		// Conversation growth precedes the panel switches. Only the switches must keep the size fixed.
		startH := min(c.px(chatStartH), capH)
		if c.compact {
			capH = min(c.px(chatMaxH), availH)
		}
		wantH := min(max(startH, c.px(c.grownDIP)), capH)
		layoutOK = fixed.w() == min(c.px(chatW), wa.w()-2*c.px(transMargin)) &&
			fixed.h() == wantH && fixed.Top >= wa.Top && fixed.Bottom <= wa.Bottom &&
			fixed.Left >= wa.Left && fixed.Right <= wa.Right
		stlog("chat height=%d start=%d grown=%d cap=%d", fixed.h(), c.px(chatStartH), c.px(c.grownDIP), capH)
		for _, cmd := range []int{idUndoHistory, idReturn, idSessions, idReturn} {
			c.panelCommand(cmd)
			if cur := getWindowRect(c.hwnd); fixed != cur || isWindowVisible(c.hReturn) != (cmd != idReturn) {
				fail("panel %d: fixed=%v current=%v return=%t", cmd, fixed, cur, isWindowVisible(c.hReturn))
			}
			cr := getClientRect(c.hwnd)
			for _, h := range c.allChildren() {
				if !isWindowVisible(h) {
					continue
				}
				r := childRect(c.hwnd, h)
				if r.Left < 0 || r.Top < 0 || r.Right > cr.Right || r.Bottom > cr.Bottom || r.w() <= 0 || r.h() <= 0 {
					fail("panel %d: child %d bounds %v outside %v", cmd, h, r, cr)
				}
			}
		}
		body := strings.ReplaceAll(getWindowText(c.hTranscript), "\r", "")
		layoutOK = layoutOK && isWindowVisible(c.hTranscript)
		for _, e := range c.entries {
			if !strings.Contains(body, strings.ReplaceAll(e.text, "\r", "")) {
				fail("transcript missing entry of length %d", len(e.text))
			}
		}
	})
	if !layoutOK {
		fail("continuous transcript or inline panel geometry failed")
	}
	stlog("continuous history and fixed panels verified")
	shot("06-history.png")

	// 11. Reject a non-text file and a missing file.
	dir, err := os.MkdirTemp("", "attach-*")
	if err != nil {
		fail("attachment fixtures: %v", err)
	}
	defer os.Remove(dir)
	var missErr, binErr error
	runOnUI(c.hwnd, func() {
		missErr = c.attachPath(filepath.Join(dir, "missing.txt"))
	})
	if missErr == nil {
		fail("attachPath accepted a missing file")
	}
	bin := filepath.Join(dir, "fixture.bin")
	if err := os.WriteFile(bin, []byte("hello"), 0o600); err != nil {
		fail("binary fixture: %v", err)
	}
	defer os.Remove(bin)
	runOnUI(c.hwnd, func() { binErr = c.attachPath(bin) })
	if binErr == nil {
		fail("attachPath accepted a .bin file")
	}
	stlog("extension rejection verified")

	stlog("PASS all self-test checks")
	time.Sleep(300 * time.Millisecond)
	// Post WM_CLOSE so the mascot's owning thread calls DestroyWindow.
	postMsg(c.mascot.hwnd, wmClose, 0, 0)
}

// captureWindow BitBlts the real pixels under the window rect into a
// PNG — PrintWindow misses owner-drawn children in some environments.
func captureWindow(hwnd uintptr, path string) {
	r := getWindowRect(hwnd)
	w, h := r.w(), r.h()
	if w <= 0 || h <= 0 {
		return
	}
	hdcScreen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, hdcScreen)
	memDC, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBmp.Call(hdcScreen, uintptr(w), uintptr(h))
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(memDC, bmp)
	deselected := false
	defer func() {
		if !deselected {
			procSelectObject.Call(memDC, old)
		}
	}()
	if r2, _, _ := procBitBlt.Call(memDC, 0, 0, uintptr(w), uintptr(h),
		hdcScreen, uintptr(r.Left), uintptr(r.Top),
		uintptr(screenshotSRCCOPY|screenshotCAPTUREBLT)); r2 == 0 {
		return
	}
	// GetDIBits requires bmp not to be selected into any DC.
	procSelectObject.Call(memDC, old)
	deselected = true

	bi := bitmapInfo{}
	bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.BiWidth = w
	bi.Header.BiHeight = -h // top-down
	bi.Header.BiPlanes = 1
	bi.Header.BiBitCount = 32
	bi.Header.BiCompression = biRGB
	buf := make([]byte, w*h*4)
	procGetDIBits.Call(memDC, bmp, 0, uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bi)), uintptr(dibRGBColors))

	// BGRA -> RGBA for png encoding.
	img := image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	for i := 0; i+3 < len(buf) && i+3 < len(img.Pix); i += 4 {
		img.Pix[i+0] = buf[i+2]
		img.Pix[i+1] = buf[i+1]
		img.Pix[i+2] = buf[i+0]
		img.Pix[i+3] = 0xFF
	}
	f, err := os.Create(path)
	if err != nil {
		return
	}
	defer f.Close()
	png.Encode(f, img)
}
