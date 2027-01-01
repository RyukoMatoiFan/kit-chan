package main

import (
	"strings"
	"unsafe"
)

const (
	idProfile = 740 + iota
	idProfileFormal
	idProfileInformal
	idProfileSave
)

type profilePanel struct {
	open                                                               bool
	form, problem                                                      string
	name, formal, informal, birthday, helper, notes, cancel, save, err uintptr
	labels                                                             [6]uintptr
	children                                                           []uintptr
}

func (p *profilePanel) edit(h uintptr) bool {
	return h == p.name || h == p.birthday || h == p.helper || h == p.notes
}

func (c *chatWindow) buildProfileControls() {
	p := &c.editor
	edit := func(style uint32) uintptr { return c.child("EDIT", 0, wsChild|wsTabStop|wsBorder|style, 0) }
	p.name = edit(esAutoHScroll)
	p.formal = c.btn("", idProfileFormal, btnNormal, wsChild)
	p.informal = c.btn("", idProfileInformal, btnNormal, wsChild)
	p.birthday = edit(esAutoHScroll)
	p.helper = edit(esAutoHScroll)
	p.notes = edit(esMultiline | esWantReturn | esAutoVScroll | wsVScroll)
	// EDIT counts UTF-16 units. Enforce the rune limit separately on EN_CHANGE.
	sendMsg(p.notes, emSetLimitText, 2*maxProfileNotesRunes, 0)
	p.cancel = c.btn("", idReturn, btnNormal, wsChild)
	p.save = c.btn("", idProfileSave, btnPrimary, wsChild)
	p.err = c.child("STATIC", 0, wsChild|ssLeft, 0)
	p.children = []uintptr{p.name, p.formal, p.informal, p.birthday, p.helper, p.notes, p.cancel, p.save, p.err}
	for i := range p.labels {
		p.labels[i] = c.child("STATIC", 0, wsChild|ssLeft, 0)
		p.children = append(p.children, p.labels[i])
	}
	c.applyProfileLanguage()
}

func (p *profilePanel) limitNotes() {
	text := strings.ReplaceAll(getWindowText(p.notes), "\r\n", "\n")
	if limited := trimRunes(text, maxProfileNotesRunes); limited != text {
		setWindowText(p.notes, crlf(limited))
		sendMsg(p.notes, emSetSel, ^uintptr(0), ^uintptr(0))
	}
}

func (c *chatWindow) applyProfileLanguage() {
	p := &c.editor
	for i, k := range []string{"name", "address", "birthday", "helper", "notes", "local"} {
		setWindowText(p.labels[i], T("profile."+k))
	}
	setWindowText(p.formal, T("profile.formal"))
	setWindowText(p.informal, T("profile.informal"))
	setWindowText(p.cancel, T("chat.cancel"))
	setWindowText(p.save, T("profile.save"))
	sendMsg(p.birthday, emSetCueBanner, 1, uintptr(unsafe.Pointer(u16ptr(T("profile.date_hint")))))
	sendMsg(p.helper, emSetCueBanner, 1, uintptr(unsafe.Pointer(u16ptr(T("profile.helper_hint")))))
}

func (c *chatWindow) selectAddress(form string) {
	p := &c.editor
	p.form = normalizeAddressForm(form)
	c.btnKind[p.formal], c.btnKind[p.informal] = btnPrimary, btnNormal
	if p.form == "informal" {
		c.btnKind[p.formal], c.btnKind[p.informal] = btnNormal, btnPrimary
	}
	invalidate(p.formal)
	invalidate(p.informal)
}

func (c *chatWindow) openProfilePanel() {
	if c.busy || c.editor.open {
		return
	}
	c.closePlayBar()
	c.closePanels()
	p := &c.editor
	p.open = true
	p.problem = ""
	setWindowText(p.name, c.profile.UserName)
	setWindowText(p.birthday, c.profile.Birthday)
	setWindowText(p.helper, c.profile.HelperLabel)
	setWindowText(p.notes, crlf(c.profile.UserNotes))
	c.selectAddress(c.profile.AddressForm)
	c.fitWindow()
	c.focusActiveControl()
}

