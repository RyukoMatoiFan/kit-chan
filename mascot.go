//go:build windows

package main

import (
	"math"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const timerGlide = 1007

const mascotClass = "KitChanMascot"

// mascot is the small always-on-top clickable whale-girl that owns the
// tray icon and app lifetime: when it is destroyed the app exits.
type mascot struct {
	settings   *settingsStore
	hwnd       uintptr
	dpi        int32
	art        *dib
	sprites    *spriteLibrary
	anim       *animEngine
	surface    layeredSurface
	chat       *chatWindow
	tray       *trayIcon
	dragging   bool
	didDrag    bool
	hoverTrack bool
	dragStart  point // screen coordinates at LButtonDown
	wndStart   point // window Left/Top at LButtonDown
	x, y       int32 // current screen position
	quietMode  bool
	hidden10m  bool
	menuLangs  []langInfo

	glideActive                     bool
	glideFrom, glideTarget          point
	glideStart                      time.Time
	glideDur                        time.Duration
	coachAway, userMovedDuringCoach bool
	homePos                         point
	instantGlideFn                  func() bool

	f1HotkeyEnabled    bool
	f1HotkeyRegistered bool
	hideFromCapture    bool
	isFullscreenFn     func() bool
	registerF1Fn       func(hwnd uintptr) bool
	unregisterF1Fn     func(hwnd uintptr)
	getForegroundFn    func() uintptr

	// Optional hooks for settings, autostart, updates and animation.
	onPositionChanged        func(x, y int32)
	onQuietChanged           func(on bool)
	onLargeTextToggle        func(on bool)
	onLanguageChanged        func(setting string)
	onAutostartToggle        func()
	isAutostartOn            func() bool
	onF1HotkeyChanged        func(on bool)
	onHideFromCaptureChanged func(on bool)
	onInstallLocal           func()
	canInstallLocal          func() bool
	onCheckUpdates           func()
	onAbout, onUninstall     func()
	modal                    bool
	onUpdateIdleTimer        func()
	onDestroy                func()
}

func newMascot(art *dib) (*mascot, error) {
	initWindowMessages()
	initDPI := bubblePrimaryDPI()
	m := &mascot{art: art, dpi: initDPI}
	if m.art == nil || initDPI != 96 {
		if d, err := loadMascotDIBForDPI(artworkPNG, m.dpi); err == nil {
			m.art = d
		}
	}

	wa := workArea()
	w, h := m.art.W, m.art.H
	m.x = wa.Right - w - 12
	m.y = wa.Bottom - h - 18

	cb := syscall.NewCallback(m.wndProc)
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         0,
		LpfnWndProc:   cb,
		HInstance:     hInstance(),
		HCursor:       loadCursor(idcHand),
		LpszClassName: u16ptr(mascotClass),
	}
	if r, _, e := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		// Class may already be registered inside unit tests.
		if e != syscall.Errno(1410) { // ERROR_CLASS_ALREADY_EXISTS
			return nil, e
		}
	}

	hwnd, _, e := procCreateWindowExW.Call(
		uintptr(wsExLayered|wsExTopmost|wsExToolWindow|wsExNoActivate),
		uintptr(unsafe.Pointer(u16ptr(mascotClass))),
		uintptr(unsafe.Pointer(u16ptr(T("app.name")))),
		uintptr(wsPopup),
		uintptr(m.x), uintptr(m.y), uintptr(w), uintptr(h),
		0, 0, uintptr(hInstance()),
		uintptr(unsafe.Pointer(m)))
	if hwnd == 0 {
		return nil, e
	}
	m.hwnd = hwnd
	m.dpi = windowDPI(hwnd)
	m.sprites = newSpriteLibrary(m.dpi)
	if m.dpi == initDPI && m.art != nil {
		m.sprites.cache[sprIdle] = m.art
	} else if d := m.sprites.get(sprIdle); d != nil {
		m.art = d
	} else if d, err := loadMascotDIBForDPI(artworkPNG, m.dpi); err == nil {
		m.art = d
	}
	m.anim = newAnimEngine(animEnv{
		isChatVisible: func() bool {
			return m.chat != nil && m.chat.hwnd != 0 && isWindowVisible(m.chat.hwnd)
		},
		isQuiet: func() bool { return m.quietMode },
		profile: func() userProfile {
			if m.chat != nil {
				return m.chat.profile
			}
			return userProfile{}
		},
	})
	m.x, m.y = clampToRect(m.x, m.y, m.art.W, m.art.H, monitorWorkArea(hwnd), 4)
	_ = m.renderCurrent()
	showWindow(hwnd, swShow)
	procSetTimer.Call(hwnd, uintptr(timerAnim), 66, 0)
	return m, nil
}

