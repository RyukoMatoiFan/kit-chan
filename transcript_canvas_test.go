//go:build windows

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

func TestTranscriptCanvas(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	v := c.transcript
	h := v.hwnd
	defer func() {
		procDestroyWindow.Call(c.hwnd)
		if v.surface.dc != 0 || v.surface.bmp != 0 || v.hwnd != 0 {
			t.Error("canvas resources retained")
		}
	}()
	c.entries = nil
	c.history = []chatMessage{{Role: "user", Content: "hello"}}
	c.appendYou("Я🐈\n" + strings.Repeat("длинная строка ", 150))
	c.appendKit("Фото")
	turn := &undoTurn{TurnID: "internal", Txs: []undoManifest{{Ops: []undoOpRecord{{Kind: opCreateDir, DstPath: "C:" + "\\test\\Фото"}}}}}
	c.activeTurn = turn
	c.bindReply(turn)
	c.fitWindow()
	if c.rectActionBar.h() != c.px(32) || getWindowLongPtr(c.hUndoBtn, gwlStyle)&wsVisible != 0 {
		t.Fatal("duplicate undo row")
	}
	body := getWindowText(h)
	if !strings.Contains(body, "Я🐈\r\n") || !strings.Contains(body, "«Фото»") || strings.Contains(body, "internal") {
		t.Fatal("incorrect accessible text")
	}
	units := utf16.Encode([]rune(body))
	if n := sendMsg(h, wmGetTextLength, 0, 0); int(n) != len(units) {
		t.Fatal(n)
	}
	for size := 0; size <= strings.Index(string(utf16.Decode(units)), "🐈")+4; size++ {
		buf := make([]uint16, size+1)
		buf[size] = 123
		n := sendMsg(h, wmGetText, uintptr(size), uintptr(unsafe.Pointer(&buf[0])))
		want := max(0, size-1)
		if want > 0 && utf16.IsSurrogate(rune(units[want-1])) && units[want-1] < 0xdc00 {
			want--
		}
		if int(n) != want || buf[size] != 123 || size > 0 && buf[n] != 0 || string(utf16.Decode(buf[:n])) != string(utf16.Decode(units[:want])) {
			t.Fatal("truncated text", size, n)
		}
	}
	check := func(bottom bool) {
		t.Helper()
		height := getClientRect(h).h()
		limit := v.layout.contentH - height
		pos := int32(0)
		if bottom {
			pos = limit
		}
		if limit <= 0 || bottom != v.followTail {
			t.Fatal(limit, v.followTail)
		}
		for i, want := range []int32{pos, v.layout.contentH, height, limit, limit - pos} {
			if got := sendMsg(h, wmTranscriptScrollInfo, uintptr(i+1), 0); got != uintptr(want) {
				t.Fatalf("scalar %d: %d want %d", i+1, got, want)
			}
		}
	}
	if sendMsg(h, wmTranscriptScrollInfo, 0, 0x1234) != 0 || sendMsg(h, wmTranscriptScrollInfo, 2, 1) != 0 || sendMsg(h, wmTranscriptScrollInfo, 6, 0) != 0 {
		t.Fatal("invalid scroll query")
	}
	check(true)
	sendMsg(h, wmVScroll, 6, 0)
	check(false)
	thumb := v.thumbRect(&v.layout)
	pack := func(x, y int32) uintptr { return uintptr(x) | uintptr(y)<<16 }
	sendMsg(h, wmLButtonDown, 0, pack(thumb.Left, thumb.Top+1))
	sendMsg(h, wmMouseMove, 0, pack(thumb.Left, v.viewportH-thumb.h()+1))
	sendMsg(h, wmLButtonUp, 0, pack(thumb.Left, v.viewportH-thumb.h()+1))
	check(true)
	sendMsg(h, wmVScroll, 6, 0)
	old := &v.layout.lines[0].charX[0]
	c.appendStream("one")
	c.appendStream(" two")
	c.finishStream("one two")
	if old != &v.layout.lines[0].charX[0] {
		t.Fatal("rebuilt previous messages")
	}
	check(false)
	sendMsg(h, wmVScroll, 7, 0)
	for _, dpi := range []int32{96, 120, 144} {
		c.dpi = dpi
		c.rebuildFonts()
		c.renderTranscript()
		c.fitWindow()
		check(true)
		checkTranscriptBounds(t, &v.layout)
		r := childRect(c.hwnd, h)
		moveWindowIfChanged(c.hwnd, h, r.Left, r.Top, r.w(), r.h()/2)
		check(true)
		c.fitWindow()
		check(true)
		sendMsg(h, wmPaint, 0, 0)
		bmp := v.surface.bmp
		sendMsg(h, wmPaint, 0, 0)
		if bmp == 0 || bmp != v.surface.bmp {
			t.Fatal("DIB cache")
		}
	}
	var copied string
	v.copyText = func(_ uintptr, s string) bool { copied = s; return true }
	sendMsg(h, emSetSel, 1, 3)
	sendMsg(h, wmCopy, 0, 0)
	if copied != "🐈" || v.offsetPos(2) != (textPos{0, 1}) || v.offsetPos(len(utf16.Encode([]rune(c.entries[0].text)))+3) != (textPos{1, 1}) {
		t.Fatal("UTF-16 selection", copied)
	}
	sendMsg(h, emSetSel, ^uintptr(0), ^uintptr(0))
	if v.anchor != v.caret || v.caret != (textPos{0, 2}) {
		t.Fatal("selection did not collapse at caret")
	}
	// SetKeyboardState affects only this thread's message queue.
	var keys [256]byte
	get, set := user32.NewProc("GetKeyboardState"), user32.NewProc("SetKeyboardState")
	if ok, _, _ := get.Call(uintptr(unsafe.Pointer(&keys[0]))); ok == 0 {
		t.Fatal("keyboard state")
	}
	// Do not inherit modifiers from an earlier native window on this thread.
	var down [256]byte
	down[vkControl], down[0xa2] = 128, 128 // VK_CONTROL and VK_LCONTROL
	// Verify the queue accepted the synthetic modifiers before dispatch.
	var ctrl, alt int16
	for attempt := 0; attempt < 3; attempt++ {
		if ok, _, _ := set.Call(uintptr(unsafe.Pointer(&down[0]))); ok == 0 {
			t.Fatal("SetKeyboardState")
		}
		ctrl, alt = getKeyState(vkControl), getKeyState(vkMenu)
		if ctrl < 0 && alt >= 0 {
			break
		}
	}
	if ctrl >= 0 || alt < 0 {
		set.Call(uintptr(unsafe.Pointer(&keys[0])))
		t.Fatalf("modifier setup ctrl=%d alt=%d", ctrl, alt)
	}
	sendMsg(h, wmKeyDown, 'A', 0)
	set.Call(uintptr(unsafe.Pointer(&keys[0])))
	sendMsg(h, wmCopy, 0, 0)
	if copied != crlf(c.entries[0].text)+"\r\nФото\r\none two" {
		t.Fatalf("copy selection ctrl=%d alt=%d range=%v-%v entries=%d size=%d end=%q", ctrl, alt, v.anchor, v.caret, len(c.entries), len(copied), copied[max(0, len(copied)-46):])
	}
	click := func(r rect, msg uint32) {
		x, y := (r.Left+r.Right)/2, (r.Top+r.Bottom)/2-v.scrollY
		if y < 0 || y >= v.viewportH {
			t.Fatal("click outside viewport", y)
		}
		lp := uintptr(x) | uintptr(y)<<16
		sendMsg(h, msg, 0, lp)
		sendMsg(h, wmLButtonUp, 0, lp)
	}
	line := v.layout.lines[len(v.layout.lines)-1]
	click(line.rect, wmLButtonDblClk)
	if v.anchor == v.caret {
		t.Fatal("double click")
	}
	click(line.rect, wmLButtonDown)
	sendMsg(h, wmCopy, 0, 0)
	if copied != "one two" {
		t.Fatal(copied)
	}
	var got *undoTurn
	v.onUndoTurn = func(u *undoTurn) { got = u }
	click(v.layout.bubbles[1].undoRect, wmLButtonDown)
	if got != turn {
		t.Fatal("undo callback")
	}
	c.entries[1].turnReverted = true
	v.update(1)
	if v.layout.bubbles[1].undoRect != (rect{}) || !strings.Contains(getWindowText(h), T("undo.reverted")) {
		t.Fatal("reverted receipt")
	}
	v.anchor, v.caret = textPos{1, 1}, textPos{2, 1}
	font := c.font
	c.font = 0
	c.entries = c.entries[:1]
	v.update(3)
	if len(v.layout.bubbles) != 1 || v.flat != nil || v.anchor != (textPos{}) || v.caret != (textPos{}) {
		t.Fatal("stale layout or selection after shrink")
	}
	c.entries = nil
	v.update(1)
	c.font = font
	sendMsg(h, wmPaint, 0, 0)
	if len(v.layout.lines) != 0 || len(v.layout.bubbles) != 0 {
		t.Fatal("empty transcript retained layout")
	}
}