func (c *chatWindow) saveProfile(p userProfile) error {
	if err := saveUserProfile(c.profilePath, p); err != nil {
		return err
	}
	c.profile = normalizeProfile(p)
	c.cache.system = ""
	if lang := c.profile.Language; lang != "" && lang != i18n.Setting() {
		if c.mascot != nil && c.mascot.chat == c {
			c.mascot.switchLanguage(lang)
		} else {
			i18n.SetLanguage(lang)
			c.applyLanguage()
		}
	}
	c.setProfile(c.profile)
	return nil
}

func (c *chatWindow) submitProfile() {
	p := &c.editor
	if !p.open {
		return
	}
	v := c.profile
	date, ok := parseBirthdayInput(getWindowText(p.birthday))
	if !ok {
		p.problem = "profile.invalid"
		c.fitWindow()
		setFocus(p.birthday)
		return
	}
	v.Birthday = date
	v.UserName = getWindowText(p.name)
	v.AddressForm = p.form
	v.HelperLabel = getWindowText(p.helper)
	v.UserNotes = strings.ReplaceAll(getWindowText(p.notes), "\r\n", "\n")
	if c.saveProfile(v) != nil {
		p.problem = "profile.failed"
		c.fitWindow()
		setFocus(p.save)
		return
	}
	c.panelCommand(idReturn)
}

func (c *chatWindow) profileTab(h uintptr, back bool) {
	p := &c.editor
	order := [...]uintptr{p.name, p.formal, p.informal, p.birthday, p.helper, p.notes, p.cancel, p.save, c.hReturn}
	c.kbdNav = true
	for i, v := range order {
		if h == v {
			step := 1
			if back {
				step = -1
			}
			setFocus(order[(i+step+len(order))%len(order)])
			return
		}
	}
	setFocus(p.name)
}

func (c *chatWindow) layoutProfile(m, y, w, bottom int32) {
	p := &c.editor
	gap := c.px(4)
	label := max(c.smallH, c.px(18))
	row := max(c.lineH+c.px(6), c.px(28))
	button := max(c.px(32), row)
	setWindowText(c.hPanelTitle, T("profile.title"))
	c.btnKind[c.hReturn] = btnNormal
	setWindowText(c.hReturn, T("profile.back"))
	back := max(c.px(72), c.measureTextW(c.fontSmall, T("profile.back"))+c.px(18))
	head := c.px(hHeadBar)
	backX := m + w - 2*c.px(closeSize) - c.px(8) - back
	c.setRow(c.hReturn, true, backX, (head-button)/2, back, button)
	c.setRow(c.hPanelTitle, true, m, (head-c.lineH)/2, backX-m-gap, c.lineH)
	field := func(i int, h uintptr) {
		c.setRow(p.labels[i], true, m, y, w, label)
		y += label
		c.setRow(h, true, m, y, w, row)
		y += row + gap
	}
	field(0, p.name)
	segment := min(w/3, max(c.px(94), max(c.measureTextW(c.fontSmallBold, T("profile.formal")), c.measureTextW(c.fontSmallBold, T("profile.informal")))+c.px(18)))
	x := m + w - 2*segment - gap
	c.setRow(p.labels[1], true, m, y+(button-label)/2, x-m-gap, label)
	c.setRow(p.formal, true, x, y, segment, button)
	c.setRow(p.informal, true, x+segment+gap, y, segment, button)
	y += button + gap
	field(2, p.birthday)
	if p.problem != "" {
		setWindowText(p.err, T(p.problem))
		c.setRow(p.err, true, m, y, w, label)
		y += label + gap
	}
	field(3, p.helper)
	c.setRow(p.labels[4], true, m, y, w, label)
	y += label
	footer := bottom - button
	half := (w - gap) / 2
	c.setRow(p.cancel, true, m, footer, half, button)
	c.setRow(p.save, true, m+w-half, footer, half, button)
	c.setRow(p.labels[5], true, m, footer-gap-label, w, label)
	c.setRow(p.notes, true, m, y, w, footer-2*gap-label-y)
}
