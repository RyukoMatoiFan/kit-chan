//go:build windows

package main

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func testPumpUntil(t *testing.T, done func() bool) {
	t.Helper()
	pumpUntilTimeout(t, 5*time.Second, done)
}
func pumpUntilTimeout(t *testing.T, timeout time.Duration, done func() bool) {
	t.Helper()
	peek := user32.NewProc("PeekMessageW")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var m wmsg
		for {
			ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1)
			if ok == 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for native UI state")
}

// testRenderBubble captures the real pixels under the window rect
// (BitBlt from the screen DC) — PrintWindow misses some children.
func testRenderBubble(t *testing.T, hwnd uintptr, path string) {
	t.Helper()
	// Surface the bubble over any occluding desktop windows, let DWM
	// compose a frame, then grab the real pixels.
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, uintptr(swpNoMove|swpNoSize|swpNoActivate|swpShowWindow))
	procSetWindowPos.Call(hwnd, ^uintptr(0), 0, 0, 0, 0, uintptr(swpNoMove|swpNoSize|swpNoActivate)) // HWND_TOPMOST
	procInvalidateRect.Call(hwnd, 0, 0)
	testPumpUntil(t, func() bool { return true })
	time.Sleep(150 * time.Millisecond)
	r := getWindowRect(hwnd)
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		t.Fatal("GetDC failed")
	}
	defer procReleaseDC.Call(0, dc)
	bmp, err := screenshotNewBitmap(dc, int(r.w()), int(r.h()))
	if err != nil {
		t.Fatal(err)
	}
	defer bmp.close()
	if ok, _, _ := procBitBlt.Call(bmp.dc, 0, 0, uintptr(r.w()), uintptr(r.h()), dc, uintptr(r.Left), uintptr(r.Top), screenshotSRCCOPY|screenshotCAPTUREBLT); ok == 0 {
		t.Fatal("BitBlt failed")
	}
	if err := bmp.deselect(); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, int(r.w()), int(r.h())))
	info := bitmapInfo{Header: bitmapInfoHeader{BiSize: uint32(unsafe.Sizeof(bitmapInfoHeader{})), BiWidth: r.w(), BiHeight: -r.h(), BiPlanes: 1, BiBitCount: 32}}
	rows, _, _ := procGetDIBits.Call(bmp.dc, bmp.bitmap, 0, uintptr(r.h()), uintptr(unsafe.Pointer(&img.Pix[0])), uintptr(unsafe.Pointer(&info)), 0)
	if rows != uintptr(r.h()) {
		t.Fatal("GetDIBits failed")
	}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2] = img.Pix[i+2], img.Pix[i]
		img.Pix[i+3] = 255
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// testLayoutContainment asserts every visible child sits inside the
// client rect and the window sits inside c.wa().
func testLayoutContainment(t *testing.T, c *chatWindow, tag string) {
	t.Helper()
	wr := getWindowRect(c.hwnd)
	wa := c.wa()
	if wr.Left < wa.Left || wr.Top < wa.Top || wr.Right > wa.Right || wr.Bottom > wa.Bottom {
		t.Fatalf("%s: window %v escapes work area %v", tag, wr, wa)
	}
	cr := getClientRect(c.hwnd)
	for _, h := range c.allChildren() {
		if !isWindowVisible(h) || h == c.hAccInput {
			continue
		}
		r := childRect(c.hwnd, h)
		if r.Left < -1 || r.Top < -1 || r.Right > cr.Right+1 || r.Bottom > cr.Bottom+1 {
			t.Fatalf("%s: child %d at %v escapes client %v", tag, h, r, cr)
		}
	}
}