func TestTranscriptInlineRestore(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	engine, dir, _ := newLedger(t)
	target := filepath.Join(dir, "Фото")
	engine.step = undoStep{"session", "inline", 1}
	commitOps(t, engine, []undoOpSpec{{Kind: opCreateDir, DstPath: target}})
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.runner = newFSAgentRunner(nil, engine)
	c.sessionID = "session"
	c.entries = []entry{{kind: eYou, text: "папка", at: testNow}, {kind: eKit, text: "готово", at: testNow}}
	c.renderTranscript()
	c.syncUndo()
	testPumpUntil(t, func() bool { return c.activeTurn != nil })
	v := c.transcript
	r := v.layout.bubbles[1].undoRect
	if r.w() == 0 || c.entries[1].turn == nil {
		t.Fatal("missing history receipt")
	}
	c.sessionsOpen = true
	c.sessions = []chatSession{{}}
	c.panelCommand(idPanelRow)
	if c.reading {
		t.Fatal("reopening session should enter live chat directly")
	}
	c.reading = true
	c.renderTranscript()
	c.restore(c.activeTurn)
	if b := v.layout.bubbles[1]; !c.reading || c.busy || b.undoRect != (rect{}) || b.divider == 0 || len(b.labels) == 0 {
		t.Fatal("read-only receipt or undo guard")
	}
	c.panelCommand(idReturn)
	r = v.layout.bubbles[1].undoRect
	if r.w() == 0 {
		t.Fatal("missing undo after continue")
	}
	lp := uintptr(r.Left+2) | uintptr(r.Top+2-v.scrollY)<<16
	sendMsg(v.hwnd, wmLButtonDown, 0, lp)
	sendMsg(v.hwnd, wmLButtonUp, 0, lp)
	testPumpUntil(t, func() bool { return !c.busy })
	if _, err := os.Stat(target); !os.IsNotExist(err) || !c.entries[1].turnReverted || v.layout.bubbles[1].undoRect.w() != 0 {
		t.Fatal("inline undo failed", err, c.notice)
	}
}

