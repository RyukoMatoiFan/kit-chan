//go:build windows

package main

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

const (
	bubbleIDChooseFile   = 2401
	bubbleIDCapture      = 2402
	bubbleIDRemoveScreen = 2403
	bubbleIDClose        = 2404
)

var (
	bubbleCreateSolidBrush   = gdi32.NewProc("CreateSolidBrush")
	bubbleCreateRoundRectRgn = gdi32.NewProc("CreateRoundRectRgn")
	bubbleCreatePolygonRgn   = gdi32.NewProc("CreatePolygonRgn")
	bubbleCombineRgn         = gdi32.NewProc("CombineRgn")
	bubbleFillRgn            = gdi32.NewProc("FillRgn")
	bubbleFrameRgn           = gdi32.NewProc("FrameRgn")
	bubbleSetTextColor       = gdi32.NewProc("SetTextColor")
	bubbleSetBkMode          = gdi32.NewProc("SetBkMode")
	bubbleEllipse            = gdi32.NewProc("Ellipse")
	bubbleMoveToEx           = gdi32.NewProc("MoveToEx")
	bubbleLineTo             = gdi32.NewProc("LineTo")
	bubbleSetWindowRgn       = user32.NewProc("SetWindowRgn")
	bubbleGetNextDlgTabItem  = user32.NewProc("GetNextDlgTabItem")
	bubbleGetOpenFileName    = comdlg32.NewProc("GetOpenFileNameW")
	bubbleDwmFlush           = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmFlush")
)

const dtCalcRect = 0x0400

func (c *chatWindow) measureTextW(font uintptr, text string) int32 {
	if text == "" {
		return 0
	}
	if xs, _ := colorRenderer.measure(font, bodyStyle, text); xs != nil {
		return xs[len(xs)-1]
	}
	hwnd := c.hwnd
	dc, _, _ := procGetDC.Call(hwnd)
	if dc == 0 {
		return int32(len([]rune(text))) * c.px(8)
	}
	defer procReleaseDC.Call(hwnd, dc)
	var oldF uintptr
	if font != 0 {
		oldF, _, _ = procSelectObject.Call(dc, font)
	}
	var r rect
	procDrawTextW.Call(dc, uintptr(unsafe.Pointer(u16ptr(text))), ^uintptr(0),
		uintptr(unsafe.Pointer(&r)), uintptr(dtCalcRect|dtSingleLine|dtNoPrefix))
	if oldF != 0 {
		procSelectObject.Call(dc, oldF)
	}
	return r.Right - r.Left
}

func bubblePrimaryDPI() int32 {
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		return 96
	}
	dpi, _, _ := procGetDeviceCaps.Call(dc, uintptr(logPixelsY))
	procReleaseDC.Call(0, dc)
	if dpi == 0 || dpi > 768 {
		return 96
	}
	return int32(dpi)
}

func (c *chatWindow) px(n int) int32 {
	dpi := c.dpi
	if dpi <= 0 {
		dpi = 96
	}
	return int32((int64(n)*int64(dpi) + 48) / 96)
}

func (c *chatWindow) applyDWMStyle() {
	if c.hwnd == 0 {
		return
	}
	c.dwmRounded = applyDWMCardStyle(c.hwnd, borderClr)
}

func (c *chatWindow) paintAAFrame(dc uintptr, r rect, radiusDIP float64, parentBg uint32, fill uint32, border uint32, borderW float64) {
	w, h := int(r.w()), int(r.h())
	if w <= 0 || h <= 0 {
		return
	}
	scale := float64(c.dpi) / 96.0
	if scale <= 0 {
		scale = 1.0
	}
	cv := newAACanvas(w, h, colorFromRef(parentBg))
	cv.fillRoundRect(0, 0, float64(w), float64(h), radiusDIP*scale, colorFromRef(fill), true, math.Max(1, borderW*scale), colorFromRef(border))
	cv.blitTo(dc, r.Left, r.Top)
}