func (m *mascot) renderAnimFrame(f animFrame) {
	if m.hwnd == 0 {
		return
	}
	target := m.art
	var srcRaw, blendRaw *dib
	if m.sprites != nil {
		srcRaw = m.sprites.getRaw(f.Sprite)
		if f.BlendAlpha > 0.005 {
			blendRaw = m.sprites.getRaw(f.BlendSprite)
		}
		if target == nil {
			target = m.sprites.get(sprIdle)
		}
	}
	if target == nil {
		return
	}
	if err := m.surface.ensure(target.W, target.H); err != nil {
		return
	}
	if srcRaw != nil {
		_, padPx := mascotDimensionsForDPI(m.dpi)
		composeAnimFrameFromRaw(m.surface.bits, int(target.W), int(target.H), padPx, srcRaw, blendRaw, m.art, f)
	} else {
		var blendSrc *dib
		if m.sprites != nil && f.BlendAlpha > 0.005 {
			blendSrc = m.sprites.get(f.BlendSprite)
		}
		composeAnimFrameBlended(m.surface.bits, int(target.W), int(target.H), target, blendSrc, f)
	}
	_ = m.surface.commit(m.hwnd, m.x, m.y)
	delay := f.NextDelayMs
	if delay < 25 {
		delay = 25
	}
	procSetTimer.Call(m.hwnd, uintptr(timerAnim), uintptr(delay), 0)
}

func (m *mascot) triggerAnimEvent(kind string) {
	if m.anim == nil {
		return
	}
	switch kind {
	case "thinking":
		wasSad := m.anim.IsSad()
		if !m.anim.OnSend() && !wasSad {
			return
		}
	case "sad", "error":
		m.anim.OnSad()
	case "clear_sad":
		if !m.anim.IsSad() {
			return
		}
		m.anim.ClearSad()
	case "happy":
		m.anim.OnReplyReady()
	case "rescue":
		m.anim.OnRescueWave()
	default:
		return
	}
	m.renderAnimFrame(m.anim.Step())
}

func hInstance() uintptr {
	h, _, _ := procGetModuleHandleW.Call(0)
	return h
}

func (m *mascot) renderCurrent() error {
	if m.hwnd == 0 || m.art == nil {
		return nil
	}
	return m.surface.present(m.hwnd, m.x, m.y, m.art)
}

func (m *mascot) moveTo(x, y int32) {
	m.x, m.y = x, y
	if m.hwnd != 0 {
		procSetWindowPos.Call(m.hwnd, 0,
			uintptr(x), uintptr(y), 0, 0,
			uintptr(swpNoSize|swpNoZOrder|swpNoActivate))
	}
	if m.chat != nil && m.chat.hwnd != 0 && isWindowVisible(m.chat.hwnd) {
		m.chat.followMascot(m.hwnd)
	}
}

func cubicEaseOut(t float64) float64 {
	u := 1 - clamp01(t)
	return 1 - u*u*u
}

func (m *mascot) stopGlide() {
	if m.glideActive && m.hwnd != 0 {
		procKillTimer.Call(m.hwnd, timerGlide)
	}
	m.glideActive = false
}

func (m *mascot) glideTo(x, y int32, dur time.Duration) {
	instant := m.instantGlideFn
	if instant == nil {
		instant = func() bool {
			return !areWindowsAnimationsEnabled() || getSystemMetrics(0x1000) != 0 || (m.chat != nil && m.chat.remote)
		}
	}
	target := point{x, y}
	if dur <= 0 || m.hwnd == 0 || instant() {
		m.stopGlide()
		m.glideTarget = target
		m.moveTo(x, y)
		return
	}
	if m.glideActive && m.glideTarget == target {
		return
	}
	m.stopGlide()
	m.glideTarget = target
	m.glideFrom = point{m.x, m.y}
	if m.glideFrom == target {
		return
	}
	m.glideStart, m.glideDur = time.Now(), dur
	if id, _, _ := procSetTimer.Call(m.hwnd, timerGlide, 16, 0); id == 0 {
		m.moveTo(x, y)
		return
	}
	m.glideActive = true
}