func TestTranscriptHistoryBinding(t *testing.T) {
	turn := &undoTurn{TurnID: "second", CreatedAt: testNow}
	c := &chatWindow{activeTurn: turn, entries: []entry{
		{kind: eKit, at: testNow},
		{kind: eYou, at: testNow},
		{kind: eKit, at: testNow},
	}}
	c.bindHistoryTurn(turn)
	if !c.detachedUndo() {
		t.Fatal("bound undated history")
	}
	c.entries[0].hasDate = true
	c.bindHistoryTurn(turn)
	if !c.detachedUndo() {
		t.Fatal("bound shared timestamp")
	}
	c.entries[0].at = testNow.Add(-1)
	c.bindHistoryTurn(turn)
	if !c.detachedUndo() {
		t.Fatal("bound undated last response")
	}
	c.entries[2].hasDate = true
	c.bindHistoryTurn(turn)
	if c.entries[2].turn != turn {
		t.Fatal("missed dated response")
	}
}

func TestTranscriptOtherSessionUndo(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	other := hs.startNewSession()
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "other"}}))
	active := hs.startNewSession()
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "active"}}))
	engine, dir, _ := newLedger(t)
	engine.step = undoStep{other, "other-turn", 1}
	commitOps(t, engine, []undoOpSpec{{Kind: opCreateDir, DstPath: filepath.Join(dir, "other")}})
	turn, err := engine.LatestUndoableTurn(other)
	mustOK(t, err)
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.attachHistoryStore(hs)
	c.runner = newFSAgentRunner(nil, engine)
	c.restore(turn)
	testPumpUntil(t, func() bool { return !c.busy })
	if c.notice != "undo.done" || c.sessionID != active || hs.current().ID != active || len(hs.load()) != 1 || len(c.history) != 1 || len(c.modelHistory) != 1 || len(c.entries) != 1 || c.entries[0].text != "active" {
		t.Fatal("undo changed active session", c.notice)
	}
	msgs := hs.switchSession(other)
	if len(msgs) != 2 || msgs[1].Role != "assistant" || msgs[1].Content != T("undo.done")+" · "+turnDescription(turn) {
		t.Fatal("missing undo marker in original session")
	}
}

