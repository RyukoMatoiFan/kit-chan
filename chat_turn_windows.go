//go:build windows

package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

var procRedrawChat = user32.NewProc("RedrawWindow")

func (c *chatWindow) syncUndo() {
	c.walSeq++
	seq, id, h := c.walSeq, c.sessionID, c.hwnd
	if id == "" || h == 0 || c.runner == nil || c.runner.engine == nil {
		return
	}
	engine := c.runner.engine
	go func() {
		t, err := engine.LatestUndoableTurn(id)
		runOnUI(h, func() {
			if seq != c.walSeq || c.sessionID != id {
				return
			}
			if err != nil {
				if _, sad := classifyFriendError(err); sad {
					c.showSadError(errCodeStore01, T("guard.store"), "store")
				}
			} else {
				c.activeTurn = t
				c.receipt = nil
				if t != nil {
					c.receipt = &t.Txs[0]
					c.bindHistoryTurn(t)
				}
			}
			c.fitWindow()
		})
	}()
}

func (c *chatWindow) loadUndoPanel() {
	if c.runner == nil || c.runner.engine == nil {
		return
	}
	seq, h, e := c.panelSeq, c.hwnd, c.runner.engine
	go func() {
		turns, err := e.ListUndoableTurns("", 5)
		runOnUI(h, func() {
			if !c.undoHistoryOpen || seq != c.panelSeq {
				return
			}
			c.recentTurns, c.panelError = turns, err != nil
			if _, sad := classifyFriendError(err); sad {
				c.showSadError(errCodeStore01, T("guard.store"), "store")
			}
			c.fitWindow()
		})
	}()
}

func (c *chatWindow) legacyReceipt() bool { return c.activeTurn == nil && c.receipt != nil }

func (c *chatWindow) hasInlineTurn(t *undoTurn) bool {
	for i := range c.entries {
		if u := c.entries[i].turn; u != nil && u.TurnID == t.TurnID {
			return true
		}
	}
	return false
}

func (c *chatWindow) bindReply(t *undoTurn) {
	for i := len(c.entries) - 1; i >= 0; i-- {
		e := &c.entries[i]
		if e.kind == eYou {
			return
		}
		if e.kind == eKit {
			e.turn = t
			c.transcript.update(i)
			return
		}
	}
}

func (c *chatWindow) bindHistoryTurn(t *undoTurn) {
	if c.hasInlineTurn(t) || t.CreatedAt.IsZero() {
		return
	}
	replies := 0
	for _, e := range c.entries {
		if e.kind == eKit {
			replies++
		}
	}
	// Stored messages have save times but no WAL identifiers. Only consider
	// the first saved response following the operation in this session.
	for i := range c.entries {
		e := &c.entries[i]
		if e.at.Before(t.CreatedAt) {
			continue
		}
		if e.at.Sub(t.CreatedAt) > 10*time.Minute {
			return
		}
		if e.kind == eYou && (i+1 >= len(c.entries) || !c.entries[i+1].at.Equal(e.at)) {
			return
		}
		if e.kind == eKit {
			if replies > 1 && (!e.hasDate || (i+1 < len(c.entries) && c.entries[i+1].at.Equal(e.at))) {
				return
			}
			if e.turn == nil && !e.turnReverted {
				e.turn = t
				c.transcript.update(i)
			}
			return
		}
	}
}

func firstTurnOp(t *undoTurn) (op undoOpRecord, path string, count int) {
	for _, tx := range t.Txs {
		if count == 0 && len(tx.Ops) > 0 {
			op = tx.Ops[0]
		}
		count += len(tx.Ops)
	}
	path = op.DstPath
	if op.Kind == opQuarantine || path == "" {
		path = op.SrcPath
	}
	return
}

