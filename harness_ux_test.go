//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHarnessGeometry(t *testing.T) {
	if got := [4]int{chatW, chatStartH, chatMinH, chatMaxH}; got != [4]int{468, 520, 456, 680} {
		t.Errorf("geometry %v want 468 x 456..520..680", got)
	}
	if inputMinLines != 1 || inputMaxLines != 5 {
		t.Errorf("input lines %d..%d want 1..5", inputMinLines, inputMaxLines)
	}
}

type historyDocument struct {
	Version  int           `json:"version"`
	Active   string        `json:"active_id"`
	Sessions []chatSession `json:"sessions"`
}

func historyDisk(t *testing.T, h *historyStore) historyDocument {
	t.Helper()
	b, err := os.ReadFile(h.path)
	mustOK(t, err)
	var doc historyDocument
	mustOK(t, json.Unmarshal(b, &doc))
	if doc.Version != historyFileVersion || doc.Active == "" {
		t.Fatal("missing current active session")
	}
	return doc
}

func TestHarnessHistoryMigration(t *testing.T) {
	h := historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	putFile(t, h.path, `{"messages":[{"role":"user","content":"один"},{"role":"assistant","content":"два"}]}`)
	msgs := h.load()
	if len(msgs) != 2 || msgs[0].Role != "user" || msgs[0].Content != "один" || msgs[1].Role != "assistant" || msgs[1].Content != "два" {
		t.Fatal("lost v1 messages")
	}
	mustOK(t, h.save(msgs))
	doc := historyDisk(t, &h)
	if len(doc.Sessions) != 1 || doc.Sessions[0].ID != doc.Active || !reflect.DeepEqual(doc.Sessions[0].Messages, msgs) {
		t.Fatal("bad migration")
	}
	mustOK(t, h.save(h.load()))
	again := historyDisk(t, &h)
	if again.Active != doc.Active || len(again.Sessions) != 1 {
		t.Fatal("migration repeated")
	}
}

func TestHarnessSessions(t *testing.T) {
	h := historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	putFile(t, h.path, `{"version":2,"active_id":"b","sessions":[{"id":"a","title":"old","messages":[{"role":"user","content":"old"}]},{"id":"b","messages":[{"role":"user","content":"current"}]}]}`)
	msgs := h.load()
	if len(msgs) != 1 || msgs[0].Content != "current" {
		t.Fatal("active session not selected")
	}
	msgs = append(msgs, chatMessage{Role: "assistant", Content: "reply"})
	mustOK(t, h.save(msgs))
	doc := historyDisk(t, &h)
	if len(doc.Sessions) != 2 || doc.Active != "b" {
		t.Fatal("sessions discarded")
	}
	byID := map[string]chatSession{}
	for _, s := range doc.Sessions {
		byID[s.ID] = s
	}
	if byID["a"].Title != "old" || !reflect.DeepEqual(byID["a"].Messages, []chatMessage{{Role: "user", Content: "old"}}) || !reflect.DeepEqual(byID["b"].Messages, msgs) {
		t.Fatal("cross-session overwrite")
	}
}

func TestHarnessSettings(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want int
	}{{"", 30}, {`,"undo_retention_days":-3`, 1}, {`,"undo_retention_days":45`, 45}, {`,"undo_retention_days":400`, 365}} {
		t.Run(fmt.Sprint(c.want), func(t *testing.T) {
			st := settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
			putFile(t, st.path, `{"allowed_folders":["C:\\Test","C:\\Данные"]`+c.raw+"}")
			s := st.load()
			for i := 0; i < 2; i++ {
				v := reflect.ValueOf(s)
				days := v.FieldByName("UndoRetentionDays")
				folders := v.FieldByName("AllowedFolders")
				if days.Kind() != reflect.Int || days.Int() != int64(c.want) {
					t.Error("wrong or missing UndoRetentionDays")
				}
				if !folders.IsValid() || !reflect.DeepEqual(folders.Interface(), []string{`C:\Test`, `C:\Данные`}) {
					t.Error("wrong or missing AllowedFolders")
				}
				if i == 0 {
					mustOK(t, st.save(s))
					s = st.load()
				}
			}
		})
	}
}

