//go:build windows

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEmptyLegacyHistory(t *testing.T) {
	for _, raw := range []string{"{}", `{"messages":null}`, `{"messages":[]}`} {
		hs := historyStore{path: filepath.Join(t.TempDir(), "history.json")}
		putFile(t, hs.path, raw)
		d, err := hs.read()
		mustOK(t, err)
		if d.Version != historyFileVersion || len(d.Sessions) != 1 || d.active() == nil || len(d.active().Messages) != 0 {
			t.Fatal(raw, d)
		}
		if historyDisk(t, &hs).Version != historyFileVersion || hs.startNewSession() != d.Active {
			t.Fatal("migration not durable")
		}
	}
}

func TestUndoPublishIntent(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	interrupted(t, e, ops, "before_publish", -1)
	paths, err := filepath.Glob(e.dir(".init-*"))
	mustOK(t, err)
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	m := readManifest(t, filepath.Join(paths[0], "manifest.json"))
	if m.State != txIntent || paths[0] != e.dir(".init-"+m.TxID) {
		t.Fatal(m.State)
	}
	assertTree(t, d, before)
	putFile(t, filepath.Join(paths[0], "manifest.json"), "{")
	mustOK(t, e.RecoverIncomplete())
	if _, err = os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatal("orphan left", err)
	}
	mustOK(t, os.Mkdir(e.dir(m.TxID), 0700))
	wantError(t, e.RecoverIncomplete(), errManifestTampered)
}

func TestUndoLargeCreateConflict(t *testing.T) {
	e, _, ops := newLedger(t)
	id := commitOps(t, e, ops[3:])
	f, err := os.OpenFile(ops[3].DstPath, os.O_RDWR, 0)
	mustOK(t, err)
	var n uint32
	mustOK(t, syscall.DeviceIoControl(syscall.Handle(f.Fd()), 0x900c4, nil, 0, nil, 0, &n, nil))
	mustOK(t, f.Truncate(maxBatchBytes+1))
	mustOK(t, f.Close())
	for i := 0; i < 2; i++ {
		result, err := e.Restore(id)
		mustOK(t, err)
		if result.Restored != 1 || len(result.Conflicts) != 1 || result.Conflicts[0].SavedAs != "" {
			t.Fatal(result)
		}
	}
	st, err := os.Stat(ops[3].DstPath)
	mustOK(t, err)
	if st.Size() != maxBatchBytes+1 {
		t.Fatal(st.Size())
	}
}

func TestUndoEditAfterCrashWithNewWriter(t *testing.T) {
	for _, stage := range []string{"after_mutation", "after_revert"} {
		t.Run(stage, func(t *testing.T) {
			e, d, ops := newLedger(t)
			edit := ops[1:2]
			if stage == "after_mutation" {
				interrupted(t, e, edit, stage, 0)
			} else {
				id := commitOps(t, e, edit)
				e.Hooks.CrashAfter = func(s string, i int) error {
					if s == stage {
						return crashSignal
					}
					return nil
				}
				_, err := e.Restore(id)
				wantError(t, err, crashSignal)
			}
			e.Hooks.CrashAfter = nil
			path := edit[0].SrcPath
			mustOK(t, os.Rename(path, path+".previous"))
			putFile(t, path, "user")
			before := tree(t, d)
			mustOK(t, e.RecoverIncomplete())
			if stage == "after_mutation" {
				before["e (восстановлено).txt"] = "file:original:e.txt\r\n"
			}
			assertTree(t, d, before)
		})
	}
}

func TestUndoVerifyRollback(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	e.Hooks.CrashAfter = func(stage string, i int) error {
		if stage == "before_commit" {
			putFile(t, ops[3].DstPath, "later")
		}
		return nil
	}
	_, err := e.ExecuteBatch(ops)
	wantError(t, err, errChanged)
	before["new.txt"] = "file:later"
	assertTree(t, d, before)
}

func TestUndoContextWaiting(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	mustOK(t, e.locked(true, func(_ *undoEngine, _ uint32) error {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := e.ExecuteBatchContext(ctx, ops)
		wantError(t, err, context.DeadlineExceeded)
		return nil
	}))
	assertTree(t, d, before)
}

func TestToolEditExpandedLimit(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	args, err := json.Marshal(map[string]string{"path": ops[1].SrcPath, "text": strings.Repeat("a", maxToolText-1) + "\n"})
	mustOK(t, err)
	fs := fsTools{Engine: e}
	_, err = dispatchWithApproval(t, fs, toolCall{Function: toolFunction{Name: "edit_text_file", Arguments: string(args)}})
	wantError(t, err, errBatchLimit)
	assertTree(t, d, before)
}

func TestCoachTargetHWND(t *testing.T) {
	pid := func(h uintptr) uint32 {
		if h == 1 {
			return uint32(os.Getpid())
		}
		return uint32(os.Getpid() + 1)
	}
	for fg, want := range map[uintptr]uintptr{0: 3, 1: 3, 2: 2} {
		if got := coachForeground(fg, pid, func() uintptr { return 3 }); got != want {
			t.Fatal(fg, got)
		}
	}
	if reflect.ValueOf(nativeOverlayHooks.GetForeground).Pointer() != reflect.ValueOf(coachTargetHWND).Pointer() {
		t.Fatal("different overlay target")
	}
}