func turnDescription(t *undoTurn) string {
	op, path, count := firstTurnOp(t)
	if count == 0 {
		return T("undo.title")
	}
	if count > 0 {
		if path != "" {
			name := RedactOutgoingText(filepath.Base(path))
			label := T("undo." + string(op.Kind))
			if i18n.Language() == "ru" {
				switch op.Kind {
				case opMoveRename:
					label = "Переместила"
				case opCreateDir:
					label = "Создала папку"
				case opEditFile:
					label = "Изменила файл"
				case opCreateFile:
					label = "Создала файл"
				}
			}
			description := label + " «" + name + "»"
			if count > 1 {
				description += fmt.Sprintf("  +%d", count-1)
			}
			return description
		}
	}
	if len(t.Txs) == 1 && count > 0 {
		return txDescription(&t.Txs[0])
	}
	counts := map[undoOpKind]int{}
	for _, tx := range t.Txs {
		for _, op := range tx.Ops {
			counts[op.Kind]++
		}
	}
	if i18n.Language() == "ru" {
		var parts []string
		for _, item := range []struct {
			k     undoOpKind
			label string
		}{
			{opMoveRename, "Перемещено"}, {opCreateDir, "Папок создано"}, {opQuarantine, "В карантине"}, {opEditFile, "Изменено"}, {opCreateFile, "Создано"},
		} {
			if n := counts[item.k]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", item.label, n))
			}
		}
		return strings.Join(parts, " · ")
	}
	var parts []string
	for _, k := range []undoOpKind{opMoveRename, opCreateDir, opQuarantine, opEditFile, opCreateFile} {
		if n := counts[k]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s (%d)", T("undo."+string(k)), n))
		}
	}
	return strings.Join(parts, ", ")
}

func (c *chatWindow) latestWidth() int32 {
	label := T("chat.latest")
	if getWindowText(c.hLatest) != label {
		setWindowText(c.hLatest, label)
	}
	return c.measureTextW(c.fontSmall, label) + c.px(24)
}

func (c *chatWindow) detachedUndo() bool {
	return c.activeTurn != nil && !c.hasInlineTurn(c.activeTurn)
}

func (c *chatWindow) iconLabelWidth(h uintptr) int32 {
	return c.measureTextW(c.fontSmall, c.buttonText(h)) + c.px(40)
}

func (c *chatWindow) layoutActionBar(latest bool) {
	r := c.rectActionBar
	gap := c.px(4)
	if c.delayed {
		latest = false
	}
	if latest {
		lw := c.latestWidth()
		c.setRow(c.hLatest, true, r.Right-lw, r.Top, lw, r.h())
		r.Right -= lw + gap
	} else {
		showWindow(c.hLatest, swHide)
	}
	for _, h := range []uintptr{c.hStop, c.hWait} {
		if !c.delayed {
			showWindow(h, swHide)
			continue
		}
		w := c.measureTextW(c.fontSmall, c.buttonText(h)) + c.px(22)
		c.setRow(h, true, r.Right-w, r.Top, w, r.h())
		r.Right -= w + gap
	}
	c.setRow(c.hProgress, c.busy && c.progress != "", r.Left, r.Top, r.w(), r.h())
	copyVisible := !c.busy && r.h() > 0
	if copyVisible {
		enableWindow(c.hCopyBtn, c.lastKitReply() != "")
		cw := c.iconLabelWidth(c.hCopyBtn)
		c.setRow(c.hCopyBtn, true, r.Left, r.Top, cw, r.h())
		r.Left += cw + gap
	} else {
		showWindow(c.hCopyBtn, swHide)
	}
	if !c.busy && c.detachedUndo() {
		label := c.buttonText(c.hUndoBtn)
		bw := min(r.w(), c.measureTextW(c.fontSmall, label)+c.px(20))
		c.setRow(c.hUndoBtn, bw >= c.px(32), r.Right-bw, r.Top, bw, r.h())
		r.Right -= bw + gap
	} else {
		showWindow(c.hUndoBtn, swHide)
	}
	if !copyVisible || !c.pcHelpMode {
		showWindow(c.hDidntWorkBtn, swHide)
		showWindow(c.hCopyReportBtn, swHide)
		return
	}
	for i, h := range []uintptr{c.hDidntWorkBtn, c.hCopyReportBtn} {
		width := min(r.w(), c.measureTextW(c.fontLink, c.buttonText(h))+c.px(6))
		if i == 0 {
			width = min(width, max(r.w()/2, r.w()-c.px(60)))
		}
		c.setRow(h, width >= c.px(32), r.Left, r.Top, width, r.h())
		r.Left += width + gap
	}
}