func TestHarnessSessionSwitchAndDates(t *testing.T) {
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	one := hs.startNewSession()
	msgs := make([]chatMessage, 42)
	for i := range msgs {
		msgs[i] = chatMessage{Role: "user", Content: fmt.Sprint(i)}
	}
	mustOK(t, hs.save(msgs))
	mustOK(t, hs.save(hs.load()))
	two := hs.startNewSession()
	if one == "" || two == one || len(hs.current().Messages) != 0 {
		t.Fatal("new session not empty")
	}
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "other"}}))
	if !reflect.DeepEqual(hs.switchSession(one), msgs) || len(hs.listSessions()) != 2 || len(hs.current().Dates) != 42 {
		t.Fatal("archive lost turns")
	}
	if hs.switchSession("missing") != nil || hs.current().ID != one {
		t.Fatal("unknown id changed active session")
	}
}

func TestHarnessSelectOlderUndo(t *testing.T) {
	e, d, ops := newLedger(t)
	a, err := e.ExecuteBatch(ops[:1])
	mustOK(t, err)
	b, err := e.ExecuteBatch(ops[1:2])
	mustOK(t, err)
	r := newFSAgentRunner(nil, e)
	r.lastTx = b
	mustOK(t, r.RewindOnUndo(toolCall{Function: toolFunction{Name: "undo", Arguments: a.TxID}}, a))
	after := tree(t, d)
	if after["q.txt"] != "file:original:q.txt\r\n" || after["e.txt"] != "file:edited\r\n" || r.epoch() != 1 || r.lastTx != b {
		t.Fatal("wrong undo target", after)
	}
}