func TestChatReturnMessages(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	// SendMessage does not enqueue matching physical modifier transitions.
	// Win32 can resync the queue after SetKeyboardState, even during dispatch.
	// Supply only the modifier state locally and keep the native message path.
	var keys [256]int16
	c.keyState = func(vk int32) int16 { return keys[vk] }
	for _, tc := range []struct {
		h       uintptr
		text    string
		busy    bool
		command uintptr
	}{
		{c.hInput, "", false, idSendBtn},
		{c.hInput, "draft", false, idSendBtn},
		{c.hInput, "busy", true, 0},
		{c.hKeyEdit, "", false, idKeySave},
	} {
		c.busy = tc.busy
		setWindowText(tc.h, tc.text)
		sendMsg(tc.h, wmKeyDown, vkReturn, 0)
		if c.eatReturnHwnd != tc.h {
			t.Fatal("unpaired Enter", tc, c.keyState(vkShift), c.keyState(vkControl), c.imeComp[tc.h], imeComposing(tc.h))
		}
		sendMsg(tc.h, wmChar, vkReturn, 0)
		if c.eatReturnHwnd != 0 || getWindowText(tc.h) != tc.text {
			t.Fatal("leaked Return", tc)
		}
		var msg wmsg
		ok, _, _ := user32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&msg)), c.hwnd, wmCommand, wmCommand, 1)
		if (ok != 0) != (tc.command != 0) || msg.WParam != tc.command {
			t.Fatal("wrong Enter command", tc, msg)
		}
	}
	for _, mod := range []int{vkShift, vkControl} {
		setWindowText(c.hInput, "")
		keys[mod] = -32768
		c.eatReturnHwnd = c.hInput
		sendMsg(c.hInput, wmKeyDown, vkReturn, 0)
		keys[mod] = 0
		if c.eatReturnHwnd != 0 {
			t.Fatal("modified Enter intercepted", mod)
		}
		sendMsg(c.hInput, wmChar, vkReturn, 0)
		if getWindowText(c.hInput) != "\r\n" {
			t.Fatalf("no newline with modifier %d", mod)
		}
	}
}

func TestChatMenuUndoAndFocus(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	art, err := loadArtwork()
	mustOK(t, err)
	m, err := newMascot(art)
	mustOK(t, err)
	defer unregisterTestClass(t, mascotClass)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(m.hwnd)
	c, err := newChatWindow(m, &keyStore{}, nil)
	mustOK(t, err)
	m.chat = c
	m.hideFor10Min()
	sendMsg(m.hwnd, wmCommand, idMenuUndo, 0)
	m.openChat()
	if m.hidden10m || !isWindowVisible(m.hwnd) || !c.undoHistoryOpen || getFocus() != c.hReturn {
		t.Fatal("hidden undo menu or wrong panel focus")
	}
	c.panelCommand(idReturn)
	c.resetConversation()
	if c.keyOpen || getFocus() != c.hInput {
		t.Fatal("reset lost local composer focus")
	}
	c.openKeyPanel(false)
	c.composerLines = inputMaxLines
	c.onWelcomeClick(welcomeStarterFiles)
	if getFocus() != c.hKeyEdit || c.composerLines != c.measureComposerLines() || getWindowText(c.hInput) != T("start.find") {
		t.Fatal("key panel focus or draft height")
	}
	c.closeKeyPanel()
	c.panelCommand(idSessions)
	c.panelCommand(idReturn)
	if getFocus() != c.hInput {
		t.Fatal("composer focus")
	}
}