func (c *chatWindow) paintBubble(hwnd uintptr) {
	var ps paintStruct
	dc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if dc != 0 {
		r := getClientRect(hwnd)
		w, h := r.w(), r.h()
		if w > 0 && h > 0 {
			memDC, _, _ := procCreateCompatibleDC.Call(dc)
			if memDC != 0 {
				bmp, _, _ := procCreateCompatibleBmp.Call(dc, uintptr(w), uintptr(h))
				if bmp != 0 {
					oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
					c.paintBubbleDC(memDC, r)
					procBitBlt.Call(dc, 0, 0, uintptr(w), uintptr(h), memDC, 0, 0, uintptr(srcCopy))
					procSelectObject.Call(memDC, oldBmp)
					procDeleteObject.Call(bmp)
				} else {
					c.paintBubbleDC(dc, r)
				}
				procDeleteDC.Call(memDC)
			} else {
				c.paintBubbleDC(dc, r)
			}
		}
	}
	procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
}

func (c *chatWindow) paintBubbleDC(dc uintptr, r rect) {
	if dc == 0 {
		return
	}
	procFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), c.bgBrush)

	// Win10 fallback thin card border when DWM rounded border is unavailable.
	if !c.dwmRounded && r.w() > 2 && r.h() > 2 {
		oldP, _, _ := procSelectObject.Call(dc, c.compPen)
		hollow, _, _ := procGetStockObject.Call(5)
		oldB, _, _ := procSelectObject.Call(dc, hollow) // NULL_BRUSH
		procRoundRect.Call(dc, 0, 0, uintptr(r.w()), uintptr(r.h()), 0, 0)
		procSelectObject.Call(dc, oldP)
		procSelectObject.Call(dc, oldB)
	}

	headH, m := c.px(hHeadBar), c.px(uiMargin)
	c.paintHeader(dc)
	oldPen, _, _ := procSelectObject.Call(dc, c.headDivPen)
	bubbleMoveToEx.Call(dc, uintptr(m), uintptr(headH), 0)
	bubbleLineTo.Call(dc, uintptr(r.w()-m), uintptr(headH))
	procSelectObject.Call(dc, oldPen)

	// The welcome canvas shares the parent DC.
	if c.welcomeCanvasVisible() {
		c.paintWelcome(dc)
	}

	// Anti-aliased rounded frames for install offer, screenshot bar, composer (or key-swap composer), file chip.
	if c.installPromptVisible() && c.rectInstallBar.w() > 0 {
		c.paintAAFrame(dc, c.rectInstallBar, 10, bgClr, shotFill, shotBorder, 1.0)
	}
	if c.keyOpen && c.rectComposer.w() > 0 {
		c.paintAAFrame(dc, c.rectComposer, float64(uiMetrics.R10), bgClr, shotFill, shotBorder, 1)
		// Small crisp key icon on the left of the composer-key header row.
		icoBox := int(c.px(16))
		if icoBox > 4 {
			scale := float64(c.dpi) / 96.0
			if scale <= 0 {
				scale = 1.0
			}
			cv := newAACanvas(icoBox, icoBox, colorFromRef(shotFill))
			cv.drawVectorIcon(icoKey, float64(icoBox)*0.5, float64(icoBox)*0.5, 14.0*scale, colorFromRef(kitClr))
			cv.blitTo(dc, c.rectComposer.Left+c.px(11), c.rectComposer.Top+c.px(17))
		}
		if c.rectKeyEdit.w() > 0 {
			bClr := shotBorder
			bw := 1.0
			if getFocus() == c.hKeyEdit {
				bClr = compFocus
				bw = 2
			}
			c.paintAAFrame(dc, c.rectKeyEdit, float64(uiMetrics.R8), shotFill, uiPalette.surfaceRaised, bClr, bw)
		}
	} else if getWindowLongPtr(c.hInput, gwlStyle)&wsVisible != 0 && c.rectComposer.w() > 0 {
		bClr := compBorder
		bw := 1.0
		if c.inputFocused {
			bClr = compFocus
			bw = 2
		}
		c.paintAAFrame(dc, c.rectComposer, float64(uiMetrics.R10), bgClr, uiPalette.surfaceRaised, bClr, bw)
	}
	if !c.keyOpen && !c.inPanel() {
		c.paintTray(dc)
	}
	if c.dropHighlight {
		c.drawFocusRing(dc, r, 8, c.dpi, false)
		hint := rect{m, headH + c.px(4), r.Right - m, headH + c.px(40)}
		c.paintAAFrame(dc, hint, 8, bgClr, uiPalette.surfaceSoft, compFocus, 1)
		drawPanelText(dc, c.fontSmallBold, T("chat.drop"), hint, kitClr, dtCenter)
	}
}