func TestHarnessLocaleGeometry(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prev := i18n.Setting()
	defer i18n.SetLanguage(prev)
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	// The parent stays hidden. WS_VISIBLE on each child reflects the actual layout.
	visible := func(h uintptr) bool { return getWindowLongPtr(h, gwlStyle)&wsVisible != 0 }
	c.wa = func() rect { return rect{0, 0, 1440, 960} }
	c.appendYou("first")
	c.appendKit(strings.Repeat("text ", 480))
	c.appendYou("last")
	c.history = []chatMessage{{Role: "user", Content: "first"}}
	bounds := func(h uintptr) rect { return childRect(c.hwnd, h) }
	for _, dpi := range []int32{144, 120, 96} {
		c.dpi = dpi
		c.rebuildFonts()
		for _, code := range expectedBuiltinLocales {
			i18n.SetLanguage(code)
			c.applyLanguage()
			check := func(buttons ...uintptr) {
				t.Helper()
				c.fitWindow()
				cr := getClientRect(c.hwnd)
				capH := min(c.px(chatMaxH), c.wa().h()*72/100)
				startH := min(c.px(chatStartH), capH)
				if c.welcomeCanvasVisible() || c.keyOpen {
					startH = min(c.px(280), capH)
				}
				if cr.w() != c.px(chatW) || cr.h() < startH || cr.h() > capH {
					t.Fatalf("%s: wrong dimensions %v (want w=%d h=%d..%d)", code, cr, c.px(chatW), startH, capH)
				}
				var occupied []rect
				for _, h := range c.allChildren() {
					if !visible(h) {
						continue
					}
					r := childRect(c.hwnd, h)
					for _, o := range occupied {
						if r.Left < o.Right && o.Left < r.Right && r.Top < o.Bottom && o.Top < r.Bottom {
							t.Fatalf("%s dpi=%d overlap %q %v with %v", code, dpi, getWindowText(h), r, o)
						}
					}
					occupied = append(occupied, r)
					if r.Left < 0 || r.Top < 0 || r.Right > cr.Right || r.Bottom > cr.Bottom || r.h() <= 0 || r.w() <= 0 {
						t.Fatalf("%s: %q outside card %v", code, getWindowText(h), r)
					}
				}
				for _, h := range buttons {
					label := c.buttonText(h)
					w := c.measureTextW(c.fontSmall, label) + c.px(4)
					if c.btnKind[h] == btnToolIcon {
						w += c.px(34)
					}
					if !visible(h) || label == "" || w > childRect(c.hwnd, h).w() {
						t.Errorf("%s: clipped or hidden %q width %d in %v", code, label, w, childRect(c.hwnd, h))
					}
				}
			}
			c.scrollEnd()
			check(c.hNewChatBtn, c.hFileBtn, c.hScreenBtn, c.hCopyBtn)
			if r, mr := bounds(c.hClose), bounds(c.hMenuBtn); !visible(c.hClose) || !visible(c.hMenuBtn) || r.w() != c.px(32) || r.h() != c.px(32) || mr.w() != r.w() || mr.h() != r.h() || bounds(c.hNewChatBtn).h() != r.h() || visible(c.hSessionsBtn) {
				t.Fatal(code, "header", r, mr)
			}
			if c.btnKind[c.hMenuBtn] != btnGhost || c.btnKind[c.hClose] != btnGhost || c.btnKind[c.hNewChatBtn] != btnGhost {
				t.Fatal(code, "header buttons must use icon menu + chip buttons")
			}
			th := bounds(c.hTranscript).h()
			composer, bar := c.rectComposer.h(), bounds(c.hCopyBtn).h()
			gap := c.rectComposer.Top - bounds(c.hCopyBtn).Bottom
			if th < c.px(235) || gap < 0 || gap > c.px(10) || bounds(c.hCopyBtn).h() != c.px(32) || bounds(c.hCopyBtn).Top-bounds(c.hTranscript).Bottom != c.px(6) || c.rectComposer.h() < c.px(80) || c.rectComposer.h() > c.px(84) {
				t.Fatal(code, dpi, "geometry", th, gap, c.rectComposer, bounds(c.hCopyBtn))
			}
			c.pcHelpMode = true
			c.copyFlash = true
			c.applyLanguage()
			sendMsg(c.hTranscript, wmVScroll, 6, 0)
			check(c.hLatest, c.hCopyBtn)
			if bounds(c.hTranscript).h() != th || !visible(c.hDidntWorkBtn) || !visible(c.hCopyReportBtn) {
				t.Fatal(code, "unstable action bar")
			}
			c.activeTurn = &undoTurn{TurnID: "old"}
			check(c.hUndoBtn, c.hLatest, c.hCopyBtn)
			c.activeTurn = nil
			c.pcHelpMode = false
			sendMsg(c.hwnd, wmTimer, timerCopyReset, 0)
			c.busy = true
			c.progress = "Working"
			for _, id := range []uintptr{idSessions, idUndoHistory, idNewChatBtn} {
				sendMsg(c.hwnd, wmCommand, id, 0)
			}
			check(c.hLatest)
			if !visible(c.hProgress) || visible(c.hCopyBtn) || c.inPanel() || bounds(c.hTranscript).h() != th {
				t.Fatal("busy state")
			}
			c.startThinking(time.Now(), false)
			c.onThinkTimer(timerDelayedThink, c.delayAt)
			check(c.hWait, c.hStop, c.hProgress)
			c.stopThinking()
			c.busy = false
			c.progress = ""
			c.panelCommand(idLatest)
			check(c.hCopyBtn)
			if visible(c.hLatest) || bounds(c.hTranscript).h() != th {
				t.Fatal("jump changed height")
			}
			c.reading = true
			check(c.hReturn)
			full := bounds(c.hReturn).w()
			if full != c.px(436) || visible(c.hLatest) || c.btnKind[c.hReturn] != btnPrimary {
				t.Fatal("reading width", full)
			}
			if code == "ru" {
				t.Logf("dpi=%d transcript=%d composer=%d actions=%d gap=%d reading=%d", dpi, th, composer, bar, gap, full)
			}
			sendMsg(c.hTranscript, wmVScroll, 6, 0)
			sendMsg(c.hwnd, wmLatest, 0, 0)
			if !visible(c.hLatest) || bounds(c.hReturn).Right > bounds(c.hLatest).Left {
				t.Fatal("reading overlap")
			}
			check(c.hReturn, c.hLatest)
			c.panelCommand(idLatest)
			if bounds(c.hReturn).w() != full {
				t.Fatal("reading width not restored")
			}
			c.panelCommand(idSessions)
			c.sessions = []chatSession{{Title: T("chat.sessions"), UpdatedAt: time.Now()}}
			check(c.hRows[0], c.hReturn, c.hPanelNewChat)
			if !visible(c.hMenuBtn) || bounds(c.hMenuBtn).w() != c.px(32) {
				t.Fatal(code, "sessions menu icon")
			}
			if bounds(c.hReturn).Bottom > c.px(hHeadBar) || bounds(c.hPanelNewChat).w() != full || c.panelRowMeta[0].subtitle == "" {
				t.Fatal("sessions layout")
			}
			c.sessions = make([]chatSession, 6)
			check(c.hNext, c.hPanelNewChat)
			c.panelCommand(idNext)
			check(c.hPrev)
			c.panelCommand(idUndoHistory)
			check()
			if !visible(c.hPanelTitle) || getWindowText(c.hPanelTitle) != T("undo.empty") {
				t.Fatal("empty undo")
			}
			for _, k := range []undoOpKind{opQuarantine, opEditFile, opMoveRename, opCreateDir, opCreateFile} {
				path := "C:" + "\\Downloads\\kit-chan\\Фото"
				c.recentTurns = append(c.recentTurns, undoTurn{CreatedAt: time.Now(), Txs: []undoManifest{{Ops: []undoOpRecord{{Kind: k, SrcPath: path, DstPath: path}}}}})
			}
			check(c.hReturn)
			if !visible(c.hMenuBtn) || bounds(c.hMenuBtn).w() != c.px(32) {
				t.Fatal(code, "undo menu icon")
			}
			for i, h := range c.hRows {
				row := c.panelRowMeta[i]
				title, sub, badge := c.panelRowRects(getClientRect(h), row.badge)
				if !visible(h) || !strings.Contains(row.title, "Фото") || !strings.Contains(row.subtitle, "kit-chan") || !strings.Contains(getWindowText(h), row.title) || row.badge == "" || title.Right >= badge.Left || sub.Right >= badge.Left || title.h() < c.lineH || badge.w() < c.measureTextW(c.fontSmall, row.badge) {
					t.Fatal(code, dpi, row, title, sub, badge)
				}
			}
			if code == "ru" && (c.panelRowMeta[3].title != "Создала папку «Фото»" || !strings.HasPrefix(c.panelRowMeta[3].subtitle, "Загрузки\\kit-chan · ")) {
				t.Fatal(c.panelRowMeta[3])
			}
			c.panelCommand(idReturn)
			for _, k := range []undoOpKind{opQuarantine, opEditFile, opMoveRename, opCreateDir, opCreateFile} {
				c.receipt = &undoManifest{Ops: []undoOpRecord{{Kind: k}}}
				check(c.hActionBtn)
			}
			c.receipt = nil
			for _, key := range []string{"undo.done", "undo.conflict"} {
				c.notice = key
				check(c.hActionBtn)
			}
			c.notice = ""
			c.renderTranscript()
			sendMsg(c.hTranscript, 0x115, 6, 0)
			check(c.hLatest)
			if !strings.Contains(getWindowText(c.hTranscript), "first") || !strings.Contains(getWindowText(c.hTranscript), "last") {
				t.Fatal("lost transcript")
			}
			c.panelCommand(idLatest)
			if visible(c.hLatest) {
				t.Fatal("jump to latest failed")
			}
		}
		for n := 1; n <= 6; n++ {
			setWindowText(c.hInput, strings.Repeat("x\r\n", n-1)+"x")
			sendMsg(c.hwnd, wmCommand, idInputEdit|enChange<<16, 0)
			if c.composerLines != int32(min(n, 5)) {
				t.Fatal("line count", n, c.composerLines)
			}
		}
		setWindowText(c.hInput, "")
		c.fitWindow()
		if c.composerLines != 1 {
			t.Fatal("composer did not shrink")
		}
		sendMsg(c.hwnd, wmCommand, idKeyBtn, 0)
		if !c.keyOpen || c.composerHeight() < c.px(104) {
			t.Fatal("key panel")
		}
		c.closeKeyPanel()
	}
	c.resetConversation()
	if !c.welcomeCanvasVisible() || c.rectActionBar.h() != 0 || visible(c.hCopyBtn) || visible(c.hLatest) {
		t.Fatal("empty action bar")
	}
	c.wa = func() rect { return rect{0, 0, 760, 420} }
	c.fitWindow()
	if getWindowRect(c.hwnd).h() != 372 {
		t.Fatal("compact height")
	}
}

