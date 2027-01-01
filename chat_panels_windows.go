//go:build windows

package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unsafe"
)

const (
	idSessions = 410 + iota
	idUndoHistory
	idLatest
	idReturn
	idNext
	idPrev
	idPanelRow
	idFolderAccess = 473
	idThinking     = 470
	idWebSearch    = 471
	idPCTools      = 472
	idFamily       = 432
	idMenuBtn      = 431
	idUndoBtn      = 430
	wmLatest       = wmApp + 35
)

func dayLabel(at time.Time) string {
	now := time.Now()
	day := at.Local().Format(time.DateOnly)
	switch day {
	case now.Format(time.DateOnly):
		return T("chat.today")
	case now.AddDate(0, 0, -1).Format(time.DateOnly):
		return T("chat.yesterday")
	}
	if at.IsZero() {
		return T("chat.today")
	}
	return day
}

func (c *chatWindow) inPanel() bool {
	return c.editor.open || c.topics.panel != 0 || c.foldersOpen || c.sessionsOpen || c.undoHistoryOpen || c.reading
}
func (c *chatWindow) closePanels() {
	c.editor.open = false
	c.cancelIntro()
	wasReading := c.reading
	c.closeTopicPanel()
	c.sessionsOpen, c.undoHistoryOpen, c.reading = false, false, false
	c.page = 0
	c.sessions = nil
	c.foldersOpen = false
	c.folderRows = nil
	c.recentTurns = nil
	c.panelSeq++
	c.panelError = false
	if wasReading {
		c.renderTranscript()
	}
}
func (c *chatWindow) panelCommand(id int) {
	if id == idKeyBtn {
		c.closePlayBar()
		if c.inPanel() {
			c.openKeyPanel(true)
		} else {
			c.toggleKeyPanel()
		}
		return
	}
	if id == idLatest {
		c.scrollEnd()
		c.updateLatest()
		return
	}
	if c.busy {
		return
	}
	switch id {
	case idNewChatBtn:
		if c.topics.active && !c.inPanel() {
			c.openTopicPanel(idTopicNotes)
		} else {
			c.startNewChat()
		}
		return
	case idSessions, idUndoHistory, idFolderAccess:
		c.closePlayBar()
		closeOnly := id == idFolderAccess && c.foldersOpen || id == idSessions && c.sessionsOpen || id == idUndoHistory && c.undoHistoryOpen
		c.closePanels()
		if !closeOnly {
			if id == idFolderAccess {
				c.foldersOpen = true
				c.refreshFolderRows()
			} else if id == idSessions {
				c.sessionsOpen = true
				c.sessions = c.historyStore.listSessions()
			} else {
				c.undoHistoryOpen = true
				c.loadUndoPanel()
			}
		}
	case idReturn:
		c.closePanels()
	case idNext:
		if (c.page+1)*max(1, c.panelSize) < max(len(c.folderRows), len(c.sessions), len(c.recentTurns)) {
			c.page++
		}
	case idPrev:
		c.page = max(0, c.page-1)
	default:
		i := id - idPanelRow
		if i < 0 || i >= 5 {
			return
		}
		j := c.page*max(1, c.panelSize) + i
		if c.foldersOpen && j < len(c.folderRows) {
			row := c.folderRows[j]
			c.panelError = c.changeFolder(row, false) != nil
			c.refreshFolderRows()
		}
		if c.undoHistoryOpen && j < len(c.recentTurns) {
			t := c.recentTurns[j]
			c.closePanels()
			c.localReply(undoDetails(t), []localAction{{label: T("undo.short"), kind: "restore", turn: &t}})
			return
		}

		if c.sessionsOpen && j < len(c.sessions) {
			c.selectSession(c.sessions[j].ID)
			return
		}
	}
	c.fitWindow()
	c.focusActiveControl()
}

func (c *chatWindow) selectSession(id string) {
	if id != "" && c.historyStore != nil && id != c.sessionID {
		c.notebooks.flush(c.sessionID)
		c.historyStore.switchSession(id)
		if c.historyStore.current().ID != id {
			c.panelError = true
			c.showSadError(errCodeStore01, T("chat.store_error"), "store")
			c.fitWindow()
			return
		}
		c.reloadSession()
	} else {
		c.closePanels()
		c.fitWindow()
		c.focusActiveControl()
	}
}