// Synchronous file operations finish before the next message loop iteration.
func (c *chatWindow) showFileProgress(key string) func() {
	if c.busy || c.hwnd == 0 || !isWindowVisible(c.hwnd) {
		return func() {}
	}
	c.busy = true
	c.progress = T(key)
	c.progressAt = time.Time{}
	c.paintProgress()
	c.fitWindow()
	procRedrawChat.Call(c.hwnd, 0, 0, 0x1|0x80|0x100) // invalidate children and paint now
	return func() {
		c.busy = false
		c.progress = ""
		c.fitWindow()
		c.refreshSend()
	}
}

func (c *chatWindow) paintProgress() {
	if c.hProgress == 0 || time.Since(c.progressAt) < 300*time.Millisecond {
		return
	}
	if getWindowText(c.hProgress) != c.progress {
		setWindowText(c.hProgress, c.progress)
		c.progressAt = time.Now()
	}
}

func progressText(ev stepEvent) string {
	if ev.Phase == "failed" {
		return strings.TrimRight(T("chat.error_prefix"), " :：")
	}
	key := "status.think"
	switch ev.Operation {
	case "web_search":
		key = "status.web"
	case "think_deeper":
		key = "status.deep"
	case "find_recent_files", "list_folder", "list_files", "find_files", "search_files":
		key = "status.files"
		if ev.Name != "" {
			name := RedactOutgoingText(ev.Name)
			if i18n.Language() == "ru" {
				if tr := map[string]string{"Downloads": "Загрузки", "Desktop": "Рабочий стол", "Documents": "Документы", "Pictures": "Изображения"}[name]; tr != "" {
					name = tr
				}
			}
			return T("status.folder", name)
		}
	case "read_document", "read_text_file":
		key = "status.read"
		if ev.Table {
			key = "status.table"
		}
	case "open_app", "list_open_windows", "inspect_active_window":
		key = "status.window"
	case "highlight_ui_element":
		key = "status.highlight"
	case "create_folder", "create_file", "move_or_rename_files", "quarantine_files", "edit_text_file":
		key = "status.change"
		if ev.Phase == "succeeded" && (ev.Operation == "create_file" || ev.Operation == "edit_text_file") {
			key = "status.saving"
		}
	case "privacy":
		key = "status.private"
	}
	return T(key)
}

// Drain the preceding assistant segment before the next model request starts.
func postStep(c *chatWindow, seq uint64, name string, events ...stepEvent) {
	ev := stepEvent{Phase: "started", Operation: name}
	if len(events) > 0 {
		ev = events[0]
	}
	c.reqMu.Lock()
	if seq != c.reqSeq {
		c.reqMu.Unlock()
		return
	}
	chunk := c.streamBuf.String()
	c.streamBuf.Reset()
	c.reqMu.Unlock()
	runOnUI(c.hwnd, func() {
		if !c.busy || seq != c.reqSeq {
			return
		}
		if c.reveal.cancelled {
			return
		}
		if chunk != "" {
			c.stopThinking()
		}
		c.reveal.enqueue(chunk)
		if ev.Phase == "started" && !c.reveal.snapshot {
			if len(c.reveal.pending) > 0 || c.streamEntryID != 0 && len(c.reveal.segments) == 0 {
				c.reveal.segments = append(c.reveal.segments, c.reveal.pending)
				c.reveal.pending = nil
			}
		}
		if !c.reveal.animated {
			c.tickReveal(time.Now())
		}
		if c.delayed {
			return
		}
		if ev.Phase == "started" || ev.Operation == "web_search" || ev.Operation == "think_deeper" || ev.Phase == "succeeded" {
			c.progressAt = time.Time{}
		}
		c.progress = progressText(ev)
		c.paintProgress()
	})
}

func (c *chatWindow) selection() [2]textPos {
	return [2]textPos{c.transcript.anchor, c.transcript.caret}
}

