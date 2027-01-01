//go:build windows

package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"
)

func TestWelcomeCanvas(t *testing.T) {
	c := &chatWindow{
		dpi:   96,
		lineH: 20,
		entries: []entry{
			{id: 1, kind: eMeta, text: T("chat.greeting")},
		},
	}
	if !c.welcomeCanvasVisible() {
		t.Fatalf("expected welcomeCanvasVisible() to be true on initial eMeta greeting")
	}

	// Popular starter actions are shown directly without an extra reveal button.
	wl := c.computeWelcomeLayout(16, 54, 412)
	if !wl.valid {
		t.Fatalf("expected valid welcome layout")
	}
	if len(wl.lines) == 0 {
		t.Fatalf("expected at least 1 greeting line")
	}
	if wl.trigRect.w() != 0 {
		t.Fatalf("expected no separate reveal trigger rect, got %+v", wl.trigRect)
	}
	if len(wl.items) != 5 {
		t.Fatalf("expected 4 starters and More, got %d", len(wl.items))
	}
	if wl.threadRect != (rect{}) {
		t.Fatalf("expected no left vertical thread rect for starter grid, got %+v", wl.threadRect)
	}
	if wl.items[0].key != "files" || wl.items[1].key != "scam" || wl.items[2].key != "screen" || wl.items[3].key != "sort" || wl.items[4].key != "more" {
		t.Fatalf("unexpected default starter order: %+v", wl.items)
	}
	for i, it := range wl.items[:4] {
		r := it.hitRect
		if r.h() < 44 || r.w() != wl.items[0].hitRect.w() || i > 0 && r.Top < wl.items[i-1].hitRect.Bottom {
			t.Fatal(i, r)
		}
	}
	c.welcome = wl
	if hit := c.welcomeHitTest(wl.items[0].hitRect.Left+4, wl.items[0].hitRect.Top+4); hit != welcomeStarterFiles {
		t.Fatalf("expected hit=%d on first item, got %d", welcomeStarterFiles, hit)
	}

	// Starter positions must survive changes in usage.
	c.setStarterHits(map[string]int{"scam": 5, "pc_help": 2})
	c.welcome = c.computeWelcomeLayout(16, 54, 412)
	for i, item := range wl.items {
		if c.welcomeHitTest(item.hitRect.Left+4, item.hitRect.Top+4) != item.id {
			t.Fatal("starter moved", i)
		}
	}
}