func (m *mascot) tickGlide(now time.Time) {
	if !m.glideActive {
		return
	}
	elapsed := now.Sub(m.glideStart)
	if elapsed >= m.glideDur {
		m.stopGlide()
		m.moveTo(m.glideTarget.X, m.glideTarget.Y)
		return
	}
	t := cubicEaseOut(float64(elapsed) / float64(m.glideDur))
	lerp := func(a, b int32) int32 { return a + int32(math.Round(float64(b-a)*t)) }
	m.moveTo(lerp(m.glideFrom.X, m.glideTarget.X), lerp(m.glideFrom.Y, m.glideTarget.Y))
}

func (m *mascot) flyForCoach(x, y int32) {
	if m.hidden10m || m.userMovedDuringCoach || m.dragging {
		return
	}
	if !m.coachAway {
		m.homePos = point{m.x, m.y}
		// A new guide may interrupt the return flight.
		if m.glideActive {
			m.homePos = m.glideTarget
		}
		m.coachAway = true
	} else if (m.glideActive && m.glideTarget == (point{x, y})) || (!m.glideActive && m.x == x && m.y == y) {
		if m.hwnd != 0 {
			procSetWindowPos.Call(m.hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
		}
		return
	}
	if m.hwnd != 0 {
		procSetWindowPos.Call(m.hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	}
	m.glideTo(x, y, 300*time.Millisecond)
}

func (m *mascot) returnHome() {
	away, manual := m.coachAway, m.userMovedDuringCoach
	m.coachAway, m.userMovedDuringCoach = false, false
	if !away || manual || m.dragging && m.didDrag {
		return
	}
	x, y := m.homePos.X, m.homePos.Y
	if m.art != nil && m.hwnd != 0 {
		// Resolve the home monitor again in case the display layout changed.
		r := rect{x, y, x + m.art.W, y + m.art.H}
		hm, _, _ := user32.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&r)), monitorDefaultToNearest)
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		wa := monitorWorkArea(m.hwnd)
		if ok, _, _ := procGetMonitorInfoW.Call(hm, uintptr(unsafe.Pointer(&mi))); ok != 0 {
			wa = mi.RcWork
		}
		x, y = clampToRect(x, y, m.art.W, m.art.H, wa, 4)
	}
	m.glideTo(x, y, 300*time.Millisecond)
}

func (m *mascot) ensureVisibleOnMonitor() {
	if m.hwnd == 0 || m.art == nil {
		return
	}
	wa := monitorWorkArea(m.hwnd)
	nx, ny := clampToRect(m.x, m.y, m.art.W, m.art.H, wa, 4)
	if nx != m.x || ny != m.y {
		m.moveTo(nx, ny)
	}
}

func (m *mascot) rescueToPrimaryCorner() {
	m.stopGlide()
	m.coachAway, m.userMovedDuringCoach = false, false
	wasHidden := m.hidden10m
	if m.hidden10m {
		m.hidden10m = false
		procKillTimer.Call(m.hwnd, uintptr(timerUnhide))
	}
	wa := workArea()
	m.x = wa.Right - m.art.W - 12
	m.y = wa.Bottom - m.art.H - 18
	m.moveTo(m.x, m.y)
	_ = m.renderCurrent()
	showWindow(m.hwnd, swShow)
	procSetWindowPos.Call(m.hwnd, hwndTopmost, 0, 0, 0, 0, uintptr(swpNoMove|swpNoSize|swpNoActivate))
	if wasHidden {
		procSetTimer.Call(m.hwnd, uintptr(timerAnim), 500, 0)
	}
	m.triggerAnimEvent("rescue")
	m.openChat()
}

func (m *mascot) hideFor10Min() {
	// Do not reappear at a temporary coach position after the timeout.
	restore := (m.coachAway || m.glideActive) && !m.userMovedDuringCoach && !m.didDrag
	m.stopGlide()
	m.coachAway, m.userMovedDuringCoach = false, false
	m.hidden10m = true
	procKillTimer.Call(m.hwnd, uintptr(timerAnim))
	if m.chat != nil {
		m.chat.tts.Stop()
		m.chat.closePlayBar()
		m.chat.coachHidden = false
		m.chat.dismissOverlay()
		showWindow(m.chat.hwnd, swHide)
	}
	showWindow(m.hwnd, swHide)
	if restore {
		m.moveTo(m.homePos.X, m.homePos.Y)
	}
	procSetTimer.Call(m.hwnd, uintptr(timerUnhide), 10*60*1000, 0)
}

