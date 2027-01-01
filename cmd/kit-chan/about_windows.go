package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Standard DLGTEMPLATE in dialog units. Windows supplies keyboard navigation,
// screen reader labels, DPI scaling and the modal message loop.
type panelItem struct {
	id, kind, height uint16
	text             string
}

const (
	panelText  = 0xffff
	panelCheck = 3
	panelRadio = 9
)

var panelProc = syscall.NewCallback(func(h uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case 0x110: // WM_INITDIALOG
		user32.NewProc("CheckDlgButton").Call(h, 12, 1)
		return 1
	case wmCommand:
		id := wp & 65535
		if id >= 10 || id == 0 {
			return 0
		}
		for i := uintptr(10); i <= 13; i++ {
			if v, _, _ := user32.NewProc("IsDlgButtonChecked").Call(h, i); v == 1 {
				id |= 1 << i
			}
		}
		user32.NewProc("EndDialog").Call(h, id)
		return 1
	}
	return 0
})

func (m *mascot) panel(title string, items ...panelItem) (int, int) {
	if m.modal {
		return 2, 0
	}
	m.modal = true
	if m.chat != nil && m.chat.hwnd != m.hwnd && isWindowEnabled(m.chat.hwnd) {
		enableWindow(m.chat.hwnd, false)
		defer enableWindow(m.chat.hwnd, true)
	}
	defer func() { m.modal = false }()
	// DS_CENTER | DS_SETFONT | DS_MODALFRAME | WS_POPUP | WS_CAPTION | WS_SYSMENU
	data := []uint16{0x0840 | 0x80, 0x80c8, 0, 0, uint16(len(items)), 0, 0, 268, 0, 0, 0}
	data = append(data, u16buf(title)...)
	data = append(data, 10)
	data = append(data, u16buf("Segoe UI")...)
	y := uint16(8)
	for _, it := range items {
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		class, style, kind := uint16(0x80), uint16(0x5001), it.kind
		if kind == panelText {
			class, style, kind = 0x82, 0x5000, 0x80
		} // SS_NOPREFIX
		if it.id == 12 {
			style |= 2
		}
		if kind == panelRadio || kind == panelCheck {
			kind |= 0x2000
		}
		data = append(data, kind, style, 0, 0, 10, y, 248, it.height, it.id, 0xffff, class)
		data = append(data, u16buf(it.text)...)
		data = append(data, 0)
		y += it.height + 4
	}
	data[8] = y + 5
	instance, _, _ := procGetModuleHandleW.Call(0)
	r, _, _ := user32.NewProc("DialogBoxIndirectParamW").Call(instance, uintptr(unsafe.Pointer(&data[0])), m.hwnd, panelProc, 0)
	if int32(r) <= 0 {
		return 2, 0
	}
	return int(r & 255), int(r >> 10)
}

func (m *mascot) firstRun() {
	items := []panelItem{{0, panelText, 24, T("chat.greeting")}, {1, 1, 20, T("first.try")}, {3, 0, 20, T("first.connect")}}
	if m.canInstallLocal() {
		items = append(items, panelItem{4, 0, 20, T("menu.install_local")})
	}
	id, _ := m.panel(T("app.name"), items...)
	switch id {
	case 1:
		m.openChat()
	case 3:
		m.openChat()
		m.chat.openKeyPanel(true)
	case 4:
		m.onInstallLocal()
	}
}

func updateStatus(u *appUpdater, cfg appSettings) string {
	var lines []string
	if u == nil || u.cfg.PubKey == "" || os.Getenv("KITCHAN_NO_UPDATE") == "1" {
		lines = append(lines, T("update.disabled"))
	} else {
		last := cfg.UpdateChecks[checkPath(u.cfg.ExePath)].Last
		switch {
		case u.hasStagedUpdate():
			u.stageMu.Lock()
			meta, err := u.verifyStagedLocked()
			u.stageMu.Unlock()
			if err == nil {
				lines = append(lines, T("update.ready", meta.Version))
			} else {
				lines = append(lines, T("update.failed"))
			}
		case last != "":
			lines = append(lines, T("update.none", appVersion))
		default:
			lines = append(lines, T("update.waiting"))
		}
		if t, err := time.Parse(time.RFC3339, last); err == nil {
			lines = append(lines, T("update.last", t.Local().Format("2006-01-02 15:04")))
		}
	}
	for i := len(cfg.RolledBackVersions) - 1; i >= 0; i-- {
		if v := cfg.RolledBackVersions[i]; validRelease(v) {
			lines = append(lines, T("update.blocked", v))
			break
		}
	}
	return strings.Join(lines, "\r\n")
}

func (m *mascot) about(u *appUpdater, e *undoEngine) {
	location := T("about.portable")
	if !m.canInstallLocal() {
		location = installedExePath()
	}
	undo := T("guard.store")
	if tx, err := e.ListRecent(0); err == nil && e.view().health == StoreHealthReady {
		undo = T("about.undo", len(tx))
	}
	cfg := m.settings.load()
	status := updateStatus(u, cfg)
	sp := cfg.Spend.currentMonth(time.Now())
	spendLine := T("spend.about", formatUSD(sp.MonthUSD), sp.MonthRequests, sp.MonthInputTokens+sp.MonthOutputTokens)
	body := strings.Join([]string{"Kit-chan " + appVersion, location, status, undo, spendLine}, "\r\n\r\n")
	id, _ := m.panel(T("menu.about"), panelItem{0, panelText, 168, body}, panelItem{1, 1, 20, T("about.copy")}, panelItem{2, 0, 20, "OK"})
	if id == 1 {
		// Keep paths and any localized/custom text out of diagnostics.
		state := "pending"
		if u == nil || u.cfg.PubKey == "" || os.Getenv("KITCHAN_NO_UPDATE") == "1" {
			state = "disabled"
		} else if u.hasStagedUpdate() {
			state = "staged"
		} else if cfg.UpdateChecks[checkPath(u.cfg.ExePath)].Last != "" {
			state = "checked"
		}
		summary := fmt.Sprintf("Kit-chan %s\r\nWindows / DPI %d\r\nUpdates %s / blocked %d\r\n%s", appVersion, windowDPI(m.hwnd), state, len(cfg.RolledBackVersions), m.settings.recentEvents())
		if !copyTextToClipboard(m.hwnd, summary) {
			messageBox(m.hwnd, T("about.failed"), T("app.name"), mbOK|mbIconError)
		}
	}
}