func (c *chatWindow) beginStream() {
	if c.streamEntryID == 0 {
		c.clearChoices()
		c.streamEntryID = c.allocEntryID()
		if t := c.transcript; t != nil && c.reveal.animated && !t.manual && (t.followTail || t.anchorEntryID != 0) {
			t.anchorEntryID = c.streamEntryID
		}
		c.entries = append(c.entries, entry{at: time.Now(), hasDate: true, id: c.streamEntryID, kind: eKit})
	}
}

func (c *chatWindow) appendStream(chunk string) {
	if chunk == "" {
		return
	}
	c.beginStream()
	chunk = c.streamFilter.push(chunk)
	if chunk == "" {
		return
	}
	c.streamText.WriteString(chunk)
	c.entries[len(c.entries)-1].text = c.streamText.String()
	c.transcript.update(len(c.entries) - 1)
}

func (c *chatWindow) streamRemainder() string {
	return strings.TrimSpace(c.streamText.String() + c.streamFilter.finish())
}

// The final API reply supersedes the streamed preview.
func (c *chatWindow) finishStream(text string, choices ...replyChoice) {
	c.streamFilter.finish()
	if len(choices) == 0 && strings.Contains(text, "[[") {
		text, choices = extractChoices(text)
		text = markdownReply(text)
	} else {
		text = strings.TrimSpace(text)
	}
	if c.streamEntryID == 0 {
		if text != "" || len(choices) > 0 {
			c.appendKit(text)
			if len(choices) > 0 {
				i := len(c.entries) - 1
				c.entries[i].choices = choices
				c.transcript.update(i)
			}
		}
		return
	}
	i := c.streamIndex()
	if i >= 0 && (c.entries[i].text != text || len(choices) > 0) {
		c.entries[i].choices = choices
		c.entries[i].text = text
		c.transcript.update(i)
	}
	c.streamEntryID = 0
	c.streamText.Reset()
}

// UI thread only. Each tool boundary closes a distinct assistant bubble.
type replyReveal struct {
	snapshot            bool
	animated, cancelled bool
	segments            [][]rune
	pending             []rune
	last                time.Time
	credit              float64
}

func (q *replyReveal) enqueue(s string) { q.pending = append(q.pending, []rune(s)...) }
func (q *replyReveal) remaining() int {
	n := len(q.pending)
	for _, s := range q.segments {
		n += len(s)
	}
	return n
}
func (q *replyReveal) budget(now time.Time) int {
	n := q.remaining()
	elapsed := now.Sub(q.last)
	if q.last.IsZero() {
		elapsed = 20 * time.Millisecond
	}
	q.last = now
	if !q.animated || n == 0 {
		q.credit = 0
		return n
	}
	q.credit += min(.08, max(0., elapsed.Seconds())) * max(95., float64(n)*1.6)
	count := min(n, int(q.credit))
	q.credit -= float64(count)
	if count == n {
		q.credit = 0
	}
	return count
}

func (c *chatWindow) tickReveal(now time.Time) {
	q := &c.reveal
	budget := q.budget(now)
	for len(q.segments) > 0 {
		s := q.segments[0]
		n := min(budget, len(s))
		c.appendStream(string(s[:n]))
		budget -= n
		if n < len(s) {
			q.segments[0] = s[n:]
			return
		}
		c.finishStream(c.streamRemainder())
		q.segments = q.segments[1:]
	}
	n := min(budget, len(q.pending))
	c.appendStream(string(q.pending[:n]))
	q.pending = q.pending[n:]
}

// UI thread only. reqSeq is the turn generation. Progress events must not
// commit a temporary fact or a phrase as a separate assistant entry.
func (c *chatWindow) replacePreview(seq uint64, text string) {
	if seq != c.reqSeq || !c.busy || c.reveal.cancelled || text == "" {
		return
	}
	c.stopThinking()
	c.beginStream()
	c.reveal.snapshot = true
	c.streamText.Reset()
	c.streamText.WriteString(text)
	if i := c.streamIndex(); i >= 0 {
		c.entries[i].text = text
		c.transcript.update(i)
	}
}

func (c *chatWindow) streamIndex() int {
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].id == c.streamEntryID {
			return i
		}
	}
	return -1
}