func (m *mascot) unhide() {
	m.hidden10m = false
	procKillTimer.Call(m.hwnd, uintptr(timerUnhide))
	m.ensureVisibleOnMonitor()
	_ = m.renderCurrent()
	showWindow(m.hwnd, swShow)
	procSetTimer.Call(m.hwnd, uintptr(timerAnim), 500, 0)
}

func (m *mascot) beginDrag(startPt point) {
	m.stopGlide()
	m.dragStart = startPt
	if m.hwnd != 0 {
		wr := getWindowRect(m.hwnd)
		m.wndStart = point{wr.Left, wr.Top}
	} else {
		m.wndStart = point{m.x, m.y}
	}
	m.dragging = true
	m.didDrag = false
}

func (m *mascot) updateDrag(cur point) bool {
	if !m.dragging {
		return false
	}
	dx := cur.X - m.dragStart.X
	dy := cur.Y - m.dragStart.Y
	tx, ty := dragThresholds()
	if !m.didDrag && (abs32(dx) >= tx || abs32(dy) >= ty) {
		m.didDrag = true
		if m.anim != nil {
			m.anim.OnDragStart()
			m.renderAnimFrame(m.anim.Step())
		}
	}
	if m.didDrag {
		m.moveTo(m.wndStart.X+dx, m.wndStart.Y+dy)
	}
	return m.didDrag
}

func (m *mascot) finishDrag(release func()) bool {
	if !m.dragging {
		return false
	}
	wasDrag := m.didDrag
	m.dragging = false
	m.didDrag = false
	if release != nil {
		release()
	}
	if wasDrag {
		m.ensureVisibleOnMonitor()
		if m.anim != nil {
			m.anim.OnDragEnd()
			m.renderAnimFrame(m.anim.Step())
		}
		if m.coachAway {
			m.homePos = point{m.x, m.y}
			m.userMovedDuringCoach = true
			if m.chat != nil {
				m.chat.renderCoach()
			}
		}
		if m.onPositionChanged != nil {
			m.onPositionChanged(m.x, m.y)
		}
	}
	return wasDrag
}

func (m *mascot) cancelDrag() {
	if m.dragging && m.didDrag && m.anim != nil {
		m.anim.OnDragEnd()
		m.renderAnimFrame(m.anim.Step())
	}
	m.dragging = false
	m.didDrag = false
}