func TestWelcomeResetOnCancelAndOptionalDump(t *testing.T) {
	dir := os.Getenv("KITCHAN_DUMP_DIR")
	if dir == "" {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer i18n.SetLanguage(i18n.Setting())
	i18n.SetLanguage("ru")
	m := &mascot{}
	c, err := newChatWindow(m, &keyStore{}, nil)
	if err != nil {
		t.Fatalf("newChatWindow: %v", err)
	}
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)

	dump := func(name string) {
		r := getClientRect(c.hwnd)
		w, h := int(r.w()), int(r.h())
		if w <= 0 || h <= 0 {
			t.Fatalf("invalid client rect %dx%d", w, h)
		}
		var bi bitmapInfo
		bi.Header.BiSize = uint32(unsafe.Sizeof(bi.Header))
		bi.Header.BiWidth = int32(w)
		bi.Header.BiHeight = -int32(h)
		bi.Header.BiPlanes = 1
		bi.Header.BiBitCount = 32
		bi.Header.BiCompression = biRGB
		screenDC, _, _ := procGetDC.Call(0)
		memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
		var bits unsafe.Pointer
		hbmp, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bi)), uintptr(dibRGBColors), uintptr(unsafe.Pointer(&bits)), 0, 0)
		oldBmp, _, _ := procSelectObject.Call(memDC, hbmp)

		// Paint card background, header, welcome canvas, composer frame, plus owner-drawn buttons.
		c.paintBubbleDC(memDC, r)
		for _, bh := range []uintptr{c.hClose, c.hMenuBtn, c.hNewChatBtn, c.hFileBtn, c.hScreenBtn, c.hSend, c.hKeySave, c.hKeyCancel, c.hKeyLink, c.hKeyRemove, c.hChipX, c.hScreenRemove} {
			if getWindowLongPtr(bh, gwlStyle)&wsVisible == 0 {
				continue
			}
			wr := getWindowRect(bh)
			p1 := point{wr.Left, wr.Top}
			p2 := point{wr.Right, wr.Bottom}
			procScreenToClient.Call(c.hwnd, uintptr(unsafe.Pointer(&p1)))
			procScreenToClient.Call(c.hwnd, uintptr(unsafe.Pointer(&p2)))
			dis := drawItemStruct{
				CtlType:  odtButton,
				HwndItem: bh,
				HDC:      memDC,
				RcItem:   rect{p1.X, p1.Y, p2.X, p2.Y},
			}
			if !isWindowEnabled(bh) {
				dis.ItemState = odsDisabled
			}
			c.drawButton(&dis)
		}
		for _, sh := range []struct {
			h    uintptr
			font uintptr
		}{
			{c.hKeyHint, c.fontSmallBold}, {c.hMissingKey, c.fontSmall},
			{c.hChip, c.fontSmall},
			{c.hScreenText, c.fontSmall},
		} {
			if getWindowLongPtr(sh.h, gwlStyle)&wsVisible == 0 {
				continue
			}
			wr := getWindowRect(sh.h)
			p1 := point{wr.Left, wr.Top}
			p2 := point{wr.Right, wr.Bottom}
			procScreenToClient.Call(c.hwnd, uintptr(unsafe.Pointer(&p1)))
			procScreenToClient.Call(c.hwnd, uintptr(unsafe.Pointer(&p2)))
			hr := rect{p1.X, p1.Y, p2.X, p2.Y}
			bubbleSetBkMode.Call(memDC, 1)
			oldF, _, _ := procSelectObject.Call(memDC, sh.font)
			bubbleSetTextColor.Call(memDC, uintptr(inkClr))
			procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(u16ptr(getWindowText(sh.h)))), ^uintptr(0),
				uintptr(unsafe.Pointer(&hr)), uintptr(dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis|dtNoPrefix))
			procSelectObject.Call(memDC, oldF)
		}

		raw := unsafe.Slice((*byte)(bits), w*h*4)
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				i := (y*w + x) * 4
				img.SetRGBA(x, y, color.RGBA{R: raw[i+2], G: raw[i+1], B: raw[i+0], A: 255})
			}
		}
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		_ = png.Encode(f, img)
		_ = f.Close()

		procSelectObject.Call(memDC, oldBmp)
		procDeleteObject.Call(hbmp)
		procDeleteDC.Call(memDC)
		procReleaseDC.Call(0, screenDC)
	}

	// 1. Initial state already shows popular starters directly
	c.fitWindow()
	hCollapsed := getWindowRect(c.hwnd).h()
	dump("welcome_initial.png")

	// Missing key keeps the request ready for submission.
	c.openKeyPanel(false)
	c.onWelcomeClick(welcomeStarterScam)
	if !c.welcomeCanvasVisible() || len(c.welcome.items) != 5 || getWindowText(c.hInput) != T("start.scam") {
		t.Fatal("starter draft")
	}
	c.closeKeyPanel()
	setWindowText(c.hInput, "")
	if hAfterPick := getWindowRect(c.hwnd).h(); hAfterPick != hCollapsed {
		t.Fatalf("expected constant height after picking starter: initial=%d after=%d", hCollapsed, hAfterPick)
	}
	dump("welcome_hint.png")

	// A file and screenshot share one row inside the composer.
	c.pendingAttachments = append(c.pendingAttachments, &attachment{name: "notes.txt", text: "hello"})
	setWindowText(c.hChip, "notes.txt (5 B)")
	_ = c.setScreen(testScreenJPEG(t))
	if c.rectChip.h() != c.rectScreenBar.h() {
		t.Fatalf("expected identical height for file chip (%d) and screenshot bar (%d)", c.rectChip.h(), c.rectScreenBar.h())
	}
	if hAtt := getWindowRect(c.hwnd).h(); hAtt != c.welcome.bounds.Bottom+c.rowsBelow() {
		t.Fatalf("incorrect attachment height: collapsed=%d att=%d", hCollapsed, hAtt)
	}
	dump("welcome_attachments.png")
	c.clearAttach()
	c.clearScreen()

	// The key card follows the welcome layout,
	// welcome canvas stays visible above, and all key controls stay inside rectComposer.
	c.hideAndResetIfIdle()
	c.openKeyPanel(false)
	if hKey := getWindowRect(c.hwnd).h(); hKey != c.welcome.bounds.Bottom+c.rowsBelow() {
		t.Fatalf("incorrect key card height: collapsed=%d key=%d", hCollapsed, hKey)
	}
	if !c.welcomeCanvasVisible() {
		t.Fatalf("expected welcome canvas to remain visible in composer-swap key mode")
	}
	for _, h := range []uintptr{c.hKeyHint, c.hKeyEdit, c.hKeyLink, c.hKeySave, c.hKeyCancel} {
		if getWindowLongPtr(h, gwlStyle)&wsVisible == 0 {
			t.Fatalf("expected key control %d visible in key mode", h)
		}
		wr := getWindowRect(h)
		p1 := point{wr.Left, wr.Top}
		p2 := point{wr.Right, wr.Bottom}
		procScreenToClient.Call(c.hwnd, uintptr(unsafe.Pointer(&p1)))
		procScreenToClient.Call(c.hwnd, uintptr(unsafe.Pointer(&p2)))
		if p1.X < c.rectComposer.Left || p1.Y < c.rectComposer.Top ||
			p2.X > c.rectComposer.Right || p2.Y > c.rectComposer.Bottom {
			t.Fatalf("key control %d (%v..%v) escaped composer %v", h, p1, p2, c.rectComposer)
		}
	}
	dump("welcome_key_mode.png")
	c.closeKeyPanel()
	if hClosed := getWindowRect(c.hwnd).h(); hClosed != hCollapsed {
		t.Fatalf("expected constant height after closing key mode: collapsed=%d closed=%d", hCollapsed, hClosed)
	}

	// 5. With a long transcript (needT=2000), dynamic upward growth expands up to chatMaxH/72%.
	c.entries = append(c.entries, entry{kind: eYou, text: "hi"}, entry{kind: eKit, text: "hello"})
	c.needT = c.px(2000)
	c.fitWindow()
	wantCap := min(c.px(chatMaxH), c.wa().h()*72/100)
	if hLong := getWindowRect(c.hwnd).h(); hLong <= hCollapsed || hLong > wantCap {
		t.Fatalf("expected upward growth within (%d..%d], got %d", hCollapsed, wantCap, hLong)
	}
}
