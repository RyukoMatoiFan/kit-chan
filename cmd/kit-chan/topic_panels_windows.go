//go:build windows

package main

import "strings"

const (
	idTopicNew = 620 + iota
	idTopicOrdinary
	idTopicConvert
	idTopicNotes
	idTopicSave
	idTopicPin
	idTopicRefresh
	idTopicDelete
	idTopicConfirm
	idTopicCancel
	idTopicSteps
	idTopicHome
	idTopicBlank
	idTopicIcon
	idTopicLast      = idTopicIcon + 5
	timerTopic       = 78
	timerTopicManual = 79
	wsBorder         = 0x00800000
)

var topicIcons = [...]string{"", "📘", "📝", "💡", "🏠", "✨"}

type topicUI struct {
	manualRunID, lastManualRunID                        uint64
	active, switching, updated                          bool
	label                                               string
	panel                                               int
	pinned, confirming                                  bool
	icon                                                int
	original                                            string
	children                                            []uintptr
	title, rules, notes                                 uintptr
	labels                                              [3]uintptr
	icons                                               [len(topicIcons)]uintptr
	templates                                           [3]uintptr
	save, pin, refresh, remove, confirm, cancel, newBtn uintptr
}

func topicLabel(a chatSession) string {
	icon := a.Icon
	if icon == "" {
		icon = "◇"
	}
	title := strings.Join(strings.Fields(a.Title), " ")
	if title == "" {
		title = T("topic.short")
	}
	return icon + " " + title
}

func (c *chatWindow) topicBadgeHit(x, y int32) bool {
	return c.topics.active && !c.busy && !c.inPanel() && ptInRect(c.headerText, x, y)
}

func (c *chatWindow) topicActionLabel() string {
	if c.topics.active {
		return T("topic.notes")
	}
	return T("chat.new_chat")
}

func (c *chatWindow) setTopicHeader(a chatSession) {
	c.topics.active = a.IsTopic
	c.topics.label = topicLabel(a)
	c.topics.updated = false
	if c.hwnd != 0 {
		setWindowText(c.hNewChatBtn, c.topicActionLabel())
		c.refreshTooltips()
		invalidate(c.hwnd)
	}
}

func (c *chatWindow) notebookCallback() func(notebookResult) {
	hwnd := c.hwnd
	return func(result notebookResult) {
		call := stashUICall(func() {
			if c.sessionID != result.id || !c.topics.active {
				return
			}
			p := &c.topics
			if result.manual {
				if result.runID != p.manualRunID {
					return
				}
				p.manualRunID = 0
				procKillTimer.Call(hwnd, timerTopicManual)
				if !result.ok {
					setWindowText(c.hPanelTitle, T("topic.unavailable"))
					return
				}
			} else if p.manualRunID != 0 || result.runID < p.lastManualRunID {
				return
			}
			p.updated = true
			procSetTimer.Call(hwnd, timerTopic, 3000, 0)
			if p.panel == idTopicNotes {
				if getWindowText(p.notes) == p.original {
					p.original = crlf(c.historyStore.current().Notebook)
					setWindowText(p.notes, p.original)
				}
				setWindowText(c.hPanelTitle, T("topic.updated"))
			}
			invalidate(hwnd)
		})
		if ok, _, _ := procPostMessageW.Call(hwnd, wmAppInvoke, call, 0); ok == 0 {
			takeUICall(call)
		}
	}
}

func (c *chatWindow) topicEdit(h uintptr) bool {
	p := &c.topics
	return h != 0 && (h == p.title || h == p.rules || h == p.notes)
}

func (c *chatWindow) buildTopicControls() {
	p := &c.topics
	add := func(h uintptr) uintptr { p.children = append(p.children, h); return h }
	button := func(id, kind int) uintptr { return add(c.btn("", int32(id), kind, wsChild)) }
	edit := func(style uint32, limit int) uintptr {
		h := add(c.child("EDIT", 0, wsChild|wsTabStop|wsBorder|style, 0))
		// Native limits count UTF-16 units. Validate runes on save, including pasted text.
		sendMsg(h, emSetLimitText, uintptr(2*limit), 0)
		return h
	}
	for i := range p.labels {
		p.labels[i] = add(c.child("STATIC", 0, wsChild|ssLeft, 0))
	}
	p.title = edit(esAutoHScroll, maxTopicTitleRunes)
	for i := range p.icons {
		p.icons[i] = button(idTopicIcon+i, btnChip)
	}
	for i := range p.templates {
		p.templates[i] = button(idTopicSteps+i, btnChip)
	}
	const multi = esMultiline | esWantReturn | esAutoVScroll | wsVScroll
	p.rules = edit(multi, maxTopicInstructionsRunes)
	p.notes = edit(multi, maxTopicNotebookRunes)
	p.save = button(idTopicSave, btnPrimary)
	p.pin = button(idTopicPin, btnChip)
	p.refresh = button(idTopicRefresh, btnChip)
	p.remove = button(idTopicDelete, btnDangerLink)
	p.confirm = button(idTopicConfirm, btnDangerLink)
	p.cancel = button(idTopicCancel, btnGhost)
	p.newBtn = button(idTopicNew, btnChip)
	c.applyTopicLanguage()
}