// ---------------------------------------------------------------------------
// Owner-drawn buttons
// ---------------------------------------------------------------------------

// buttonText returns the label to paint: a glyph override when set,
// otherwise the window text (which is also the accessible name).
func (c *chatWindow) buttonText(h uintptr) string {
	if lbl, ok := c.drawLbl[h]; ok && lbl != "" {
		return lbl
	}
	return getWindowText(h)
}

func (c *chatWindow) iconForButton(h uintptr) vectorIcon {
	for _, button := range c.trayRemove {
		if h == button {
			return icoClose
		}
	}
	switch h {
	case c.hClose, c.hScreenRemove, c.hChipX, c.hKeyCancel:
		return icoClose
	case c.hMenuBtn:
		return icoMenu
	case c.hFileBtn:
		return icoAttach
	case c.hScreenBtn, c.hStarterScreen:
		return icoScreen
	case c.hSend:
		if c.cancellable() {
			return icoStop
		}
		return icoSend
	case c.hCopyBtn:
		if c.copyFlash {
			return icoCheck
		}
		return icoCopy
	case c.hStarterPCHelp:
		return icoSliders
	case c.hStarterScam:
		return icoShield
	case c.hTipsToggle:
		if c.tipsOpen {
			return icoChevronUp
		}
		return icoChevronDown
	default:
		return icoNone
	}
}

func drawPanelText(dc, font uintptr, label string, r rect, color uint32, align uintptr) {
	drawColorText(dc, r, label, font, bodyStyle, color, align|dtSingleLine|dtVCenter|dtEndEllipsis|dtNoPrefix)
}

func (c *chatWindow) panelRowRects(r rect, badge string) (title, sub, chip rect) {
	r.Left += c.px(12)
	r.Right -= c.px(12)
	if badge != "" {
		bw := c.measureTextW(c.fontSmall, badge) + c.px(20)
		bh := c.px(28)
		y := r.Top + (r.h()-bh)/2
		chip = rect{r.Right - bw, y, r.Right, y + bh}
		r.Right = chip.Left - c.px(8)
	}
	lh := min(r.h()/2, max(c.lineH, c.px(20)))
	mid := r.Top + r.h()/2
	return rect{r.Left, mid - lh, r.Right, mid}, rect{r.Left, mid, r.Right, mid + lh}, chip
}

