package main

import (
	"fmt"
	"slices"
	"strings"
)

const (
	idTrayToggle = 530 + iota
	idTrayClear
	idTrayRemove
)

type attachmentTray struct {
	trayExpanded, dropHighlight        bool
	trayLabels, trayRemove             [maxPendingFiles]uintptr
	trayChildren                       []uintptr
	trayToggle, trayClear, traySummary uintptr
	trayRects                          []rect
}

func (c *chatWindow) buildTray() {
	c.trayLabels[0], c.trayRemove[0] = c.hChip, c.hChipX
	for i := 1; i < maxPendingFiles; i++ {
		c.trayLabels[i] = c.child("STATIC", 0, wsChild|ssLeft|ssEndEllipsis|0x80, 0)
		c.trayRemove[i] = c.btn(T("chat.file_remove"), int32(idTrayRemove+i), btnMiniIcon, wsChild)
		c.trayChildren = append(c.trayChildren, c.trayLabels[i], c.trayRemove[i])
	}
	c.traySummary = c.child("STATIC", 0, wsChild|ssLeft|ssEndEllipsis|0x80, 0)
	c.trayToggle = c.btn("", idTrayToggle, btnGhost, wsChild)
	c.trayClear = c.btn("", idTrayClear, btnGhost, wsChild)
	c.trayChildren = append(c.trayChildren, c.trayToggle, c.trayClear, c.traySummary)
}
func (c *chatWindow) removeFileAt(i int) {
	files := c.files()
	if i < 0 || i >= len(files) {
		return
	}
	j := slices.Index(c.pendingAttachments, files[i])
	c.pendingAttachments = slices.Delete(c.pendingAttachments, j, j+1)
	c.attachmentGen++
	c.fitWindow()
	c.refreshSend()
}
func (c *chatWindow) trayCommand(id int) bool {
	switch {
	case id == idTrayToggle:
		c.trayExpanded = !c.trayExpanded
	case id == idTrayClear:
		c.pendingAttachments = nil
		c.screenPreview = nil
		c.attachmentGen++
	case id > idTrayRemove && id < idTrayRemove+maxPendingFiles:
		c.removeFileAt(id - idTrayRemove)
		return true
	default:
		return false
	}
	c.fitWindow()
	c.refreshSend()
	return true
}

func (c *chatWindow) trayHeight() int32 {
	n := len(c.pendingAttachments)
	if c.keyOpen || n == 0 {
		return 0
	}
	rows := 1
	if n > 2 && c.trayExpanded {
		rows += (n + 1) / 2
	}
	return int32(rows)*c.px(40) + c.px(8)
}

func (c *chatWindow) fitCaption(a *attachment, w int32) string {
	label := a.caption()
	if a.name == "" || a.fromScreen {
		return label
	}
	suffix := strings.TrimPrefix(label, middleEllipsisFilename(a.name, 30))
	for n := 29; n >= 5 && c.measureTextW(c.fontSmall, label) > w; n-- {
		label = middleEllipsisFilename(a.name, n) + suffix
	}
	return label
}