func TestNativeVisionFlow(t *testing.T) {
	if os.Getenv("KITCHAN_NATIVE_TEST") != "1" {
		t.Skip("requires explicit opt-in and an interactive Windows desktop")
	}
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
	ks := &keyStore{path: filepath.Join(os.TempDir(), fmt.Sprintf("kit-vision-fake-key-%d.dat", time.Now().UnixNano()))}
	srv, rec := newFakeAPI(t, 200, okReply("вижу"), 0)
	client := &apiClient{provider: "deepseek", endpoint: srv.URL, model: "deepseek-flash", timeout: 5 * time.Second, hc: srv.Client()}
	c, err := newChatWindow(m, ks, client)
	if err != nil {
		t.Fatal(err)
	}
	m.chat = c
	c.debugFit = func(s string) { t.Logf("fit: %s", s) }
	data := testScreenJPEG(t)
	var called, hidden atomic.Int32
	c.captureScreen = func() ([]byte, error) {
		called.Add(1)
		if !isWindowVisible(c.hwnd) {
			hidden.Store(1)
		}
		return data, nil
	}
	c.showBeside(m.hwnd)
	if !isWindowVisible(c.hwnd) {
		t.Fatal("bubble not visible")
	}
	style := getWindowLongPtr(c.hwnd, gwlStyle)
	if style&wsCaption != 0 {
		t.Fatal("bubble has a caption")
	}
	if c.keyOpen {
		t.Fatal("local startup opened key composer")
	}
	testLayoutContainment(t, c, "open")
	t.Logf("open: needT=%d wr=%v cr=%v keyOpen=%v", c.needT, getWindowRect(c.hwnd), getClientRect(c.hwnd), c.keyOpen)
	if path := os.Getenv("KITCHAN_VISION_UI_RENDER"); path != "" {
		testRenderBubble(t, c.hwnd, filepath.Join(filepath.Dir(path), "bubble-open.png"))
	}
	c.openKeyPanel(false)
	setFocus(c.hKeyEdit)
	sendMsg(c.hKeyEdit, wmKeyDown, vkTab, 0)
	if focus := getFocus(); focus == 0 || focus == c.hKeyEdit {
		t.Fatal("Tab did not move focus")
	}
	sendMsg(c.hKeyEdit, wmKeyDown, vkEscape, 0)
	if isWindowVisible(c.hwnd) {
		t.Fatal("Escape did not dismiss the bubble")
	}
	c.showBeside(m.hwnd)
	// Dismissing key mode via × reveals normal composer; sending a draft re-opens key mode and preserves draft.
	c.closeKeyPanel()
	setWindowText(c.hInput, "Привет")
	c.doSend()
	t.Logf("onboard: needT=%d wr=%v cr=%v keyOpen=%v", c.needT, getWindowRect(c.hwnd), getClientRect(c.hwnd), c.keyOpen)
	if !c.keyOpen || !c.pendingSend {
		t.Fatal("first send did not raise the inline key panel")
	}
	if getWindowLongPtr(c.hKeyEdit, gwlStyle)&esPassword == 0 {
		t.Fatal("key edit is not masked")
	}
	if !strings.Contains(getWindowText(c.hKeyLink), "platform.deepseek.com") {
		t.Fatal("official key link missing")
	}
	if strings.TrimSpace(getWindowText(c.hInput)) != "Привет" {
		t.Fatal("draft lost while asking for the key")
	}
	testLayoutContainment(t, c, "keypanel")
	if path := os.Getenv("KITCHAN_VISION_UI_RENDER"); path != "" {
		testRenderBubble(t, c.hwnd, filepath.Join(filepath.Dir(path), "bubble-onboarding.png"))
	}
	// A deliberate save resumes exactly once — no duplicate request.
	setWindowText(c.hKeyEdit, "fake-local-test-key")
	c.keyPanelSave()
	if !ks.has() || c.keyOpen {
		t.Fatal("key was not saved or panel stayed open")
	}
	testPumpUntil(t, func() bool { return !c.busy })
	if rec.n.Load() != 1 {
		t.Fatalf("pending send resumed %d times, want 1", rec.n.Load())
	}
	if n := len(c.history); n != 2 {
		t.Fatalf("history after resume = %d entries, want 2", n)
	}

	// Simulate a long answer: the transcript must scroll inside the fixed card.
	longReply := strings.Repeat("Отвечаю подробно. ", 40)
	c.entries = append(c.entries, entry{kind: eYou, text: "вопрос"}, entry{kind: eKit, text: longReply})
	c.needT = c.px(2000)
	c.renderTranscript()
	c.fitWindow()
	t.Logf("grown: needT=%d wr=%v cr=%v wa=%v", c.needT, getWindowRect(c.hwnd), getClientRect(c.hwnd), c.wa())
	testLayoutContainment(t, c, "grown")
	if path := os.Getenv("KITCHAN_VISION_UI_RENDER"); path != "" {
		testRenderBubble(t, c.hwnd, filepath.Join(filepath.Dir(path), "bubble-grown.png"))
	}
	// Every turn remains accessible before and after either inline panel.
	fixed := getWindowRect(c.hwnd)
	for _, cmd := range []int{idUndoHistory, idReturn, idSessions, idReturn} {
		if !strings.Contains(getWindowText(c.hTranscript), c.initialGreeting()) || !strings.Contains(getWindowText(c.hTranscript), longReply) {
			t.Fatal("continuous transcript lost a turn")
		}
		c.panelCommand(cmd)
		if getWindowRect(c.hwnd) != fixed {
			t.Fatal("panel moved the card")
		}
		testLayoutContainment(t, c, "inline history")
	}
	if !isWindowVisible(c.hTranscript) {
		t.Fatal("transcript not restored")
	}

	// Constrained work area: the bubble must clamp inside.
	c.wa = func() rect { return rect{0, 0, 760, 420} }
	c.needT = c.px(3000)
	c.fitWindow()
	testLayoutContainment(t, c, "tiny-workarea")
	c.wa = workArea
	c.needT = c.px(minTransH)
	c.fitWindow()

	// DPI sweep: geometry must scale consistently without overflow.
	for _, dpi := range []int32{96, 120, 144, 168, 192} {
		c.dpi = dpi
		c.rebuildFonts()
		c.needT = c.px(minTransH)
		c.fitWindow()
		testLayoutContainment(t, c, fmt.Sprintf("dpi-%d", dpi))
	}
	c.dpi = bubblePrimaryDPI()
	c.rebuildFonts()
	c.needT = c.px(minTransH)
	c.fitWindow()

	// Force fallback hide-before-capture path to verify it still hides cleanly.
	c.excludeCaptureOK = false
	c.startCapture()
	if isWindowVisible(c.hwnd) {
		t.Fatal("bubble was not hidden before capture")
	}
	testPumpUntil(t, func() bool { return !c.capturing })
	if called.Load() != 1 || hidden.Load() != 1 || !bytes.Equal(c.pendingJPEG(), data) || c.screenPreview == nil || !isWindowVisible(c.hwnd) {
		t.Fatal("fake capture did not hide, attach, preview, and restore")
	}
	preview := childRect(c.hwnd, c.hScreenPreview)
	if preview.w() <= 0 || 2*preview.w() != 3*preview.h() || preview.Top < c.rectComposer.Top || preview.Bottom > childRect(c.hwnd, c.hInput).Top {
		t.Fatal("preview", preview, c.rectComposer)
	}
	if path := os.Getenv("KITCHAN_VISION_UI_RENDER"); path != "" {
		testRenderBubble(t, c.hwnd, path)
		c.pendingAttachments = append(c.pendingAttachments, &attachment{name: "пример.md", path: "пример.md", text: "текст"})

		c.fitWindow()
		testRenderBubble(t, c.hwnd, filepath.Join(filepath.Dir(path), "bubble-full.png"))
		c.removePending(false)
		c.fitWindow()
	}
	setWindowText(c.hInput, "Что это?")
	c.doSend()
	testPumpUntil(t, func() bool { return !c.busy })
	if !bytes.Contains(rec.body, []byte("image_url")) {
		t.Fatal("attached image absent from local mock request")
	}
	for _, item := range c.history {
		if len(item.Image) != 0 {
			t.Fatal("image retained in history")
		}
	}
	if len(c.pendingJPEG()) != 0 || c.screenPreview != nil {
		t.Fatal("sent screenshot is still attached")
	}
	setWindowText(c.hInput, "Спасибо")
	c.doSend()
	testPumpUntil(t, func() bool { return !c.busy })
	if bytes.Contains(rec.body, []byte("image_url")) {
		t.Fatal("removed image resent to local mock")
	}

	// Repeated clicks on mascot must keep chat open (never close it back).
	m.openChat()
	m.openChat()
	if !isWindowVisible(c.hwnd) {
		t.Fatal("double/repeated openChat closed the bubble")
	}

	// Dragging Kit-chan must move the visible chat panel synchronously with her.
	beforeChat := getWindowRect(c.hwnd)
	origX, origY := m.x, m.y
	m.moveTo(origX-120, origY-80)
	afterChat := getWindowRect(c.hwnd)
	if afterChat.Left == beforeChat.Left && afterChat.Top == beforeChat.Top {
		t.Fatalf("chat panel did not follow mascot drag: before=%v after=%v", beforeChat, afterChat)
	}
	m.moveTo(origX, origY)

	// Settings: the Key… button toggles a manage-mode panel; Remove is
	// offered only when a key is stored.
	c.toggleKeyPanel()
	if !c.keyOpen || !c.keyManage || !isWindowVisible(c.hKeyRemove) {
		t.Fatal("manage key panel did not open with Remove")
	}
	c.toggleKeyPanel()
	if c.keyOpen {
		t.Fatal("key panel did not toggle closed")
	}
	c.toggleKeyPanel()
	sendMsg(c.hwnd, wmCommand, idKeyCancel, 0)
	if c.keyOpen {
		t.Fatal("key panel did not close on Позже")
	}
}

// These classes bind a Go method to a specific window instance. Release
// them after DestroyWindow so later tests get their own callbacks.
func unregisterTestClass(t *testing.T, name string) {
	t.Helper()
	if ok, _, err := user32.NewProc("UnregisterClassW").Call(uintptr(unsafe.Pointer(u16ptr(name))), hInstance()); ok == 0 {
		t.Errorf("unregister %s: %v", name, err)
	}
}
