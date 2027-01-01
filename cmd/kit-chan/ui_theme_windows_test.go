package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestThemeContrast(t *testing.T) {
	p := uiPalette
	worst := 21.0
	check := func(f, b uint32) {
		t.Helper()
		r := wcagContrast(f, b)
		worst = min(worst, r)
		if r < 4.5 {
			t.Errorf("COLORREF %06x on %06x: %.3f", f, b, r)
		}
	}
	for _, b := range []uint32{p.surfaceBase, p.surfaceRaised, p.surfaceTinted, p.surfaceSoft} {
		for _, f := range []uint32{p.ink, p.inkSecondary, p.accentText, p.success, p.warning, p.danger, phClr, linkClr} {
			check(f, b)
		}
	}
	for _, b := range []uint32{p.surfaceHover, p.surfaceHoverAccent, p.borderWarm} {
		for _, f := range []uint32{p.ink, p.accentText, p.warning} {
			check(f, b)
		}
	}
	for _, b := range []uint32{p.accentStrong, p.accentText, p.success, p.warning, p.danger} {
		check(p.surfaceRaised, b)
	}
	check(p.blushInk, p.blushFill)
	for _, x := range choiceColors {
		check(x.text, x.fill)
		check(x.text, x.hover)
		check(x.text, x.border)
	}
	for _, ext := range []string{"MD", "PDF", "DOCX", "XLSX", "PNG", "OTHER"} {
		b, _, f := docBadgePalette(ext)
		check(f, b)
	}
	t.Logf("minimum %.3f, secondary on tinted %.3f", worst, wcagContrast(p.inkSecondary, p.surfaceTinted))
}

func TestThemeGeometry(t *testing.T) {
	c, path := folderChat(t)
	defer i18n.SetLanguage(i18n.Setting())
	i18n.SetLanguage("ru")
	c.wa = func() rect { return rect{0, 0, 1366, 768} }
	visible := func(h uintptr) bool { return getWindowLongPtr(h, gwlStyle)&wsVisible != 0 }
	for _, dpi := range []int32{96, 120, 144, 168, 192} {
		for _, large := range []bool{false, true} {
			c.dpi, c.largeText = dpi, large
			c.rebuildFonts()
			c.resetConversation()
			c.applyLanguage()
			check := func(state string) {
				t.Helper()
				c.fitWindow()
				cr := getClientRect(c.hwnd)
				wr := getWindowRect(c.hwnd)
				if wr.Left < 0 || wr.Top < 0 || wr.Right > 1366 || wr.Bottom > 768 {
					t.Fatal(dpi, large, state, wr)
				}
				taken := []rect{c.headerText}
				if c.welcomeCanvasVisible() {
					taken = append(taken, c.welcomeView)
					if c.welcomeView.h() < c.px(32) {
						t.Fatal(dpi, large, state, c.welcomeView)
					}
				}
				for _, h := range append(c.allChildren(), c.hGuard, c.hMissingKey) {
					if !visible(h) {
						continue
					}
					r := childRect(c.hwnd, h)
					if r.w() <= 0 || r.h() <= 0 || r.Left < 0 || r.Top < 0 || r.Bottom > cr.Bottom || r.Right > cr.Right {
						t.Fatal(dpi, large, state, r, cr)
					}
					for _, o := range taken {
						if intersectsCoach(r, o) {
							t.Fatal(dpi, large, state, getWindowText(h), r, o)
						}
					}
					taken = append(taken, r)
				}
				for _, h := range []uintptr{c.hNewChatBtn, c.hMenuBtn, c.hClose} {
					r := childRect(c.hwnd, h)
					if !visible(h) || min(r.h(), r.w()) < c.px(32) {
						t.Fatal(state, r)
					}
				}
			}
			check("start")
			height := getClientRect(c.hwnd).h()
			t.Log(dpi, large, height)
			if dpi == 96 && !large && (height < 380 || height > 420) {
				t.Errorf("start height %d", height)
			}
			if len(c.welcome.items) != 5 || c.rectComposer.Top-c.welcome.bounds.Bottom > c.px(32) {
				t.Fatal(dpi, large, c.rectComposer, c.welcome.bounds)
			}
			for i, it := range c.welcome.items {
				if i > 0 && it.hitRect.Top < c.welcome.items[i-1].hitRect.Bottom {
					t.Fatal(it)
				}
			}
			for i := 0; i < 5; i++ {
				c.pendingAttachments = append(c.pendingAttachments, &attachment{name: fmt.Sprintf("Бюджет-%d.xlsx", i), SheetCount: 3})
				if i == 0 {
					check("one")
					if len(c.trayRects) != 1 || !visible(c.hChipX) || !strings.Contains(getWindowText(c.hChip), "3 ") {
						t.Fatal("one", c.trayRects)
					}
				}
			}
			check("stack")
			if len(c.trayRects) != 1 || visible(c.hChipX) || !visible(c.trayToggle) {
				t.Fatal("stack")
			}
			c.trayCommand(idTrayToggle)
			check("expanded")
			if len(c.trayRects) != 6 {
				t.Fatal(c.trayRects)
			}
			for i, r := range c.trayRects {
				if r.Top < c.rectComposer.Top || r.Bottom > childRect(c.hwnd, c.hInput).Top {
					t.Fatal("tray", r)
				}
				for _, o := range c.trayRects[:i] {
					if intersectsCoach(r, o) {
						t.Fatal(r, o)
					}
				}
			}
			c.trayCommand(idTrayRemove + 2)
			if len(c.pendingAttachments) != 4 || c.pendingAttachments[2].name != "Бюджет-3.xlsx" {
				t.Fatal("individual removal")
			}
			c.trayCommand(idTrayClear)
			c.openKeyPanel(false)
			check("key")
			if c.rectKeyEdit.Top-childRect(c.hwnd, c.hMissingKey).Bottom > c.px(12) || !visible(c.hKeySave) {
				t.Fatal("key gap")
			}
			c.closeKeyPanel()
			c.resetConversation()
			c.onDropFolder(path)
			check("folder")
			targets := c.targets(c.hTranscript)
			if len(targets) != 3 || c.canvasIndex != -1 {
				t.Fatal("folder focus", targets)
			}
			for i, a := range targets {
				if a.area.Right > getClientRect(c.hTranscript).Right {
					t.Fatal(a)
				}
				for _, o := range targets[:i] {
					if intersectsCoach(o.area, a.area) {
						t.Fatal(a, o)
					}
				}
			}
		}
	}
}