func TestHarnessChatSendAndUndo(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	e, d, _ := newLedger(t)
	target := filepath.Join(d, "created")
	args, err := json.Marshal(map[string]string{"path": target})
	mustOK(t, err)
	payload, err := json.Marshal(chatMessage{Role: "assistant", ToolCalls: []toolCall{{ID: "create", Type: "function", Function: toolFunction{Name: "create_folder", Arguments: string(args)}}}})
	mustOK(t, err)
	client, requests := localModel(t, func(i int) (int, string) {
		switch i {
		case 1:
			return 200, "{\"choices\":[{\"message\":" + string(payload) + "}]}"
		default:
			return 200, okReply("edited")
		}
	})
	ks := &keyStore{path: filepath.Join(t.TempDir(), "fixture.dat")}
	mustOK(t, ks.save("fixture-local-test"))
	c, err := newChatWindow(&mascot{}, ks, client)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.runner = newFSAgentRunner(client, e)
	c.attachHistoryStore(&historyStore{path: filepath.Join(t.TempDir(), "history.json")})
	setWindowText(c.hInput, "create")
	c.doSend()
	testPumpUntil(t, func() bool { return !c.busy })
	choices := c.entries[c.latestKit()].choices
	if len(choices) != 2 || c.receipt != nil {
		t.Fatal("missing confirmation")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("premature creation")
	}
	c.onChoiceClick(choices[0])
	testPumpUntil(t, func() bool { return !c.busy })
	receipt := c.lastKitReply()
	if c.receipt == nil || receipt != txDescription(c.receipt) || len(requests) != 1 {
		t.Fatalf("missing receipt, reply %q, requests %d", c.lastKitReply(), len(requests))
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal(err)
	}
	if len(decodeRequest(t, requests, false).Tools) == 0 || len(c.modelHistory) < 4 || c.modelHistory[len(c.modelHistory)-3].ToolCallID != "create" {
		t.Fatal("missing tool exchange")
	}
	c.restore(c.entries[c.latestKit()].turn)
	testPumpUntil(t, func() bool { return !c.busy })
	if _, err := os.Stat(target); !os.IsNotExist(err) || c.notice != "undo.done" || c.runner.epoch() != 1 || len(c.historyStore.load()) != 4 {
		t.Fatal("undo not recorded", err, c.notice)
	}
	orig := filepath.Join(d, "e.txt")
	mustOK(t, c.attachPath(orig))
	setWindowText(c.hInput, "edit")
	c.doSend()
	next := &attachment{name: "next.txt", text: "next"}
	c.pendingAttachments = []*attachment{next}
	testPumpUntil(t, func() bool { return !c.busy })
	if len(c.files()) != 1 || c.files()[0] != next || strings.Contains(c.history[len(c.history)-2].Content, "<<FILE") || strings.Contains(c.history[len(c.history)-2].Content, "original:e.txt") {
		t.Fatal("request ownership or history")
	}
	c.clearAttach()
	if c.lastKitReply() != "edited" || len(decodeRequest(t, requests, false).Tools) != 0 {
		t.Fatal("attachment reply did not render in chat or leaked tools", c.lastKitReply())
	}
	c.startNewChat()
	c.panelCommand(idSessions)
	for i, a := range c.sessions {
		if len(a.Messages) > 0 {
			c.panelCommand(idPanelRow + i)
			break
		}
	}
	if c.reading || len(c.history) != 6 || !strings.Contains(getWindowText(c.hTranscript), receipt) {
		t.Fatal("session did not reopen directly into live chat")
	}
}