func (c *chatWindow) drawPanelRow(dis *drawItemStruct, row panelRowData, scale float64, hover, pressed bool) {
	r := dis.RcItem
	cv := newAACanvas(int(r.w()), int(r.h()), colorFromRef(bgClr))
	border := uiPalette.borderWarm
	fill := uiPalette.surfaceRaised
	if pressed {
		fill = border
	} else if hover {
		fill = uiPalette.surfaceHover
	}
	cv.fillRoundRect(0, 0, float64(r.w()), float64(r.h()), float64(uiMetrics.R10)*scale, colorFromRef(fill), true, max(1, scale), colorFromRef(border))
	title, sub, chip := c.panelRowRects(r, row.badge)
	if row.badge != "" {
		warm := uiPalette.surfaceTinted
		if hover || pressed {
			warm = uiPalette.surfaceHover
		}
		cv.fillRoundRect(float64(chip.Left-r.Left), float64(chip.Top-r.Top), float64(chip.w()), float64(chip.h()), float64(uiMetrics.R6)*scale, colorFromRef(warm), true, max(1, scale), colorFromRef(uiPalette.borderWarm))
	}
	cv.blitTo(dis.HDC, r.Left, r.Top)
	if c.kbdNav && dis.ItemState&odsFocus != 0 {
		c.drawFocusRing(dis.HDC, r, 10, c.dpi, false)
	}
	drawPanelText(dis.HDC, c.font, row.title, title, inkClr, dtLeft)
	subInk := metaClr
	if pressed || hover {
		subInk = inkClr
	}
	drawPanelText(dis.HDC, c.fontSmall, row.subtitle, sub, subInk, dtLeft)
	if row.badge != "" {
		drawPanelText(dis.HDC, c.fontSmall, row.badge, chip, uiPalette.warning, dtCenter)
	}
}

func (c *chatWindow) drawButton(dis *drawItemStruct) {
	dc := dis.HDC
	r := dis.RcItem
	w, hPx := int(r.w()), int(r.h())
	if w <= 0 || hPx <= 0 {
		return
	}
	h := dis.HwndItem
	state := dis.ItemState
	kind := c.btnKind[h]
	disabled := state&odsDisabled != 0
	pressed := state&odsSelected != 0
	hover := !disabled && !pressed && c.btnHover[h]
	scale := float64(c.dpi) / 96.0
	if scale <= 0 {
		scale = 1.0
	}

	parent := bgClr
	if h == c.hMenuBtn || h == c.hClose {
		kind = btnHeaderIcon
	}
	switch {
	case kind == btnMiniIcon || h == c.hKeySave || h == c.hKeyLink || h == c.hKeyRemove || h == c.trayToggle || h == c.trayClear || h == c.hInstallNowBtn || h == c.hInstallLaterBtn || h == c.hInstallNeverBtn:
		parent = shotFill
	case kind == btnSendCircle || kind == btnToolIcon && h != c.hCopyBtn:
		parent = uiPalette.surfaceRaised
	}
	if kind == btnSessionCard || kind == btnUndoCard {
		for i, button := range c.hRows {
			if h == button {
				c.drawPanelRow(dis, c.panelRowMeta[i], scale, hover, pressed)
				return
			}
		}
	}
	cv := newAACanvas(w, hPx, colorFromRef(parent))
	radius := float64(uiMetrics.R8)
	fill, border, ink := parent, uint32(0), inkClr
	font := c.fontSmall
	align := uintptr(dtCenter)
	text := c.buttonText(h)
	filled := false
	tr := r
	if hover || pressed {
		fill = uiPalette.surfaceHover
	}
	switch kind {
	case btnSendCircle, btnPrimary:
		filled = true
		fill, ink = uiPalette.accentStrong, uiPalette.surfaceRaised
		if hover || pressed {
			fill = kitClr
		}
		if h == c.editor.save && !hover && !pressed {
			fill = kitClr
		}
		if disabled {
			fill, ink, filled = uiPalette.surfaceTinted, mutedClr, false
		}
		font = c.fontSmallBold
		if kind == btnSendCircle {
			radius = float64(min(w, hPx)) / 2 / scale
		}
	case btnChip, btnNormal:
		border = borderClr
		if !hover && !pressed {
			fill = chipFill
		}
		if h == c.hUndoBtn || h == c.hLatest || h == c.hActionBtn && c.legacyReceipt() {
			radius = float64(hPx) / 2 / scale
		}
		if h == c.hUndoBtn {
			ink = uiPalette.warning
		}
		if h == c.hLatest {
			ink = kitClr
			fill = uiPalette.surfaceSoft
			if hover {
				fill = uiPalette.surfaceHoverAccent
			}
		}
	case btnToolIcon:
		if h != c.hCopyBtn && !hover && !pressed {
			fill = uiPalette.surfaceTinted
		}
		tr.Left += c.px(30)
		tr.Right -= c.px(8)
		align = dtLeft
	case btnLink, btnTipsToggle:
		ink = linkClr
		align = dtLeft
		tr.Left += c.px(2)
		if h != c.hKeyLink {
			font = c.fontLink
		}
	case btnDangerLink:
		ink = errClr
	}
	if disabled {
		ink = mutedClr
		if fill == uiPalette.surfaceHover {
			fill = chipFill
		}
	}
	if fill != parent || border != 0 {
		cv.fillRoundRect(0, 0, float64(w), float64(hPx), radius*scale, colorFromRef(fill), border != 0, max(1, scale), colorFromRef(border))
	}
	switch kind {
	case btnSendCircle, btnHeaderIcon, btnToolIcon, btnMiniIcon, btnQuietRow:
		cx, sz := float64(w)/2, 19*scale
		if kind == btnToolIcon {
			cx = 17 * scale
		} else {
			text = ""
		}
		if kind == btnMiniIcon {
			sz = 16 * scale
		}
		if h == c.hCopyBtn && c.copyFlash {
			ink = kitClr
		}
		cv.drawVectorIcon(c.iconForButton(h), cx, float64(hPx)/2, sz, colorFromRef(ink))
	}
	if h == c.hKeyLink {
		y := float64(hPx+int(c.smallH))/2 + scale
		cv.strokeSegments([]aaSeg{{2 * scale, y, min(float64(w)-2*scale, 2*scale+float64(c.measureTextW(font, text))), y}}, max(1, scale), colorFromRef(ink))
	}
	cv.blitTo(dc, r.Left, r.Top)
	if text != "" {
		drawPanelText(dc, font, text, tr, ink, align)
	}
	if c.kbdNav && state&odsFocus != 0 {
		c.drawFocusRing(dc, r, radius, c.dpi, filled)
	}
}