func (c *chatWindow) applyTopicLanguage() {
	p := &c.topics
	setWindowText(c.hNewChatBtn, c.topicActionLabel())
	for i, key := range []string{"topic.title", "topic.rules", "topic.live"} {
		setWindowText(p.labels[i], T(key))
	}
	for i, key := range []string{"topic.steps", "topic.home", "topic.blank"} {
		setWindowText(p.templates[i], T(key))
	}
	for i, icon := range topicIcons {
		if i == 0 {
			icon = T("topic.none")
		}
		setWindowText(p.icons[i], icon)
	}
	setWindowText(p.newBtn, "+ "+T("topic.new"))
	setWindowText(p.refresh, T("topic.refresh"))
	setWindowText(p.remove, T("topic.delete"))
	setWindowText(p.confirm, T("topic.confirm"))
	setWindowText(p.cancel, T("chat.cancel"))
	setWindowText(p.save, T("topic.save"))
	if p.panel == idTopicNew {
		setWindowText(p.save, T("topic.make"))
	}
	key := "topic.pin"
	if p.pinned {
		key = "topic.unpin"
	}
	setWindowText(p.pin, T(key))
}

func (c *chatWindow) closeTopicPanel() {
	p := &c.topics
	p.switching = false
	if p.panel == 0 {
		return
	}
	procKillTimer.Call(c.hwnd, timerTopicManual)
	p.manualRunID = 0
	p.panel = 0
	p.confirming = false
	p.original = ""
	for _, h := range []uintptr{p.title, p.rules, p.notes} {
		setWindowText(h, "")
	}
}

func (c *chatWindow) openTopicSwitcher() {
	if c.busy || c.historyStore == nil {
		return
	}
	c.closePlayBar()
	c.closePanels()
	c.topics.switching = true
	c.sessionsOpen = true
	c.sessions = c.historyStore.listTopics()
	c.fitWindow()
	c.focusActiveControl()
}

func (c *chatWindow) openTopicPanel(mode int) {
	if c.busy {
		return
	}
	c.closePlayBar()
	c.closePanels()
	p := &c.topics
	p.panel = mode
	p.icon = 0
	if mode == idTopicNotes {
		a := c.historyStore.current()
		p.pinned = a.Pinned
		p.original = crlf(a.Notebook)
		setWindowText(p.title, a.Title)
		setWindowText(p.rules, crlf(a.Instructions))
		setWindowText(p.notes, p.original)
	}
	setWindowText(c.hPanelTitle, "")
	c.applyTopicLanguage()
	c.fitWindow()
	c.focusActiveControl()
}

func (c *chatWindow) layoutTopicPanel(m, y, w, bottom int32) {
	p := &c.topics
	gap, row := c.px(6), c.px(32)
	label := max(c.px(20), c.lineH) + gap
	c.btnKind[c.hReturn] = btnGhost
	key := "topic.notes"
	if p.panel == idTopicNew {
		key = "topic.new"
	}
	setWindowText(c.hReturn, "← "+T("topic.back")+" · "+T(key))
	c.setRow(c.hReturn, true, m, c.px(5), w-c.px(80), row)
	put := func(h uintptr, height int32) { c.setRow(h, true, m, y, w, height); y += height + gap }
	put(p.labels[0], label-gap)
	put(p.title, row)
	c.setRow(c.hPanelTitle, true, m, bottom-row-label-gap, w, label)
	c.setRow(p.save, true, m, bottom-row, w, row)
	end := bottom - row - label - 2*gap
	if p.panel == idTopicNew {
		size := (w-c.px(130))/5 - gap
		x := m
		for i, h := range p.icons {
			width := size
			if i == 0 {
				width = w - 5*(size+gap)
			}
			c.btnKind[h] = btnChip
			if i == p.icon {
				c.btnKind[h] = btnPrimary
			}
			c.setRow(h, true, x, y, width, row)
			x += width + gap
		}
		y += row + gap
		for _, h := range p.templates {
			put(h, row)
		}
		put(p.labels[1], label-gap)
		put(p.rules, end-y)
		return
	}
	put(p.labels[1], label-gap)
	half := (w - gap) / 2
	actions := end - 2*(row+gap)
	put(p.rules, (actions-y-label-2*gap)*2/5)
	put(p.labels[2], label-gap)
	put(p.notes, actions-y-gap)
	c.setRow(p.pin, true, m, y, half, row)
	c.setRow(p.refresh, true, m+half+gap, y, w-half-gap, row)
	y += row + gap
	if p.confirming {
		cancel := c.px(112)
		c.setRow(p.confirm, true, m, y, w-cancel-gap, row)
		c.setRow(p.cancel, true, m+w-cancel, y, cancel, row)
	} else {
		put(p.remove, row)
	}
}