func TestHarnessFolderPickerPolicy(t *testing.T) {
	p, d := fixture(t)
	mustOK(t, validateAllowedFolder(p, d+"-outside"))
	for _, path := range []string{filepath.VolumeName(d) + string(os.PathSeparator), os.Getenv("SystemRoot"), filepath.Join(d, ".ssh"), p.UndoRoot} {
		if validateAllowedFolder(p, path) == nil {
			t.Errorf("accepted restricted directory %s", path)
		}
	}
}

func TestHarnessPrivacyPause(t *testing.T) {
	client, requests := localModel(t, func(int) (int, string) { return 200, pairJSON })
	calls := 0
	r := agentRunner{Client: client, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
		calls++
		return chatMessage{}, errPrivacyBlocked
	}}
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "start"})
	mustOK(t, err)
	if calls != 1 || len(requests) != 1 || out.Reply != T("agent.private") || len(out.UpdatedHistory) != 5 {
		t.Fatal("agent continued after privacy block or lost tool responses")
	}
}

func TestDynamicUpwardGrowth(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	prev := i18n.Setting()
	defer i18n.SetLanguage(prev)
	i18n.SetLanguage("ru")

	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.attachHistoryStore(&historyStore{path: filepath.Join(t.TempDir(), "history.json")})
	c.dpi = 96
	c.rebuildFonts()
	c.wa = func() rect { return rect{0, 0, 1920, 1040} }

	// Anchor near the bottom-right so there is ample headroom to grow upward.
	procSetWindowPos.Call(c.hwnd, 0, 1200, 520, uintptr(c.px(chatW)), uintptr(c.px(chatStartH)), uintptr(swpNoZOrder|swpNoActivate))
	c.fitWindow()
	wr0 := getWindowRect(c.hwnd)
	if wr0.h() != c.welcome.bounds.Bottom+c.rowsBelow() {
		t.Fatalf("initial height = %d, want %d", wr0.h(), c.welcome.bounds.Bottom+c.rowsBelow())
	}

	// Long conversation grows strictly upward to chatMaxH while keeping Bottom anchored.
	c.appendYou("Подробно объясни, как настроить Wi-Fi и перенести фото с телефона.")
	c.appendKit(strings.Repeat("Открой настройки и проверь подключение к домашней сети. ", 60))
	c.renderTranscript()
	c.fitWindow()
	wr1 := getWindowRect(c.hwnd)
	wantCap := min(c.px(chatMaxH), c.wa().h()*72/100)
	if wr1.h() != wantCap {
		t.Fatalf("grown height = %d, want cap %d", wr1.h(), wantCap)
	}
	if wr1.Bottom != wr0.Bottom {
		t.Fatalf("bottom shifted during upward growth: got %d, want %d", wr1.Bottom, wr0.Bottom)
	}
	if wr1.Top >= wr0.Top {
		t.Fatalf("window did not grow upward: top %d >= initial %d", wr1.Top, wr0.Top)
	}

	// Must not shrink mid-chat when refitted.
	c.fitWindow()
	if wr2 := getWindowRect(c.hwnd); wr2.h() != wr1.h() {
		t.Fatalf("window shrank mid-chat: %d != %d", wr2.h(), wr1.h())
	}

	// Starting a new chat resets grownDIP and returns to the welcome height with Bottom anchored.
	c.startNewChat()
	wr3 := getWindowRect(c.hwnd)
	if c.grownDIP != 0 {
		t.Fatalf("grownDIP not reset on startNewChat: %d", c.grownDIP)
	}
	if wr3.h() != wr0.h() {
		t.Fatalf("height after startNewChat = %d, want %d", wr3.h(), wr0.h())
	}
	if wr3.Bottom != wr0.Bottom {
		t.Fatalf("bottom shifted on startNewChat: got %d, want %d", wr3.Bottom, wr0.Bottom)
	}

	// Smaller display caps growth at 72% of work-area height instead of 680 px.
	c.wa = func() rect { return rect{0, 0, 1280, 800} }
	procSetWindowPos.Call(c.hwnd, 0, 700, 300, uintptr(c.px(chatW)), uintptr(c.px(chatStartH)), uintptr(swpNoZOrder|swpNoActivate))
	c.appendKit(strings.Repeat("Очень длинный ответ для проверки 72% ограничения экрана. ", 60))
	c.renderTranscript()
	c.fitWindow()
	wrSmall := getWindowRect(c.hwnd)
	wantSmallCap := 800 * 72 / 100
	if wrSmall.h() != int32(wantSmallCap) {
		t.Fatalf("small-screen cap height = %d, want %d", wrSmall.h(), wantSmallCap)
	}
}