func TestThemeChromeGDI(t *testing.T) {
	c := hiddenChat(t)
	c.resetConversation()
	process, _, _ := kernel32.NewProc("GetCurrentProcess").Call()
	resources := user32.NewProc("GetGuiResources")
	count := func() uintptr {
		n, _, _ := resources.Call(process, 0)
		if n == 0 {
			t.Fatal("GetGuiResources")
		}
		return n
	}
	paint := func() {
		c.fitWindow()
		invalidate(c.hwnd)
		sendMsg(c.hwnd, wmPaint, 0, 0)
		dc, _, _ := procGetDC.Call(c.hwnd)
		defer procReleaseDC.Call(c.hwnd, dc)
		sendMsg(c.hwnd, wmPrintClient, dc, 0)
		for h := range c.btnKind {
			if getWindowLongPtr(h, gwlStyle)&wsVisible != 0 {
				c.drawButton(&drawItemStruct{HDC: dc, HwndItem: h, RcItem: getClientRect(h)})
			}
		}
	}
	cycle := func() {
		c.sessions = []chatSession{{}}
		c.sessionsOpen = true
		paint()
		c.closePanels()
		c.recentTurns = []undoTurn{{}}
		c.undoHistoryOpen = true
		paint()
		c.closePanels()
		c.folderRows = []folderRow{{"Documents", true}}
		c.foldersOpen = true
		paint()
		c.closePanels()
		c.openKeyPanel(false)
		paint()
		c.closeKeyPanel()
		paint()
	}
	cycle()
	start := count()
	for i := 1; i <= 50; i++ {
		cycle()
		if i%10 == 0 {
			n := count()
			t.Log(i, start, n)
			if n > start {
				t.Fatalf("GDI %d -> %d", start, n)
			}
		}
	}
}

func TestThemeLocalBadgeAndStreamPosition(t *testing.T) {
	c := hiddenChat(t)
	c.resetConversation()
	c.setDropHighlight(true)
	if !c.dropHighlight {
		t.Fatal("drop")
	}
	c.setDropHighlight(false)
	c.localReply("Local", nil)
	c.fitWindow()
	c.renderTranscript()
	if !c.entries[c.latestKit()].localOnly || c.transcript.layout.bubbles[c.latestKit()].localRect.w() == 0 {
		t.Fatal("local badge")
	}
	c.appendKit(strings.Repeat("Long text ", 900))
	c.busy = true
	c.fitWindow()
	v := c.transcript
	v.scroll(v.maxScroll() - 1)
	y, h := v.scrollY, getWindowRect(c.hwnd).h()
	c.appendStream("New content ")
	c.updateLatest()
	if v.followTail || v.scrollY != y || getWindowLongPtr(c.hLatest, gwlStyle)&wsVisible == 0 || getWindowRect(c.hwnd).h() != h {
		t.Fatal(y, v.scrollY, v.followTail)
	}
}

func TestThemeReceiptReserve(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144, 168, 192} {
		l := transcriptLayout{dpi: dpi}
		l.width = l.px(430)
		m := fixedTranscript(l.px(9))
		l.addEntryLayout(m, eKit, "OK", "", strings.Repeat("Очень длинное описание ", 40), "Вернуть", nil, true)
		b := l.bubbles[0]
		if b.undoRect.w() < l.px(32) || len(b.labels) != 1 || b.undoRect.Right > b.rect.Right || intersectsCoach(b.labels[0].rect, b.undoRect) || intersectsCoach(b.localRect, b.labels[0].rect) {
			t.Fatal(dpi, b.undoRect, b.localRect, b.labels[0].rect)
		}
	}
}