func bubbleFileFilter() []uint16 {
	var filter []uint16
	for _, s := range []string{
		T("chat.filter_supported"), "*.png;*.jpg;*.jpeg;*.webp;*.bmp;*.gif;*.txt;*.md;*.csv;*.pdf;*.docx;*.xlsx",
		T("chat.filter_all"), "*.*",
	} {
		filter = append(filter, u16buf(s)...)
	}
	return append(filter, 0)
}

func (c *chatWindow) chooseFile() {
	buf := make([]uint16, 32768)
	filter := bubbleFileFilter()
	title := u16buf(T("chat.open_dialog_title"))
	ofn := openFileNameW{
		LStructSize: uint32(unsafe.Sizeof(openFileNameW{})), HwndOwner: c.hwnd,
		LpstrFile: &buf[0], NMaxFile: uint32(len(buf)), LpstrFilter: &filter[0], LpstrTitle: &title[0],
		Flags: ofnNoChangeDir | ofnHideReadOnly | ofnPathMustExist | ofnDontAddToRecent | 0x00001000 | 0x00000200 | 0x00080000,
	}
	if ok, _, _ := bubbleGetOpenFileName.Call(uintptr(unsafe.Pointer(&ofn))); ok != 0 {
		c.attachPaths(parseOpenFileNameMulti(buf))
	}
}

func (c *chatWindow) restoreMascotCaptureAffinity() {
	if !c.tempMascotAffinity {
		return
	}
	c.tempMascotAffinity = false
	if c.mascot != nil && c.mascot.hwnd != 0 {
		setWindowCaptureHidden(c.mascot.hwnd, c.mascot.hideFromCapture)
	}
}

func (c *chatWindow) cancelCapture(restore bool) {
	if !c.capturing {
		c.restoreMascotCaptureAffinity()
		return
	}
	c.captureGen++
	c.capturing = false
	c.restoreMascotCaptureAffinity()
	if o := c.captureOverlay; o != nil {
		c.captureOverlay = nil
		o.finish(false, true)
	}
	if restore && c.hwnd != 0 && !isWindowVisible(c.hwnd) && c.mascot != nil {
		c.showBeside(c.mascot.hwnd)
	}
}