func TestReplyRevealPacing(t *testing.T) {
	now := time.Unix(1, 0)
	c := chatWindow{reveal: replyReveal{animated: true}}
	raw := strings.Repeat("я🐈", 30)
	c.reveal.enqueue(raw + "[[CHOICE:yes]]")
	for i := 0; i < 20; i++ {
		c.tickReveal(now)
		now = now.Add(20 * time.Millisecond)
		if !utf8.ValidString(c.streamText.String()) {
			t.Fatal("split rune")
		}
	}
	if n := utf8.RuneCountInString(c.streamText.String()); n < 37 || n > 39 {
		t.Fatal(n)
	}
	c.reveal.animated = false
	c.tickReveal(now)
	if c.streamText.String() != raw {
		t.Fatal("choice leaked")
	}
	q := replyReveal{animated: true, pending: make([]rune, 10000)}
	if n := q.budget(now); n < 100 || n > 500 {
		t.Fatal(n)
	}
}

func TestReplyAnchorAndSpeech(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.appendYou(strings.Repeat("before ", 200))
	c.reveal.animated = true
	c.appendStream(strings.Repeat("answer ", 500))
	v := c.transcript
	b := v.layout.bubbles[c.latestKit()]
	for i := 0; i < 50 && v.advanceAnchor(); i++ {
	}
	if v.anchorEntryID != c.streamEntryID || v.scrollY != b.rect.Top-v.layout.px(8) || v.distToBottom() <= v.layout.px(10) {
		t.Fatal(v.scrollY, b.rect)
	}
	c.appendStream("more")
	if v.advanceAnchor() {
		t.Fatal("anchor moved")
	}
	c.panelCommand(idLatest)
	if v.anchorEntryID != 0 || !v.followTail || v.distToBottom() != 0 {
		t.Fatal("manual jump lost")
	}
	r := v.layout.bubbles[c.latestKit()].speechRect
	x, y := r.Left+2, r.Top-v.scrollY+2
	v.hover(x, y)
	if v.hotSpeech != c.latestKit() || v.speechAt(x, y) != v.hotSpeech || v.onBar(x) {
		t.Fatal("speaker hit")
	}
	v.down(x, y, false)
	if v.pressedSpeech != c.streamEntryID {
		t.Fatal("speaker press")
	}
	sendMsg(v.hwnd, wmLButtonUp, 0, 0)
	v.hover(-1, -1)
	if v.hotSpeech != -1 || v.pressedSpeech != 0 {
		t.Fatal("stale hover")
	}
	v.scroll(10)
	c.appendStream(strings.Repeat("extra", 200))
	if v.scrollY != 10 || v.anchorEntryID != 0 {
		t.Fatal("scroll fought user")
	}
}

