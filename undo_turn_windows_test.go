//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTurnRestore(t *testing.T) {
	for _, mode := range []string{"normal", "crash", "conflict", "tamper"} {
		t.Run(mode, func(t *testing.T) {
			e, d, ops := newLedger(t)
			path := func(n string) string { return filepath.Join(d, n) }
			var moves []undoOpSpec
			for i := 0; i < 4; i++ {
				name := fmt.Sprintf("%d.txt", i)
				putFile(t, path(name), name)
				moves = append(moves, undoOpSpec{Kind: opMoveRename, SrcPath: path(name), DstPath: path(fmt.Sprintf("dir%d/%s", i%2, name))})
			}
			before := tree(t, d)
			var ids []string
			for i, b := range [][]undoOpSpec{{{Kind: opCreateDir, DstPath: path("dir0")}}, {{Kind: opCreateDir, DstPath: path("dir1")}}, moves, ops[:1]} {
				e.step = undoStep{"session", "turn", i + 1}
				ids = append(ids, commitOps(t, e, b))
			}
			turn, err := e.LatestUndoableTurn("session")
			mustOK(t, err)
			if turn == nil || turn.FileCount != 5 || turn.DirCount != 2 || len(turn.Txs) != 4 {
				t.Fatal("incomplete group")
			}
			if other, err := e.LatestUndoableTurn("other"); err != nil || other != nil {
				t.Fatal("wrong session")
			}
			if mode == "normal" {
				e.step = undoStep{"other", "turn", 5}
				_, err = e.ExecuteBatch([]undoOpSpec{{Kind: opCreateDir, DstPath: path("other")}})
				wantError(t, err, errManifestTampered)
			}
			if mode == "tamper" {
				putFile(t, manifestPath(e, ids[0]), "{}")
				snapshot := tree(t, d)
				_, err = e.RestoreTurn("turn")
				wantError(t, err, errManifestTampered)
				assertTree(t, d, snapshot)
				return
			}
			if mode == "conflict" {
				putFile(t, path("dir0/user.txt"), "mine")
				before["dir0"] = "dir"
				before[filepath.Join("dir0", "user.txt")] = "file:mine"
			}
			if mode == "crash" {
				e.Hooks.CrashAfter = func(stage string, i int) error {
					if stage == "turn_reverted" && i == 1 {
						return crashSignal
					}
					return nil
				}
			}
			r, err := e.RestoreTurn("turn")
			if mode == "crash" {
				wantError(t, err, crashSignal)
				fresh := &undoEngine{Policy: e.Policy}
				snapshot := tree(t, e.Policy.UndoRoot)
				mustOK(t, fresh.PruneRetention())
				assertTree(t, e.Policy.UndoRoot, snapshot)
				mustOK(t, fresh.RecoverIncomplete())
				mustOK(t, fresh.RecoverIncomplete())
			} else {
				mustOK(t, err)
				if len(r.Txs) != 4 || r.Txs[0].TxID != ids[3] || r.Txs[3].TxID != ids[0] || (len(r.Conflicts) == 1) != (mode == "conflict") {
					t.Fatal(r)
				}
			}
			assertTree(t, d, before)
			if turn, err := e.LatestUndoableTurn("session"); turn != nil || err != nil {
				t.Fatal("turn still active", err)
			}
		})
	}
}
func TestTurnRetention(t *testing.T) {
	e, d, _ := newLedger(t)
	var ids []string
	for i := 0; i < 7; i++ {
		now := testNow.Add(time.Duration(i) * time.Hour)
		e.Hooks.Clock = func() time.Time { return now }
		e.step = undoStep{"session", fmt.Sprint(i / 2), i + 1}
		ids = append(ids, commitOps(t, e, []undoOpSpec{{Kind: opCreateDir, DstPath: filepath.Join(d, fmt.Sprint(i))}}))
	}
	stage := e.dir(".prune-" + ids[0])
	mustOK(t, os.Mkdir(stage, 0700))
	mustOK(t, os.Rename(e.dir(ids[0]), filepath.Join(stage, ids[0])))
	turns, err := e.ListUndoableTurns("session", 0)
	mustOK(t, err)
	if len(turns) != 4 || len(turns[3].Txs) != 2 {
		t.Fatal("partial retention group")
	}
	_, err = e.Restore(ids[0])
	mustOK(t, err)
	e.Hooks.Clock = func() time.Time { return testNow.AddDate(1, 0, 0) }
	mustOK(t, e.PruneRetention())
	for _, id := range ids {
		_, err := os.Stat(manifestPath(e, id))
		mustOK(t, err)
	}
	for _, id := range []string{"four", "five"} {
		e.step = undoStep{"session", id, 1}
		commitOps(t, e, []undoOpSpec{{Kind: opCreateDir, DstPath: filepath.Join(d, id)}})
	}
	mustOK(t, e.PruneRetention())
	for i, id := range ids {
		_, err := os.Stat(manifestPath(e, id))
		if (i < 2) != os.IsNotExist(err) {
			t.Fatal(i, err)
		}
	}
}
func TestChatTurnStackAndStream(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	e, d, _ := newLedger(t)
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "first"}}))
	id := hs.current().ID
	for i, name := range []string{"one", "two"} {
		now := testNow.Add(time.Duration(i) * time.Hour)
		e.Hooks.Clock = func() time.Time { return now }
		e.step = undoStep{id, name, 1}
		commitOps(t, e, []undoOpSpec{{Kind: opCreateDir, DstPath: filepath.Join(d, name)}})
	}
	client, _ := localModel(t, func(int) (int, string) { return 200, okReply("answer") })
	ks := &keyStore{path: filepath.Join(t.TempDir(), "fixture.dat")}
	mustOK(t, ks.save("fixture-local-test"))
	c, err := newChatWindow(&mascot{}, ks, client)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	c.runner = newFSAgentRunner(client, e)
	c.attachHistoryStore(hs)
	wait := func(name string) {
		testPumpUntil(t, func() bool { return !c.busy && c.activeTurn != nil && c.activeTurn.TurnID == name })
	}
	wait("two")
	setWindowText(c.hInput, "Where?")
	c.doSend()
	if c.activeTurn == nil {
		t.Fatal("cleared undo on send")
	}
	wait("two")
	if c.lastKitReply() != "answer" {
		t.Fatal(c.lastKitReply())
	}
	c.notice = "undo.done"
	c.fitWindow()
	if getWindowLongPtr(c.hUndoBtn, gwlStyle)&wsVisible == 0 {
		t.Fatal("notice hid undo")
	}
	sendMsg(c.hwnd, wmCommand, idUndoBtn, 0)
	wait("one")
	c.attachHistoryStore(hs)
	wait("one")
	c.appendYou(strings.Repeat("before ", 400))
	c.busy = true
	sendMsg(c.hTranscript, 0x115, 6, 0)
	sendMsg(c.hTranscript, emSetSel, 1, 5)
	sel := c.selection()
	for _, chunk := range []string{"hello", " world"} {
		c.streamBuf.WriteString(chunk)
		c.flushStream()
		if c.selection() != sel || c.isTranscriptAtBottom() {
			t.Fatal("selection or scroll lost")
		}
	}
	if !strings.HasSuffix(getWindowText(c.hTranscript), "hello world") {
		t.Fatal("incremental text")
	}
	postStep(c, c.reqSeq, "list_folder")
	if !strings.Contains(getWindowText(c.hTranscript), "hello world") {
		t.Fatal("lost segment")
	}
}
func TestTranscriptNoRebuild(t *testing.T) {
	for _, file := range []string{"chat.go", "chat_panels_windows.go", "chat_turn_windows.go"} {
		raw, err := os.ReadFile(file)
		mustOK(t, err)
		if strings.Contains(string(raw), "fadeTop") || strings.Count(string(raw), `setWindowText(c.hTranscript, "")`) > map[string]int{"chat.go": 1}[file] {
			t.Fatal(file)
		}
		for _, part := range strings.Split(string(raw), "\nfunc ")[1:] {
			if strings.HasPrefix(part, "(c *chatWindow) flushStream(") || strings.HasPrefix(part, "postStep(") || strings.HasPrefix(part, "(c *chatWindow) appendStream(") {
				if strings.Contains(part, "renderTranscript") || strings.Contains(part, "setWindowText(c.hTranscript") {
					t.Fatal(file)
				}
			}
		}
	}
}