func (c *chatWindow) reloadSession() {
	c.resetConversation()
	c.attachHistoryStore(c.historyStore)
	c.clearChoices()
	c.renderTranscript()
	c.scrollEnd()
	c.fitWindow()
	c.focusActiveControl()
}

func (c *chatWindow) menuWidth() int32 {
	return c.px(closeSize)
}

func (c *chatWindow) newChatWidth() int32 {
	return c.measureTextW(c.fontSmall, c.buttonText(c.hNewChatBtn)) + c.px(20)
}

func (c *chatWindow) showChatMenu() {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	const mfGrayed = 1
	const tpmRightAlign = 8
	add := func(id uintptr, label string) {
		flags := uintptr(mfString)
		if c.busy && id != idKeyBtn {
			flags |= mfGrayed
		}
		procAppendMenuW.Call(menu, flags, id, uintptr(unsafe.Pointer(u16ptr(label))))
	}
	large := T("menu.large_text")
	if c.largeText {
		large = "• " + large
	}
	add(idMenuLargeText, large)
	add(idTopicOrdinary, "+ "+T("chat.new_chat"))
	if c.historyStore != nil {
		add(idTopicNew, T("topic.new"))
		if !c.topics.active {
			add(idTopicConvert, T("topic.convert"))
		}
	}
	add(idFamily, T("start.family"))
	add(idSessions, T("chat.past_sessions"))
	add(idUndoHistory, T("undo.menu"))
	add(idFolderAccess, T("folder.menu"))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	thinking, web, pc := c.modes.labels()
	add(idThinking, thinking)
	add(idWebSearch, web)
	add(idPCTools, pc)
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	label := T("speech.auto")
	if c.speakAuto {
		label = "• " + label
	}
	add(idSpeakAuto, label)
	add(idSpeechRate, T("speech.rate", T(rateLabel(c.speechRate))))
	hideCap := T("menu.hide_from_capture")
	if c.hideFromCapture {
		hideCap = "• " + hideCap
	}
	add(idMenuHideCapture, hideCap)
	if c.mascot != nil && c.mascot.settings != nil {
		sp := c.mascot.settings.load().Spend.currentMonth(time.Now())
		procAppendMenuW.Call(menu, uintptr(mfString|mfGrayed), 0, uintptr(unsafe.Pointer(u16ptr(T("spend.menu", formatUSD(sp.MonthUSD), sp.MonthRequests)))))
	}
	add(idProfile, T("profile.title"))
	add(idKeyBtn, T("chat.key_btn"))
	r := getWindowRect(c.hMenuBtn)
	// USER32 keeps the right-aligned popup on the current monitor.
	id, _, _ := procTrackPopupMenu.Call(menu, tpmReturnCmd|tpmRightAlign, uintptr(r.Right), uintptr(r.Bottom), 0, c.hwnd, 0)
	if id == idMenuLargeText || id == idMenuHideCapture {
		sendMsg(c.mascot.hwnd, wmCommand, id, 0)
		return
	}
	if id != 0 {
		sendMsg(c.hwnd, wmCommand, id, 0)
	}
}

type panelRowData struct{ title, subtitle, badge string }

func undoRow(t *undoTurn, engine *undoEngine) panelRowData {
	_, path, _ := firstTurnOp(t)
	sub := t.CreatedAt.Local().Format("15:04")
	if path != "" {
		dir := filepath.Dir(path)
		parts := strings.Split(strings.TrimPrefix(dir, filepath.VolumeName(dir)), "\\")
		parts = parts[max(0, len(parts)-2):]
		if i18n.Language() == "ru" {
			folders := map[string]string{"downloads": "Загрузки", "desktop": "Рабочий стол", "documents": "Документы", "pictures": "Изображения"}
			for i, p := range parts {
				if name := folders[strings.ToLower(p)]; name != "" {
					parts[i] = name
				}
			}
		}
		parent := strings.Trim(strings.Join(parts, "\\"), "\\")
		if parent == "" {
			parent = dir
		}
		if parent != "." {
			sub = RedactOutgoingText(parent) + " · " + sub
		}
	}
	for _, tx := range t.Txs {
		for _, op := range tx.Ops {
			if op.Kind == opQuarantine {
				return panelRowData{turnDescription(t), engine.retentionText() + " · " + sub, T("undo.short")}
			}
		}
	}
	return panelRowData{turnDescription(t), sub, T("undo.short")}
}