func (c *chatWindow) startCapture() {
	if c.capturing {
		return
	}
	c.capturing = true
	c.captureGen++
	gen, hwnd := c.captureGen, c.hwnd
	onCurrent := func(fn func()) {
		runOnUI(hwnd, func() {
			if c.capturing && c.captureGen == gen {
				fn()
			}
		})
	}
	targetHWND := coachTargetHWND()
	var mascotHWND uintptr
	if c.mascot != nil {
		mascotHWND = c.mascot.hwnd
		if mascotHWND != 0 && !c.mascot.hideFromCapture {
			if setWindowCaptureHidden(mascotHWND, true) {
				c.tempMascotAffinity = true
			}
		}
	}
	needHide := !c.excludeCaptureOK || activeHWND() == c.hwnd
	needFlush := needHide || c.tempMascotAffinity
	if needHide {
		showWindow(c.hwnd, swHide)
	}
	capture := c.captureScreen
	interactive := capture == nil // A supplied capture function returns an already encoded frame.
	store := c.friendStore()
	go func() {
		defer recoverPanic(store, "uia", func(code, note string) {
			onCurrent(func() {
				c.capturing = false
				c.restoreMascotCaptureAffinity()
				if needHide {
					c.showBeside(c.mascot.hwnd)
				}
				c.showFriendNote(code, "", note)
			})
		})
		var err error
		if needFlush {
			if bubbleDwmFlush.Find() != nil {
				err = fmt.Errorf("dwmapi unavailable")
			} else if hr, _, _ := bubbleDwmFlush.Call(); int32(hr) != 0 {
				err = fmt.Errorf("DwmFlush failed")
			}
		}
		if interactive && err == nil {
			rgba, mr, capErr := captureFrozenMonitorRGBA(targetHWND, mascotHWND)
			if !isWindow(hwnd) {
				return
			}
			onCurrent(func() {
				c.restoreMascotCaptureAffinity()
				if capErr != nil {
					c.capturing = false
					if needHide || !isWindowVisible(c.hwnd) {
						c.showBeside(c.mascot.hwnd)
					}
					if errors.Is(capErr, errPrivacyBlocked) {
						c.appendError(T(privacyReasonKey(capErr)))
					} else {
						c.captureFailure(capErr)
					}
					return
				}
				overlay, ovErr := openScreenPointOverlay(c.hwnd, rgba, mr, c.largeText, func(src *image.RGBA, marks []screenMark, fullScreen, cancelled bool) {
					if !c.capturing || gen != c.captureGen {
						return
					}
					c.captureOverlay = nil
					if cancelled {
						c.capturing = false
						if needHide || !isWindowVisible(c.hwnd) {
							c.showBeside(c.mascot.hwnd)
						}
						return
					}
					go func() {
						defer recoverPanic(store, "uia", func(code, note string) {
							onCurrent(func() {
								c.capturing = false
								c.showBeside(c.mascot.hwnd)
								c.showFriendNote(code, "", note)
							})
						})
						finalRGBA, annotated := composeAnnotatedFrame(src, marks)
						if fullScreen {
							annotated = false
						}
						data, encErr := screenshotEncodeJPEG(shrinkFrame(finalRGBA))
						if !isWindow(hwnd) {
							return
						}
						onCurrent(func() {
							c.capturing = false
							if encErr == nil {
								encErr = c.setScreenAnnotated(data, annotated)
							}
							if needHide || !isWindowVisible(c.hwnd) {
								c.showBeside(c.mascot.hwnd)
							}
							if encErr != nil {
								c.captureFailure(encErr)
							} else {
								setFocus(c.hInput)
							}
						})
					}()
				})
				if ovErr == nil {
					c.captureOverlay = overlay
					return
				}
				c.capturing = false
				if needHide || !isWindowVisible(c.hwnd) {
					c.showBeside(c.mascot.hwnd)
				}
				c.captureFailure(ovErr)
			})
			return
		}
		var data []byte
		if err == nil {
			data, err = capture()
		}
		if !isWindow(hwnd) {
			return
		}
		onCurrent(func() {
			c.capturing = false
			c.restoreMascotCaptureAffinity()
			if err == nil {
				err = c.setScreen(data)
			}
			if needHide || !isWindowVisible(c.hwnd) {
				c.showBeside(c.mascot.hwnd)
			}
			if errors.Is(err, errPrivacyBlocked) {
				c.appendError(T(privacyReasonKey(err)))
			} else if err != nil {
				c.captureFailure(err)
			}
		})
	}()
}