func (c *chatWindow) layoutTray(m, w, y int32) {
	c.rectChip, c.rectScreenBar = rect{}, rect{}
	c.trayRects = c.trayRects[:0]
	n := len(c.pendingAttachments)
	if n < 3 {
		c.trayExpanded = false
	}
	visible := c.trayHeight() > 0 && !c.inPanel() && w > 0
	stack := visible && n > 2
	expanded := stack && c.trayExpanded
	show := visible && (!stack || expanded)
	files := c.files()
	for i, h := range c.trayLabels {
		if !show || i >= len(files) {
			showWindow(h, swHide)
			showWindow(c.trayRemove[i], swHide)
		}
	}
	if !show || c.imageAttachment() == nil {
		for _, h := range []uintptr{c.hScreenPreview, c.hScreenText, c.hScreenRemove} {
			showWindow(h, swHide)
		}
	}
	if !stack {
		showWindow(c.traySummary, swHide)
		showWindow(c.trayToggle, swHide)
		showWindow(c.trayClear, swHide)
	}
	if !visible {
		return
	}
	pad, gap, side, step := c.px(6), c.px(4), c.px(32), c.px(40)
	x, y := m+pad, y+pad
	w -= 2 * pad
	label := func(h uintptr, text string, x, y, w int32) {
		if getWindowText(h) != text {
			setWindowText(h, text)
		}
		c.setRow(h, true, x, y+(step-gap-c.smallH)/2, w, c.smallH)
	}
	if stack {
		r := rect{x, y, x + w, y + step - gap}
		c.trayRects = append(c.trayRects, r)
		toggle, clear := T("chat.expand"), "×"
		if expanded {
			toggle, clear = T("chat.collapse"), T("chat.remove_all")
		}
		setWindowText(c.trayToggle, toggle)
		setWindowText(c.trayClear, T("chat.remove_all"))
		c.drawLbl[c.trayClear] = clear
		cw := max(side, c.measureTextW(c.fontSmall, clear)+2*pad)
		tw := max(side, c.measureTextW(c.fontSmall, toggle)+2*pad)
		c.setRow(c.trayClear, true, r.Right-cw-gap, y+(r.h()-side)/2, cw, side)
		c.setRow(c.trayToggle, true, r.Right-cw-tw-2*gap, y+(r.h()-side)/2, tw, side)
		var total int64
		for _, a := range c.pendingAttachments {
			size := a.diskSize
			if size == 0 {
				size = int64(len(a.jpeg))
			}
			total += size
		}
		summary := fmt.Sprintf("%s · %s", T("chat.file_count", n), humanSize(total))
		if i18n.Language() == "ru" && n <= 4 {
			summary = fmt.Sprintf("%s · %s", T("chat.file_count_few", n), humanSize(total))
		}
		label(c.traySummary, summary, x+c.px(28), y, w-cw-tw-c.px(40))
		y += step
		if !expanded {
			return
		}
	}
	cell := w
	if n > 1 {
		cell = (w - gap) / 2
	}
	fi := 0
	for i, a := range c.pendingAttachments {
		left, top := x+int32(i%2)*(cell+gap), y+int32(i/2)*step
		r := rect{left, top, left + cell, top + step - gap}
		c.trayRects = append(c.trayRects, r)
		var h, remove uintptr
		start := left + pad
		if len(a.jpeg) > 0 {
			c.rectScreenBar = r
			h, remove = c.hScreenText, c.hScreenRemove
			unit := c.px(14)
			c.setRow(c.hScreenPreview, true, start, top+(r.h()-2*unit)/2, 3*unit, 2*unit)
			start += 3*unit + gap
		} else {
			if fi == 0 {
				c.rectChip = r
			}
			h, remove = c.trayLabels[fi], c.trayRemove[fi]
			fi++
			setWindowText(remove, T("chat.file_remove")+" "+a.name)
			if c.tips != nil {
				c.tips.set(h, a.name)
			}
		}
		end := r.Right - side - gap
		label(h, c.fitCaption(a, end-start), start, top, end-start)
		c.setRow(remove, true, end, top+(r.h()-side)/2, side, side)
	}
}

func (c *chatWindow) paintTray(dc uintptr) {
	if len(c.trayRects) == 0 {
		return
	}
	for i, r := range c.trayRects {
		c.paintAAFrame(dc, r, float64(uiMetrics.R8), uiPalette.surfaceRaised, chipFill, chipFill, 1)
		if i == 0 && len(c.pendingAttachments) > 2 {
			n := int(c.px(20))
			cv := newAACanvas(n, n, colorFromRef(chipFill))
			cv.drawVectorIcon(icoAttach, float64(n)/2, float64(n)/2, float64(n)*.85, colorFromRef(inkClr))
			cv.blitTo(dc, r.Left+c.px(4), r.Top+(r.h()-int32(n))/2)
		}
	}
	r := c.rectComposer
	y := r.Top + c.trayHeight()
	old, _, _ := procSelectObject.Call(dc, c.headDivPen)
	bubbleMoveToEx.Call(dc, uintptr(r.Left+c.px(10)), uintptr(y), 0)
	bubbleLineTo.Call(dc, uintptr(r.Right-c.px(10)), uintptr(y))
	procSelectObject.Call(dc, old)
}

// WM_DROPFILES only signals completion. Keep drag feedback independent of OLE ownership.
func (c *chatWindow) setDropHighlight(active bool) {
	if c.dropHighlight != active {
		c.dropHighlight = active
		invalidate(c.hwnd)
	}
}