func (c *chatWindow) layoutPanel(cr rect, m, y, w int32) bool {
	if !c.editor.open {
		for _, h := range c.editor.children {
			showWindow(h, swHide)
		}
	}
	for _, h := range c.topics.children {
		showWindow(h, swHide)
	}
	for _, h := range []uintptr{c.hPanelNewChat, c.hPanelTitle, c.hPrev, c.hNext} {
		showWindow(h, swHide)
	}
	c.panelRowMeta = [5]panelRowData{}
	if !c.inPanel() {
		showWindow(c.hReturn, swHide)
		for _, h := range c.hRows {
			showWindow(h, swHide)
		}
		return false
	}
	c.welcome = welcomeLayout{}
	c.rectInstallBar, c.rectComposer, c.rectKeyEdit, c.rectChip, c.rectScreenBar, c.rectActionBar = rect{}, rect{}, rect{}, rect{}, rect{}, rect{}
	for _, h := range c.allChildren() {
		if h != c.hClose && h != c.hMenuBtn && h != c.hReturn && h != c.hTranscript {
			showWindow(h, swHide)
		}
	}
	bottom := cr.Bottom - m
	if c.reading {
		c.btnKind[c.hReturn] = btnPrimary
		setWindowText(c.hReturn, T("chat.continue"))
		c.setRow(c.hTranscript, true, m, y+c.px(6), w, bottom-y-c.px(52))
		c.updateLatest()
		return true
	}
	showWindow(c.hTranscript, swHide)
	if c.editor.open {
		c.layoutProfile(m, y, w, bottom)
		return true
	}
	if c.topics.panel != 0 {
		c.layoutTopicPanel(m, y, w, bottom)
		return true
	}
	title, n, kind := T("chat.sessions"), len(c.sessions), btnSessionCard
	empty := T("chat.empty")
	if c.foldersOpen {
		title, n, empty = T("folder.menu"), len(c.folderRows), T("folder.empty")
	} else if c.undoHistoryOpen {
		title, n, kind = T("undo.title"), len(c.recentTurns), btnUndoCard
		empty = T("undo.empty")
	} else {
		width := w
		if c.topics.switching {
			title = T("topic.mine")
			width = (w - c.px(6)) / 2
			setWindowText(c.hPanelNewChat, T("topic.ordinary"))
			c.setRow(c.topics.newBtn, true, m+width+c.px(6), bottom-c.px(38), width, c.px(38))
		} else {
			setWindowText(c.hPanelNewChat, "+ "+T("chat.new_chat"))
		}
		c.setRow(c.hPanelNewChat, true, m, bottom-c.px(38), width, c.px(38))
		bottom -= c.px(46)
	}
	c.btnKind[c.hReturn] = btnGhost
	back := "← " + title
	setWindowText(c.hReturn, back)
	c.setRow(c.hReturn, true, m, c.px(5), min(w-c.menuWidth()-c.px(36), c.measureTextW(c.fontSmall, back)+c.px(18)), c.px(32))
	if c.panelError {
		empty = T("chat.store_error")
	}
	if n == 0 || c.panelError {
		setWindowText(c.hPanelTitle, empty)
		height := min(bottom-y, c.px(72))
		if n > 0 {
			height = c.px(32)
		}
		c.setRow(c.hPanelTitle, true, m, y, w, height)
		if n == 0 {
			return true
		}
		y += c.px(36)
	}
	for _, h := range c.hRows {
		showWindow(h, swHide)
	}
	c.panelSize = panelCapacity(bottom-y, max(c.px(62), 2*max(c.lineH, c.smallH)+c.px(12)), c.px(36), n)
	c.page = min(c.page, (n-1)/c.panelSize)
	if n > c.panelSize {
		c.setRow(c.hPrev, c.page > 0, m+w-c.px(68), y, c.px(32), c.px(32))
		c.setRow(c.hNext, (c.page+1)*c.panelSize < n, m+w-c.px(32), y, c.px(32), c.px(32))
		y += c.px(36)
	}
	step := min(c.px(72), (bottom-y)/int32(c.panelSize))
	for i, h := range c.hRows[:c.panelSize] {
		j := c.page*c.panelSize + i
		if j >= n {
			break
		}
		var row panelRowData
		if c.foldersOpen {
			f := c.folderRows[j]
			row = panelRowData{title: folderLabel(f.path), subtitle: folderDuration(f.always) + " · " + T("folder.revoke")}
		} else if c.undoHistoryOpen {
			var engine *undoEngine
			if c.runner != nil {
				engine = c.runner.engine
			}
			row = undoRow(&c.recentTurns[j], engine)
			row.badge = "›"
		} else {
			a := c.sessions[j]
			row.title = strings.Join(strings.Fields(a.Title), " ")
			if row.title == "" {
				row.title = T("chat.new_chat")
			}
			if a.IsTopic {
				row.title = topicLabel(a)
			}
			date := dayLabel(a.UpdatedAt)
			if date == a.UpdatedAt.Local().Format(time.DateOnly) {
				date = a.UpdatedAt.Local().Format("02.01")
			}
			row.subtitle = date + " · " + a.UpdatedAt.Local().Format("15:04")
		}
		c.panelRowMeta[i] = row
		c.btnKind[h] = kind
		setWindowText(h, strings.Join(strings.Fields(row.title+" "+row.subtitle+" "+row.badge), " "))
		c.setRow(h, true, m, y+int32(i)*step, w, step-c.px(5))
	}
	return true
}