func (c *chatWindow) topicCommand(id int) {
	if c.busy {
		return
	}
	p, hs := &c.topics, c.historyStore
	fail := func() {
		if p.panel != 0 {
			setWindowText(c.hPanelTitle, T("chat.store_error"))
		} else {
			c.showSadError(errCodeStore01, T("chat.store_error"), "store")
		}
	}
	switch id {
	case idTopicOrdinary:
		c.startNewChat()
		return
	case idTopicNew:
		c.openTopicPanel(id)
		return
	case idTopicConvert:
		if p.active {
			return
		}
		if hs == nil {
			fail()
			return
		}
		if c.sessionID == "" {
			c.sessionID = hs.startNewSession()
			if c.sessionID == "" {
				fail()
				return
			}
		}
		yes := true
		patch := topicMetaPatch{IsTopic: &yes, Pinned: &yes}
		if hs.current().Title == "" {
			title := T("topic.short")
			patch.Title = &title
		}
		if hs.updateTopicMeta(c.sessionID, patch) != nil {
			fail()
			return
		}
		c.closePanels()
		c.setTopicHeader(hs.current())
		c.fitWindow()
		c.focusActiveControl()
		return
	}
	if p.panel == 0 {
		return
	}
	if p.panel == idTopicNew {
		switch id {
		case idTopicSteps:
			setWindowText(p.rules, T("topic.steps_text"))
		case idTopicHome:
			setWindowText(p.rules, T("topic.home_text"))
		case idTopicBlank:
			setWindowText(p.rules, "")
		default:
			if id >= idTopicIcon && id <= idTopicLast {
				p.icon = id - idTopicIcon
				c.layout()
				setFocus(p.icons[p.icon])
				invalidate(p.icons[p.icon])
			}
		}
		if id != idTopicSave {
			return
		}
	}
	if hs == nil {
		fail()
		return
	}
	switch id {
	case idTopicSave:
		title := strings.TrimSpace(getWindowText(p.title))
		rules := strings.ReplaceAll(getWindowText(p.rules), "\r\n", "\n")
		notes := strings.ReplaceAll(getWindowText(p.notes), "\r\n", "\n")
		if title == "" {
			setWindowText(c.hPanelTitle, T("topic.required"))
			setFocus(p.title)
			return
		}
		for _, f := range []struct {
			h uintptr
			s string
			n int
		}{{p.title, title, maxTopicTitleRunes}, {p.rules, rules, maxTopicInstructionsRunes}, {p.notes, notes, maxTopicNotebookRunes}} {
			if len([]rune(f.s)) > f.n {
				setWindowText(c.hPanelTitle, T("topic.limit", f.n))
				setFocus(f.h)
				return
			}
		}
		if p.panel == idTopicNew {
			c.notebooks.flush(c.sessionID)
			if _, err := hs.createTopic(title, topicIcons[p.icon], rules, true); err != nil {
				fail()
				return
			}
			c.reloadSession()
			return
		}
		patch := topicMetaPatch{Title: &title, Instructions: &rules}
		if getWindowText(p.notes) != p.original {
			patch.Notebook = &notes
		}
		if hs.updateTopicMeta(c.sessionID, patch) != nil {
			fail()
			return
		}
		c.setTopicHeader(hs.current())
		c.panelCommand(idReturn)
	case idTopicPin:
		pin := !p.pinned
		if hs.updateTopicMeta(c.sessionID, topicMetaPatch{Pinned: &pin}) != nil {
			fail()
			return
		}
		p.pinned = pin
		c.applyTopicLanguage()
		invalidate(p.pin)
	case idTopicRefresh:
		key := "topic.unavailable"
		if p.manualRunID != 0 {
			return
		}
		if !c.offline.Load() {
			p.manualRunID = c.notebooks.TriggerManual(c.sessionID)
		}
		if p.manualRunID != 0 {
			p.lastManualRunID = p.manualRunID
			key = "topic.updating"
			procSetTimer.Call(c.hwnd, timerTopicManual, 23000, 0)
		} else {
			p.lastManualRunID = notebookRunID.Add(1)
		}
		setWindowText(c.hPanelTitle, T(key))
	case idTopicDelete, idTopicCancel:
		p.confirming = id == idTopicDelete
		c.layout()
		if p.confirming {
			setFocus(p.cancel)
		} else {
			setFocus(p.remove)
		}
	case idTopicConfirm:
		if !p.confirming {
			return
		}
		if hs.deleteTopic(c.sessionID) != nil {
			fail()
			return
		}
		c.reloadSession()
	}
}