func TestAgentTurnJournalAndEvents(t *testing.T) {
	e, d, _ := newLedger(t)
	calls := make([]toolCall, 2)
	for i := range calls {
		args, err := json.Marshal(map[string]string{"path": filepath.Join(d, fmt.Sprintf("private%d", i))})
		mustOK(t, err)
		calls[i] = toolCall{ID: fmt.Sprint(i), Type: "function", Function: toolFunction{Name: "create_folder", Arguments: string(args)}}
	}
	payload, err := json.Marshal(chatMessage{Role: "assistant", ToolCalls: calls})
	mustOK(t, err)
	client, _ := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 200, `{"choices":[{"message":` + string(payload) + `}]}`
		}
		return 200, okReply("done")
	})
	var intents []undoManifest
	e.Hooks.CrashAfter = func(stage string, _ int) error {
		if stage != "intent" {
			return nil
		}
		entries, err := os.ReadDir(e.Policy.UndoRoot)
		if err != nil {
			return err
		}
		for _, d := range entries {
			if !txPattern.MatchString(d.Name()) {
				continue
			}
			m := readManifest(t, manifestPath(e, d.Name()))
			if m.State == txIntent {
				if _, err := os.Stat(m.Ops[0].DstPath); !os.IsNotExist(err) {
					t.Fatal("intent after mutation")
				}
				intents = append(intents, m)
			}
		}
		return nil
	}
	var events []stepEvent
	runner := newFSAgentRunner(client, e)
	out, err := runner.Run(context.Background(), agentRequest{APIKey: "fixture", SessionID: "session", UserText: "create", OnStepEvent: func(ev stepEvent) { events = append(events, ev) }})
	mustOK(t, err)
	if out.ConfirmationID == "" || len(intents) != 0 || len(events) != 0 {
		t.Fatal("mutation before approval")
	}
	out, err = runner.resolveConfirmation(context.Background(), out.ConfirmationID, "session", true)
	mustOK(t, err)
	// A second step in the same journal also needs a separate approval.
	mustOK(t, runner.pauseMutation(&out, calls[1], undoStep{"session", out.TurnID, 2}, 0, func(ev stepEvent) { events = append(events, ev) }))
	out, err = runner.resolveConfirmation(context.Background(), out.ConfirmationID, "session", true)
	mustOK(t, err)
	if out.TurnID == "" || len(out.TurnTxs) != 2 || out.LastTx != out.TurnTxs[1] || len(intents) != 2 || len(events) != 4 {
		t.Fatal("missing turn or event")
	}
	for i, m := range intents {
		if m.TurnID != out.TurnID || m.SessionID != "session" || m.StepIndex != i+1 {
			t.Fatal("intent metadata")
		}
		if events[i*2].Phase != "started" || events[i*2+1].Phase != "succeeded" || events[i*2+1].Count != 1 || events[i*2].Name != "" {
			t.Fatal("unsafe or inaccurate event")
		}
	}
	// The UI can have a snapshot from before the second commit.
	turn := &undoTurn{}
	turn.add(out.TurnTxs[0])
	mustOK(t, runner.RewindTurn(turn))
	if runner.epoch() != 1 {
		t.Fatal("epoch")
	}
	for i, call := range calls {
		if _, ok := runner.rewoundActions[actionKey(call)]; !ok {
			t.Fatal("action not blocked")
		}
		if _, err := os.Stat(intents[i].Ops[0].DstPath); !os.IsNotExist(err) {
			t.Fatal("missed late step")
		}
	}
}