func (m *mascot) wndProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	if wmTaskbarCreated != 0 && msg == wmTaskbarCreated {
		if m.tray != nil {
			m.tray.readd()
		}
		return 0
	}
	if wmRescueActivate != 0 && msg == wmRescueActivate {
		m.rescueToPrimaryCorner()
		return 1
	}

	switch msg {
	case wmLButtonDown:
		pt := point{}
		if cur, ok := getCursorPos(); ok {
			pt = cur
		}
		m.beginDrag(pt)
		procSetCapture.Call(hwnd)
		return 0

	case wmMouseMove:
		if m.dragging {
			if cur, ok := getCursorPos(); ok {
				m.updateDrag(cur)
			}
		} else if m.anim != nil && m.art != nil {
			if !m.hoverTrack {
				m.hoverTrack = true
				trackLeave(hwnd)
			}
			lx := int32(int16(lp & 0xFFFF))
			ly := int32(int16((lp >> 16) & 0xFFFF))
			if m.anim.OnMouseMove(lx, ly, m.art.W, m.art.H) {
				m.renderAnimFrame(m.anim.Step())
			}
		}
		return 0

	case wmMouseLeave:
		m.hoverTrack = false
		if m.anim != nil {
			m.anim.OnMouseLeave()
		}
		return 0

	case wmLButtonUp:
		if m.dragging {
			wasDrag := m.finishDrag(func() { procReleaseCapture.Call() })
			if !wasDrag {
				if m.anim != nil {
					m.anim.OnClick()
					m.renderAnimFrame(m.anim.Step())
				}
				// Single and double click BOTH open/focus chat (never close it).
				m.openChat()
			}
		}
		return 0

	case wmLButtonDblClk:
		m.openChat()
		return 0

	case wmCaptureChanged:
		m.cancelDrag()
		return 0

	case wmCoach:
		// Reflow after SetWindowPos finishes crossing a DPI boundary.
		if m.coachAway && m.chat != nil && !m.userMovedDuringCoach {
			m.chat.renderCoach()
		}
		return 0

	case wmDPIChanged:
		newDPI := int32(loword(wp))
		if newDPI >= 48 && newDPI <= 768 && newDPI != m.dpi {
			m.dpi = newDPI
			if m.sprites != nil {
				m.sprites.setDPI(m.dpi)
				if d := m.sprites.get(sprIdle); d != nil {
					m.art = d
				}
			} else if d, err := loadMascotDIBForDPI(artworkPNG, m.dpi); err == nil {
				m.art = d
			}
			if lp != 0 {
				var sr rect
				procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&sr)), lp, unsafe.Sizeof(sr))
				m.x, m.y = sr.Left, sr.Top
			}
			m.ensureVisibleOnMonitor()
			_ = m.renderCurrent()
			if m.coachAway && !m.dragging {
				postMsg(hwnd, wmCoach, 0, 0)
			}
		}
		return 0

	case wmDisplayChange:
		m.ensureVisibleOnMonitor()
		return 0

	case wmTimer:
		switch wp {
		case timerGlide:
			m.tickGlide(time.Now())
		case uintptr(timerUnhide):
			m.unhide()
		case uintptr(timerAnim):
			if !m.hidden10m && m.anim != nil {
				m.renderAnimFrame(m.anim.Step())
			}
		case uintptr(timerUpdateIdle):
			if m.onUpdateIdleTimer != nil {
				m.onUpdateIdleTimer()
			}
		case uintptr(timerHotkeyPoll):
			m.syncF1Hotkey()
		}
		return 0

	case wmHotkey:
		if int32(wp) == idHotkeyF1 {
			m.handleF1Hotkey()
		}
		return 0

	case wmAppTrayIcon:
		switch uint32(lp & 0xFFFF) {
		case wmLButtonUp, wmLButtonDblClk:
			if m.hidden10m || !isWindowVisible(hwnd) {
				m.unhide()
			}
			m.openChat()
		case wmRButtonUp, wmContextMenu:
			pt, _ := getCursorPos()
			m.showContextMenu(pt.X, pt.Y)
		}
		return 0

	case wmContextMenu:
		x := int32(int16(lp & 0xFFFF))
		y := int32(int16(lp >> 16))
		if x == -1 && y == -1 {
			wr := getWindowRect(hwnd)
			x, y = wr.Left, wr.Top
		}
		m.showContextMenu(x, y)
		return 0

	case wmCommand:
		id := int(loword(wp))
		switch {
		case id == idProfile:
			if m.chat != nil {
				m.openChat()
				m.chat.openProfilePanel()
			}
		case id == idMenuUndo:
			if m.hidden10m || !isWindowVisible(hwnd) {
				m.unhide()
			}
			m.openChat()
			if m.chat != nil && !m.chat.undoHistoryOpen {
				m.chat.panelCommand(idUndoHistory)
			}
		case id == idMenuAllowed:
			m.chooseAllowedFolder()
		case id == idMenuChat:
			if m.hidden10m || !isWindowVisible(hwnd) {
				m.unhide()
			}
			m.openChat()
		case id == idMenuHide10m:
			m.hideFor10Min()
		case id == idMenuQuiet:
			m.quietMode = !m.quietMode
			if m.onQuietChanged != nil {
				m.onQuietChanged(m.quietMode)
			}
		case id == idMenuLargeText:
			if m.chat != nil {
				m.chat.setLargeText(!m.chat.largeText)
				if m.onLargeTextToggle != nil {
					m.onLargeTextToggle(m.chat.largeText)
				}
			}
		case id == idMenuAutostart:
			if m.onAutostartToggle != nil {
				m.onAutostartToggle()
			}
		case id == idMenuF1Hotkey:
			m.setF1HotkeyEnabled(!m.f1HotkeyEnabled)
			if m.onF1HotkeyChanged != nil {
				m.onF1HotkeyChanged(m.f1HotkeyEnabled)
			}
		case id == idMenuHideCapture:
			m.setHideFromCapture(!m.hideFromCapture)
			if m.onHideFromCaptureChanged != nil {
				m.onHideFromCaptureChanged(m.hideFromCapture)
			}
		case id == idMenuAbout:
			if m.onAbout != nil {
				m.onAbout()
			}
		case id == idMenuUninstall:
			if m.onUninstall != nil {
				m.onUninstall()
			}
		case id == idMenuInstall:
			if m.onInstallLocal != nil {
				m.onInstallLocal()
			}
		case id == idMenuKey:
			if m.hidden10m || !isWindowVisible(hwnd) {
				m.unhide()
			}
			m.openChat()
			if m.chat != nil {
				m.chat.openKeyPanel(true)
			}
		case id == idMenuOpenFolder:
			dir := appDataDir()
			_ = os.MkdirAll(dir, 0o755)
			shellOpen(hwnd, dir)
		case id == idMenuCheckUpdate:
			if m.onCheckUpdates != nil {
				m.onCheckUpdates()
			}
		case id == idMenuLangAuto:
			m.switchLanguage("auto")
		case id >= idMenuLangBase && id < idMenuLangBase+len(m.menuLangs):
			m.switchLanguage(m.menuLangs[id-idMenuLangBase].Code)
		case id == idMenuExit:
			procDestroyWindow.Call(hwnd)
		}
		return 0

	case wmQueryEndSession:
		return 1

	case wmEndSession:
		if wp != 0 {
			procDestroyWindow.Call(hwnd)
		}
		return 0

	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		m.stopGlide()
		if m.onDestroy != nil {
			m.onDestroy()
		}
		m.unregisterF1Hotkey()
		procKillTimer.Call(hwnd, uintptr(timerUnhide))
		procKillTimer.Call(hwnd, uintptr(timerAnim))

		procKillTimer.Call(hwnd, uintptr(timerUpdateIdle))
		procKillTimer.Call(hwnd, uintptr(timerHotkeyPoll))
		if m.tray != nil {
			m.tray.remove()
		}
		if m.chat != nil && m.chat.hwnd != 0 && isWindow(m.chat.hwnd) {
			procDestroyWindow.Call(m.chat.hwnd)
		}
		m.surface.free()
		if m.chat != nil {
			m.chat.notebooks.Shutdown(1200 * time.Millisecond)
		}
		postQuit()
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wp, lp)
	return r
}