func (c *chatWindow) updateLatest() {
	if c.editor.open || c.hLatest == 0 || c.topics.panel != 0 || c.foldersOpen || c.sessionsOpen || c.undoHistoryOpen {
		return
	}
	latest := !c.isTranscriptAtBottom() && !c.welcomeCanvasVisible()
	if c.reading {
		m := c.px(uiMargin)
		cr := getClientRect(c.hwnd)
		h := c.px(38)
		y, w := cr.Bottom-m-h, cr.Right-2*m
		lw := c.latestWidth()
		if latest {
			w -= lw + c.px(6)
		}
		c.setRow(c.hReturn, true, m, y, w, h)
		c.setRow(c.hLatest, latest, cr.Right-m-lw, y, lw, h)
		return
	}
	c.layoutActionBar(latest)
}

func (c *chatWindow) overlay() *highlightOverlay {
	if c.runner == nil || c.runner.ui == nil {
		return nil
	}
	return c.runner.ui.active.Load()
}
func (c *chatWindow) dismissOverlay() {
	if o := c.overlay(); o != nil {
		o.dismiss()
	}
}
func txDescription(tx *undoManifest) string {
	if len(tx.Ops) == 0 {
		return RedactOutgoingText(tx.Summary)
	}
	return fmt.Sprintf("%s (%d)", T("undo."+string(tx.Ops[0].Kind)), len(tx.Ops))
}
func (c *chatWindow) actionText() string {
	switch {
	case c.overlay() != nil:
		return T("overlay.remove")
	case c.notice != "":
		return T(c.notice)
	case c.legacyReceipt():
		return txDescription(c.receipt) + " · " + T("undo.restore")
	case c.suggestedAction == "reveal_file":
		return T("chat.reveal")
	}
	return actionLabel(c.suggestedAction)
}
func (c *chatWindow) clickAction() {
	switch {
	case c.overlay() != nil:
		c.dismissOverlay()
	case c.busy:
		return
	case c.notice != "":
		c.notice = ""
		c.fitWindow()
	case c.activeTurn != nil && !c.followupPromptOpen && c.suggestedAction == "":
		c.restore(c.activeTurn)
	case c.suggestion.Action != "" && c.suggestion.Action == c.suggestedAction:
		if err := c.suggestion.confirm(c.runner.engine.view().Policy, c.hwnd); err != nil {
			if code, sad := classifyFriendError(err); sad {
				c.showSadError(code, T("confirm.failed"), "windows")
			} else {
				c.appendError(T("confirm.failed"))
			}
		}
	default:
		c.runSuggestedAction()
	}
}