func TestOverlayClickLocales(t *testing.T) {
	for _, code := range expectedBuiltinLocales {
		hint := loadEmbeddedLocale(code)["overlay.click_here"]
		if strings.TrimSpace(hint) == "" || strings.Contains(hint, "%") {
			t.Error(code, hint)
		}
	}
}

func TestAttachImagePrivacy(t *testing.T) {
	var c chatWindow
	for _, ext := range []string{".png", ".txt"} {
		path := filepath.Join(t.TempDir(), ".ssh", "note"+ext)
		putFile(t, path, "blocked before decoding")
		wantError(t, c.attachPath(path), errPrivacyBlocked)
		if len(c.pendingJPEG()) != 0 || c.entries[len(c.entries)-1].text != T("agent.private") {
			t.Fatal("privacy notice")
		}
	}
}

func TestRequestHistoryTurns(t *testing.T) {
	turn := []chatMessage{{Role: "user", Content: "one"}, {Role: "assistant", ToolCalls: []toolCall{{ID: "call"}}}, {Role: "tool", ToolCallID: "call", Content: "result"}, {Role: "assistant", Content: "raw"}}
	var c chatWindow
	c.finishModelTurn(append([]chatMessage{{Role: "system"}}, turn...), "clean")
	if len(c.modelHistory) != 4 || c.modelHistory[3].Content != "clean" || !reflect.DeepEqual(c.modelHistory[:3], turn[:3]) {
		t.Fatal(c.modelHistory)
	}
	next := chatMessage{Role: "user", Content: "next"}
	var history []chatMessage
	for i := 0; i < maxHistoryMessages/len(turn); i++ {
		history = append(history, turn...)
	}
	history = append(history, next)
	if !reflect.DeepEqual(requestHistory(history), history[len(turn):]) {
		t.Fatal("split by message limit")
	}
	turn[0].Content = strings.Repeat("x", maxHistoryChars)
	if !reflect.DeepEqual(requestHistory(append(turn, next)), []chatMessage{next}) {
		t.Fatal("split by character limit")
	}
}

func TestAgentSelectedActionAndLateConflict(t *testing.T) {
	for _, late := range []bool{false, true} {
		e, d, ops := newLedger(t)
		r := &agentRunner{engine: e}
		call := toolCall{Function: toolFunction{Name: "quarantine_files", Arguments: `{"paths":["q.txt"]}`}}
		r.Execute = func(context.Context, toolCall) (chatMessage, error) {
			var err error
			r.stepTx, err = e.ExecuteBatch(ops[:1])
			return chatMessage{}, err
		}
		_, a, err := r.executeStep(context.Background(), 0, call)
		mustOK(t, err)
		b, err := e.ExecuteBatch(ops[3:4])
		mustOK(t, err)
		undo := toolCall{Function: toolFunction{Name: "undo", Arguments: a.TxID}}
		if late {
			putFile(t, ops[3].DstPath, "user")
			cancelled := make(chan struct{})
			r.activeCancel = func() { close(cancelled) }
			r.stepMu.Lock()
			done := make(chan error, 1)
			go func() { done <- r.RewindOnUndo(undo, a) }()
			<-cancelled
			r.stateMu.Lock()
			r.lastTx = b
			r.stateMu.Unlock()
			r.stepMu.Unlock()
			wantError(t, <-done, errUndoConflict)
			if r.lastTx != nil || tree(t, d)["new.txt"] != "file:user" {
				t.Fatal("late conflict lost")
			}
		} else {
			r.lastTx = b
			mustOK(t, r.RewindOnUndo(undo, a))
			if r.lastTx != b {
				t.Fatal("changed newer transaction")
			}
		}
		if _, blocked := r.rewoundActions[actionKey(call)]; !blocked || tree(t, d)["q.txt"] != "file:original:q.txt\r\n" {
			t.Fatal("selected action not rewound")
		}
	}
}

func TestPostStepSequence(t *testing.T) {
	c := &chatWindow{reqSeq: 2}
	c.streamBuf.WriteString("pending")
	postStep(c, 1, "edit_text_file")
	if c.streamBuf.String() != "pending" {
		t.Fatal("cleared another request")
	}
	postStep(c, 2, "edit_text_file")
	if c.streamBuf.Len() != 0 {
		t.Fatal("old stream survived tool step")
	}
}

func TestUndoRebuildStaleRestore(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	id := commitOps(t, e, ops[1:2])
	m := readManifest(t, manifestPath(e, id))
	m.State = txRollingBack
	r := &m.Ops[0]
	from := slot(e.dir(id), "restore_", 0)
	mustOK(t, durableCopy(slot(e.dir(id), "", 0), from, r.Before))
	var err error
	r.Restoring, err = snapshot(from)
	mustOK(t, err)
	r.RestorePath = r.SrcPath
	r.Restoring.CanonicalPath = r.SrcPath
	mustOK(t, e.save(&m))
	putFile(t, from, "stale")
	mustOK(t, e.RecoverIncomplete())
	assertTree(t, d, before)
}