func (m *mascot) switchLanguage(setting string) {
	i18n.SetLanguage(setting)
	setWindowText(m.hwnd, T("app.name"))
	if m.tray != nil {
		m.tray.updateTip()
	}
	if m.chat != nil {
		m.chat.applyLanguage()
	}
	if m.onLanguageChanged != nil {
		m.onLanguageChanged(setting)
	}
}

func postQuit() { procPostQuitMessage.Call(0) }

func abs32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

// showContextMenu shows the clean, form-free popup menu on mascot or tray right-click.
func (m *mascot) showContextMenu(x, y int32) {
	if m.modal {
		return
	}
	m.modal = true
	defer func() { m.modal = false }()
	menu, _, _ := procCreatePopupMenu.Call()
	settingsMenu, _, _ := procCreatePopupMenu.Call()
	langMenu, _, _ := procCreatePopupMenu.Call()

	// Language submenu
	curSetting := i18n.Setting()
	curLang := i18n.Language()
	autoFlags := uint32(mfString)
	if curSetting == "auto" {
		autoFlags |= mfChecked
	}
	procAppendMenuW.Call(langMenu, uintptr(autoFlags), uintptr(idMenuLangAuto),
		uintptr(unsafe.Pointer(u16ptr(T("menu.lang_auto")))))
	procAppendMenuW.Call(langMenu, uintptr(mfSeparator), 0, 0)
	m.menuLangs = i18n.AvailableLanguages()
	for i, li := range m.menuLangs {
		flags := uint32(mfString)
		if curSetting != "auto" && curLang == li.Code {
			flags |= mfChecked
		}
		procAppendMenuW.Call(langMenu, uintptr(flags), uintptr(idMenuLangBase+i),
			uintptr(unsafe.Pointer(u16ptr(li.Name))))
	}

	// Settings submenu
	procAppendMenuW.Call(settingsMenu, mfString, idProfile, uintptr(unsafe.Pointer(u16ptr(T("profile.title")))))
	procAppendMenuW.Call(settingsMenu, uintptr(mfPopup), langMenu,
		uintptr(unsafe.Pointer(u16ptr(T("menu.language")))))

	largeFlags := uint32(mfString)
	if m.chat != nil && m.chat.largeText {
		largeFlags |= mfChecked
	}
	procAppendMenuW.Call(menu, uintptr(largeFlags), uintptr(idMenuLargeText),
		uintptr(unsafe.Pointer(u16ptr(T("menu.large_text")))))

	autoStartFlags := uint32(mfString)
	if m.isAutostartOn != nil && m.isAutostartOn() {
		autoStartFlags |= mfChecked
	}
	procAppendMenuW.Call(settingsMenu, uintptr(autoStartFlags), uintptr(idMenuAutostart),
		uintptr(unsafe.Pointer(u16ptr(T("menu.autostart")))))

	f1Flags := uint32(mfString)
	if m.f1HotkeyEnabled {
		f1Flags |= mfChecked
	}
	procAppendMenuW.Call(settingsMenu, uintptr(f1Flags), uintptr(idMenuF1Hotkey),
		uintptr(unsafe.Pointer(u16ptr(T("menu.f1_hotkey")))))

	hideCapFlags := uint32(mfString)
	if m.hideFromCapture {
		hideCapFlags |= mfChecked
	}
	procAppendMenuW.Call(settingsMenu, uintptr(hideCapFlags), uintptr(idMenuHideCapture),
		uintptr(unsafe.Pointer(u16ptr(T("menu.hide_from_capture")))))

	if m.canInstallLocal != nil && m.canInstallLocal() {
		procAppendMenuW.Call(settingsMenu, uintptr(mfString), uintptr(idMenuInstall),
			uintptr(unsafe.Pointer(u16ptr(T("menu.install_local")))))
	}

	procAppendMenuW.Call(settingsMenu, uintptr(mfSeparator), 0, 0)
	procAppendMenuW.Call(settingsMenu, uintptr(mfString), uintptr(idMenuKey),
		uintptr(unsafe.Pointer(u16ptr(T("menu.connection_key")))))
	procAppendMenuW.Call(settingsMenu, uintptr(mfString), uintptr(idMenuOpenFolder),
		uintptr(unsafe.Pointer(u16ptr(T("menu.open_folder")))))
	procAppendMenuW.Call(settingsMenu, uintptr(mfString), uintptr(idMenuCheckUpdate),
		uintptr(unsafe.Pointer(u16ptr(T("menu.check_updates")))))

	// Root menu
	procAppendMenuW.Call(menu, uintptr(mfString), uintptr(idMenuChat),
		uintptr(unsafe.Pointer(u16ptr(T("menu.open_chat")))))
	procAppendMenuW.Call(menu, mfString, idMenuUndo, uintptr(unsafe.Pointer(u16ptr(T("menu.undo")))))
	if m.settings != nil {
		procAppendMenuW.Call(menu, mfString, idMenuAllowed, uintptr(unsafe.Pointer(u16ptr(T("menu.allowed")))))
	}
	procAppendMenuW.Call(menu, uintptr(mfString), uintptr(idMenuHide10m),
		uintptr(unsafe.Pointer(u16ptr(T("menu.hide_10m")))))

	quietFlags := uint32(mfString)
	if m.quietMode {
		quietFlags |= mfChecked
	}
	procAppendMenuW.Call(menu, uintptr(quietFlags), uintptr(idMenuQuiet),
		uintptr(unsafe.Pointer(u16ptr(T("menu.quiet_mode")))))

	procAppendMenuW.Call(menu, uintptr(mfSeparator), 0, 0)
	procAppendMenuW.Call(menu, uintptr(mfPopup), settingsMenu,
		uintptr(unsafe.Pointer(u16ptr(T("menu.settings")))))
	procAppendMenuW.Call(menu, uintptr(mfSeparator), 0, 0)
	if m.onAbout != nil {
		procAppendMenuW.Call(menu, mfString, idMenuAbout, uintptr(unsafe.Pointer(u16ptr(T("menu.about")))))
	}
	if m.onUninstall != nil {
		procAppendMenuW.Call(settingsMenu, mfString, idMenuUninstall, uintptr(unsafe.Pointer(u16ptr(T("menu.uninstall")))))
	}
	procAppendMenuW.Call(menu, uintptr(mfString), uintptr(idMenuExit),
		uintptr(unsafe.Pointer(u16ptr(T("menu.quit")))))

	// Required by Win32 so clicking outside dismisses the tray popup menu.
	procSetForegroundWindow.Call(m.hwnd)
	procTrackPopupMenu.Call(menu, uintptr(tpmRightButton),
		uintptr(x), uintptr(y), 0, m.hwnd, 0)
	postMsg(m.hwnd, 0, 0, 0)
	procDestroyMenu.Call(menu)
}