func (c *chatWindow) restore(turn *undoTurn) {
	if c.busy || c.reading || c.runner == nil {
		return
	}
	c.closePanels()
	c.clearChoices()
	c.committing = true
	c.busy = true
	c.progress = ""
	c.refreshSend()
	c.fitWindow()
	go func() {
		err := c.runner.RewindTurn(turn)
		runOnUI(c.hwnd, func() {
			c.committing = false
			c.busy = false
			c.syncUndo()
			c.refreshSend()
			c.notice = "undo.done"
			var partial *partialUndo
			if errors.As(err, &partial) {
				c.notice = "undo.conflict"
			} else if err != nil {
				c.notice = ""
				if _, sad := classifyFriendError(err); sad {
					c.showSadError(errCodeStore01, T("guard.store"), "store")
				} else if reason := humanError(err); reason != "" {
					c.appendError(reason)
				} else {
					c.appendError(T("confirm.failed"))
				}
			}
			if err == nil || partial != nil {
				summary := T(c.notice)
				if partial != nil {
					summary = partial.details()
				}
				marker := summary + " · " + turnDescription(turn)
				if partial != nil && len(partial.result.Skipped) > 0 {
					c.appendMeta(marker)
					c.fitWindow()
					return
				}
				msg := chatMessage{Role: "assistant", Content: marker}
				if turn.SessionID != "" && turn.SessionID != c.sessionID {
					if partial != nil {
						c.appendMeta(marker)
					}
					if c.historyStore.appendSessionMessage(turn.SessionID, msg) != nil {
						c.showSadError(errCodeStore01, T("chat.store_error"), "store")
					}
					c.fitWindow()
					return
				}
				if c.activeTurn != nil && c.activeTurn.TurnID == turn.TurnID {
					c.activeTurn, c.receipt = nil, nil
				}
				for i := range c.entries {
					e := &c.entries[i]
					if e.turn != nil && e.turn.TurnID == turn.TurnID {
						e.turnReverted = err == nil
						e.turn = nil
						c.transcript.update(i)
						break
					}
				}
				c.history = append(c.history, msg)
				c.modelHistory = append(c.modelHistory, msg)
				c.appendMeta(marker)
				if c.historyStore.save(c.history) != nil {
					c.showSadError(errCodeStore01, T("chat.store_error"), "store")
				}
			}
			c.fitWindow()
		})
	}()
}

func (c *chatWindow) changeMode(id int) {
	if c.busy {
		return
	}
	m := c.modes
	switch id {
	case idThinking:
		m.thinking = map[string]string{"auto": "fast", "fast": "deep", "deep": "auto"}[m.thinkingMode()]
	case idWebSearch:
		if m.web == "off" {
			m.web = "auto"
		} else {
			m.web = "off"
		}
	case idPCTools:
		m.pcDisabled = !m.pcDisabled
	}
	if c.saveModes != nil && c.saveModes(m) != nil {
		c.showSadError(errCodeSys01, T("chat.store_error"), "windows")
		return
	}
	c.modes = m
	if m.pcDisabled {
		c.dismissOverlay()
		c.clearChoices()
	}
}

func undoDetails(t undoTurn) string {
	lines := []string{turnDescription(&t)}
	for _, tx := range t.Txs {
		for _, op := range tx.Ops {
			path := op.SrcPath
			if path == "" {
				path = op.DstPath
			} else if op.DstPath != "" {
				path += " → " + op.DstPath
			}
			lines = append(lines, T("undo."+string(op.Kind))+" · "+displayLiteral(path))
		}
	}
	return strings.Join(lines, "\n")
}
func (p *partialUndo) details() string {
	lines := []string{p.summary()}
	for _, v := range p.result.Conflicts {
		if v.SavedAs != "" {
			lines = append(lines, displayLiteral(filepath.Base(v.Path))+" · "+T("undo.saved_as", displayLiteral(v.SavedAs)))
		} else {
			lines = append(lines, displayLiteral(filepath.Base(v.Path)))
		}
	}
	for _, v := range p.result.Skipped {
		lines = append(lines, displayLiteral(filepath.Base(v)))
	}
	return strings.Join(lines, "\n")
}