func TestLegacySyncCreateUndo(t *testing.T) {
	e, d, ops := newLedger(t)
	id := commitOps(t, e, ops[3:4])
	e.Policy.SyncRoots = []string{d}
	mustOK(t, e.RecoverIncomplete())
	if e.health != StoreHealthReady {
		t.Fatal(e.health)
	}
	_, err := e.ExecuteBatch(ops[3:4])
	wantError(t, err, errSyncRootBlocked)
	_, err = e.Restore(id)
	mustOK(t, err)
	if _, err = os.Stat(ops[3].DstPath); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
func TestMultiStoreTurn(t *testing.T) {
	for _, mode := range []string{"ordered", "duplicate", "session"} {
		t.Run(mode, func(t *testing.T) {
			e, d, ops := newLedger(t)
			other := d + "-outside"
			primary, secondary := e.Policy.UndoRoot, filepath.Join(filepath.Dir(d), ".kitchan-undo-test")
			e.Policy.AllowedFolders = []string{other}
			e.Policy.volumeRoot = func(path string) string {
				if insidePath(path, other) {
					return secondary
				}
				return primary
			}
			e.step = undoStep{"s", "turn", 1}
			a := commitOps(t, e, ops[3:4])
			e.step.StepIndex = 2
			if mode == "duplicate" {
				e.step.StepIndex = 1
			}
			if mode == "session" {
				e.step.SessionID = "other"
			}
			file := filepath.Join(other, "note.txt")
			b := commitOps(t, e, []undoOpSpec{{Kind: opCreateFile, DstPath: file, NewContent: []byte("note")}})
			e.step = undoStep{"s", "turn", 3}
			last := commitOps(t, e, ops[4:])
			turns, err := e.ListUndoableTurns("", 0)
			mustOK(t, err)
			if mode == "ordered" && (len(turns) != 1 || len(turns[0].Txs) != 3) {
				t.Fatal(turns)
			}
			r, err := e.RestoreTurn("turn")
			if mode != "ordered" {
				wantError(t, err, errManifestTampered)
				for _, path := range []string{file, ops[3].DstPath, ops[4].DstPath} {
					_, err := os.Stat(path)
					mustOK(t, err)
				}
				return
			}
			mustOK(t, err)
			if r.Restored != 3 || len(r.Txs) != 3 || r.Txs[0].TxID != last || r.Txs[1].TxID != b || r.Txs[2].TxID != a {
				t.Fatal(r)
			}
		})
	}
}