// openChat shows and focuses the chat bubble beside the mascot (never closes it).
func (m *mascot) openChat() {
	if m.chat == nil {
		return
	}
	m.chat.showBeside(m.hwnd)
}

// toggleChat is kept as an alias for openChat so repeated clicks never close the bubble.
func (m *mascot) toggleChat() {
	m.openChat()
}

func (m *mascot) isFullscreenActive() bool {
	if m.isFullscreenFn != nil {
		return m.isFullscreenFn()
	}
	return isFullscreenAppActive()
}

func (m *mascot) foregroundHwnd() uintptr {
	if m.getForegroundFn != nil {
		return m.getForegroundFn()
	}
	fg, _, _ := procGetForegroundWindow.Call()
	return fg
}

func (m *mascot) registerF1Hotkey() bool {
	if m.hwnd == 0 {
		return false
	}
	if m.registerF1Fn != nil {
		return m.registerF1Fn(m.hwnd)
	}
	return registerHotKey(m.hwnd, idHotkeyF1, modNoRepeat, vkF1)
}

func (m *mascot) unregisterF1Hotkey() {
	if !m.f1HotkeyRegistered || m.hwnd == 0 {
		m.f1HotkeyRegistered = false
		return
	}
	if m.unregisterF1Fn != nil {
		m.unregisterF1Fn(m.hwnd)
	} else {
		unregisterHotKey(m.hwnd, idHotkeyF1)
	}
	m.f1HotkeyRegistered = false
}