func (c *chatWindow) clearScreen() {
	c.attachmentGen++
	c.removePending(true)

	c.screenPreview = nil
	c.welcomeHover = 0
	c.welcomePressed = 0
	c.fitWindow()
	c.refreshSend()
}

func (c *chatWindow) setScreen(data []byte) error {
	return c.setScreenAnnotated(data, false)
}

func (c *chatWindow) setScreenAnnotated(data []byte, annotated bool) error {
	return c.addImage(&attachment{jpeg: data, fromScreen: true, annotated: annotated})
}
func (c *chatWindow) addImage(a *attachment) error {
	if c.imageAttachment() != nil {
		return inputError(T("err.one_image"))
	}
	preview, err := bubbleMakePreview(a.jpeg)
	if err != nil {
		return err
	}
	c.attachmentGen++
	c.pendingAttachments = append(c.pendingAttachments, a)

	c.screenPreview = preview
	c.updateAttachmentLabels()
	c.fitWindow()
	c.refreshSend()
	if c.hScreenPreview != 0 {
		invalidate(c.hScreenPreview)
	}
	return nil
}

func bubbleMakePreview(data []byte) (*dib, error) {
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode preview: %w", err)
	}
	b := img.Bounds()
	if b.Dx() < 1 || b.Dy() < 1 {
		return nil, fmt.Errorf("empty image")
	}
	const w, h = 240, 160
	bits := make([]byte, w*h*4)
	for i := 0; i < len(bits); i += 4 {
		bits[i], bits[i+1], bits[i+2], bits[i+3] = byte(bgClr>>16), byte(bgClr>>8), byte(bgClr), 255
	}
	tw, th := w, h
	if b.Dx()*h > b.Dy()*w {
		th = w * b.Dy() / b.Dx()
	} else {
		tw = h * b.Dx() / b.Dy()
	}
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	offX, offY := (w-tw)/2, (h-th)/2
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			r, g, blue, _ := img.At(b.Min.X+x*b.Dx()/tw, b.Min.Y+y*b.Dy()/th).RGBA()
			i := ((y+offY)*w + x + offX) * 4
			bits[i], bits[i+1], bits[i+2], bits[i+3] = byte(blue>>8), byte(g>>8), byte(r>>8), 255
		}
	}
	return &dib{W: w, H: h, bits: bits, info: bitmapInfo{Header: bitmapInfoHeader{
		BiSize: uint32(unsafe.Sizeof(bitmapInfoHeader{})), BiWidth: w, BiHeight: -h, BiPlanes: 1, BiBitCount: 32,
	}}}, nil
}

func (c *chatWindow) previewProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case wmLButtonUp:
		c.openScreenLightbox()
		return 0
	case wmPaint:
		var ps paintStruct
		dc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if dc != 0 && c.screenPreview != nil {
			r := getClientRect(hwnd)
			c.screenPreview.drawTo(dc, r.w(), r.h())
		}
		procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	}
	r, _, _ := procCallWindowProcW.Call(subOldProc[hwnd], hwnd, uintptr(msg), wp, lp)
	return r
}

const lightboxClass = "KitChanLightbox"

var (
	activeLightbox            *dib
	registerLightboxClassOnce sync.Once
	lightboxCB                uintptr
)