func TestGuardedFinalRevealAndCancel(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.busy = true
	c.reveal.animated = true
	c.reqSeq = 2
	c.onResult(apiResult{seq: 1, reply: "stale"})
	if !c.busy || c.latestKit() >= 0 {
		t.Fatal("stale result")
	}
	prefix := strings.Repeat("я", 240)
	c.appendStream(prefix[:10])
	result := apiResult{seq: 2, reply: prefix + " Проверка " + testCard + " 🐈[[CHOICE:Next]]"}
	c.onResult(result)
	i := c.latestKit()
	if i < 0 || c.busy || c.entries[i].text != prefix+" Проверка [redacted] 🐈" || len(c.entries[i].choices) != 1 || c.streamEntryID != 0 {
		t.Fatal("guarded final must be complete before any timer tick")
	}
	n := len(c.history)
	c.onResult(result)
	c.tickReveal(time.Unix(1, 0))
	if len(c.history) != n || c.latestKit() != i {
		t.Fatal("duplicate final")
	}
	c.busy = true
	c.reveal.animated = true
	c.reveal.enqueue("old text")
	c.reqSeq++
	c.transcript.resetFollow()
	c.onResult(apiResult{seq: c.reqSeq, reply: strings.Repeat("answer ", 500)})
	i = c.latestKit()
	if c.busy || i < 0 || c.transcript.anchorEntryID != c.entries[i].id || !strings.HasPrefix(c.entries[i].text, "answer ") {
		t.Fatal("buffered answer lost its anchor")
	}
	c.busy = true
	c.reveal.animated = true
	c.reveal.enqueue("old text")
	c.reqSeq++
	c.cancelSend()
	c.streamBuf.WriteString("late delta")
	c.flushStream()
	if c.reveal.remaining() != 0 || c.streamEntryID != 0 || c.latestKit() != i {
		t.Fatal("cancel leaked queued text")
	}
	c.onResult(apiResult{seq: c.reqSeq, reply: "late final"})
	if c.busy || c.latestKit() != i {
		t.Fatal("cancel leaked final")
	}
}

func TestTranscriptMarkdownCopy(t *testing.T) {
	c := hiddenChat(t)
	c.entries = nil
	c.history = []chatMessage{{Role: "user", Content: "hello"}}
	c.appendStream("**Привет")
	reply, _, _ := (apiResult{reply: "**Привет** 🎄\n```cmd\nchkdsk C:\n```\n> совет"}).displayReply()
	c.finishStream(reply)
	c.fitWindow()
	v := c.transcript
	h := v.hwnd
	var copied string
	v.copyText = func(_ uintptr, s string) bool { copied = s; return true }
	const want = "Привет 🎄\r\nchkdsk C:\r\nсовет"
	if !strings.Contains(getWindowText(h), want) {
		t.Fatal(getWindowText(h))
	}
	sendMsg(h, emSetSel, 0, ^uintptr(0))
	sendMsg(h, wmCopy, 0, 0)
	if copied != want {
		t.Fatal(copied)
	}
	checkTranscriptBounds(t, &v.layout)
	line := v.layout.lines[0]
	if len(line.runs) < 2 || line.runs[0].style != boldStyle {
		t.Fatal("lost formatting on stream completion")
	}
	start := uintptr(line.rect.Left) | uintptr(line.rect.Top-v.scrollY+1)<<16
	end := uintptr(line.rect.Right) | uintptr(line.rect.Top-v.scrollY+1)<<16
	sendMsg(h, wmLButtonDown, 0, start)
	sendMsg(h, wmMouseMove, 0, end)
	sendMsg(h, wmLButtonUp, 0, end)
	sendMsg(h, wmCopy, 0, 0)
	if copied != "Привет 🎄" {
		t.Fatal(copied)
	}
	lp := topicPoint(line.rect) - uintptr(v.scrollY)<<16
	sendMsg(h, wmLButtonDblClk, 0, lp)
	sendMsg(h, wmCopy, 0, 0)
	if copied != "Привет" {
		t.Fatal(copied)
	}
	sendMsg(h, wmLButtonDown, 0, lp)
	sendMsg(h, wmCopy, 0, 0)
	if copied != "Привет 🎄" {
		t.Fatal(copied)
	}
	r := v.layout.bubbles[0].cards[0].copyBtnRect
	lp = topicPoint(r) - uintptr(v.scrollY)<<16
	sendMsg(h, wmMouseMove, 0, lp)
	sendMsg(h, wmLButtonDown, 0, lp)
	if v.hotCode == nil || v.pressedCode != v.hotCode {
		t.Fatal("missing feedback")
	}
	sendMsg(h, wmLButtonUp, 0, lp)
	if copied != "chkdsk C:" || v.pressedCode != nil {
		t.Fatal(copied)
	}
}