func (m *mascot) setHideFromCapture(on bool) {
	m.hideFromCapture = on
	if m.hwnd != 0 {
		setWindowCaptureHidden(m.hwnd, on)
	}
	if m.chat != nil {
		m.chat.setHideFromCapture(on)
	}
}

// setF1HotkeyEnabled turns the global F1 shortcut on or off and manages the
// lightweight fullscreen auto-pause polling timer.
func (m *mascot) setF1HotkeyEnabled(on bool) {
	m.f1HotkeyEnabled = on
	if m.hwnd == 0 {
		return
	}
	if on {
		m.syncF1Hotkey()
		procSetTimer.Call(m.hwnd, uintptr(timerHotkeyPoll), 1500, 0)
	} else {
		procKillTimer.Call(m.hwnd, uintptr(timerHotkeyPoll))
		m.unregisterF1Hotkey()
	}
}

// syncF1Hotkey keeps the global F1 registration aligned with both the user
// preference and fullscreen app auto-pause so games/presentations keep F1.
func (m *mascot) syncF1Hotkey() {
	if m.hwnd == 0 {
		return
	}
	want := m.f1HotkeyEnabled && !m.isFullscreenActive()
	if want {
		if !m.f1HotkeyRegistered {
			if m.registerF1Hotkey() {
				m.f1HotkeyRegistered = true
			}
		}
		return
	}
	if m.f1HotkeyRegistered {
		m.unregisterF1Hotkey()
	}
}

// handleF1Hotkey opens/focuses the Kit-chan dialog on F1, or hides it when the
// dialog is already open and focused (toggle).
func (m *mascot) handleF1Hotkey() {
	if !m.f1HotkeyEnabled || m.hwnd == 0 {
		return
	}
	if m.isFullscreenActive() {
		m.syncF1Hotkey()
		return
	}
	if m.chat != nil && m.chat.capturing {
		return
	}
	if m.chat != nil && m.chat.hwnd != 0 && isWindowVisible(m.chat.hwnd) {
		fg := m.foregroundHwnd()
		if fg == m.chat.hwnd || fg == m.hwnd {
			m.chat.clearSad()
			showWindow(m.chat.hwnd, swHide)
			return
		}
	}
	if m.hidden10m || !isWindowVisible(m.hwnd) {
		m.unhide()
	}
	procSetWindowPos.Call(m.hwnd, hwndTopmost, 0, 0, 0, 0, uintptr(swpNoMove|swpNoSize|swpNoActivate))
	if m.anim != nil && (m.chat == nil || m.chat.hwnd == 0 || !isWindowVisible(m.chat.hwnd)) {
		m.anim.OnClick()
		m.renderAnimFrame(m.anim.Step())
	}
	m.openChat()
}