// openScreenLightbox opens a click-to-enlarge preview of the currently attached
// screenshot; clicking anywhere or pressing Esc closes it cleanly.
func (c *chatWindow) openScreenLightbox() {
	c.openLightboxJPEG(c.pendingJPEG())
}

func (c *chatWindow) openLightboxJPEG(data []byte) {
	if len(data) == 0 {
		return
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return
	}
	wa := c.wa()
	maxW := int(wa.w()) * 4 / 5
	maxH := int(wa.h()) * 4 / 5
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	if w > maxW {
		h = h * maxW / w
		w = maxW
	}
	if h > maxH {
		w = w * maxH / h
		h = maxH
	}
	if w < 120 {
		w = 120
	}
	if h < 80 {
		h = 80
	}
	bits := make([]byte, w*h*4)
	for y := 0; y < h; y++ {
		sy := b.Min.Y + y*b.Dy()/h
		for x := 0; x < w; x++ {
			sx := b.Min.X + x*b.Dx()/w
			r, g, bl, _ := img.At(sx, sy).RGBA()
			i := (y*w + x) * 4
			bits[i], bits[i+1], bits[i+2], bits[i+3] = byte(bl>>8), byte(g>>8), byte(r>>8), 255
		}
	}
	activeLightbox = &dib{W: int32(w), H: int32(h), bits: bits, info: bitmapInfo{Header: bitmapInfoHeader{
		BiSize: uint32(unsafe.Sizeof(bitmapInfoHeader{})), BiWidth: int32(w), BiHeight: -int32(h), BiPlanes: 1, BiBitCount: 32,
	}}}

	registerLightboxClassOnce.Do(func() {
		lightboxCB = syscall.NewCallback(lightboxWndProc)
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   lightboxCB,
			HInstance:     hInstance(),
			HCursor:       loadCursor(idcHand),
			LpszClassName: u16ptr(lightboxClass),
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})

	x := wa.Left + (wa.w()-int32(w))/2
	y := wa.Top + (wa.h()-int32(h))/2
	hwnd, _, _ := procCreateWindowExW.Call(
		uintptr(wsExTopmost|wsExToolWindow),
		uintptr(unsafe.Pointer(u16ptr(lightboxClass))),
		uintptr(unsafe.Pointer(u16ptr(T("app.name")))),
		uintptr(wsPopup|wsVisible|0x00800000), // WS_BORDER
		uintptr(x), uintptr(y), uintptr(w), uintptr(h),
		c.hwnd, 0, hInstance(), 0)
	if hwnd != 0 {
		if c.hideFromCapture {
			setExcludeFromCapture(hwnd)
		}
		procSetForegroundWindow.Call(hwnd)
		setFocus(hwnd)
	}
}

func lightboxWndProc(hwnd uintptr, msg uint32, wp, lp uintptr) uintptr {
	switch msg {
	case wmPaint:
		var ps paintStruct
		dc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if dc != 0 && activeLightbox != nil {
			r := getClientRect(hwnd)
			activeLightbox.drawTo(dc, r.w(), r.h())
		}
		procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		return 0
	case wmLButtonUp, wmRButtonUp, wmKillFocus:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmKeyDown:
		if wp == vkEscape || wp == vkReturn {
			procDestroyWindow.Call(hwnd)
			return 0
		}
	case wmDestroy:
		activeLightbox = nil
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wp, lp)
	return r
}

func parseOpenFileNameMulti(buf []uint16) []string {
	var parts []string
	for len(buf) > 0 && buf[0] != 0 {
		n := 0
		for n < len(buf) && buf[n] != 0 {
			n++
		}
		if n == len(buf) {
			return nil
		}
		parts = append(parts, syscall.UTF16ToString(buf[:n]))
		buf = buf[n+1:]
	}
	if len(parts) < 2 {
		return parts
	}
	for i := 1; i < len(parts); i++ {
		parts[i] = filepath.Join(parts[0], parts[i])
	}
	return parts[1:]
}
