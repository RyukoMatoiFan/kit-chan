//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func folderChat(t *testing.T) (*chatWindow, string) {
	t.Helper()
	p, d := fixture(t)
	c := hiddenChat(t)
	c.mascot.settings = &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	c.runner = &agentRunner{engine: &undoEngine{Policy: p}}
	c.resetConversation()
	return c, d + "-outside"
}

func TestFolderGrantDropAndReset(t *testing.T) {
	c, path := folderChat(t)
	c.onDropFolder(path)
	i := c.choiceOwner()
	if i < 0 || c.entries[i].folderGrant == nil || len(c.entries[i].choices) != 3 || c.entries[i].folderGrant.always || c.canvasIndex != -1 {
		t.Fatal("missing or preselected grant")
	}
	c.canvasKey(c.hTranscript, vkReturn, false)
	sendMsg(c.hInput, wmKeyDown, vkReturn, 0)
	if c.pendingFolderContinuation == nil || c.localPolicy().allowed(path) {
		t.Fatal("implicit approval")
	}
	a := c.targets(c.hTranscript)
	if len(a) != 3 {
		t.Fatalf("expected checkbox and two buttons, got %d", len(a))
	}
	c.focusTarget(c.hTranscript, a, 1)
	c.canvasKey(c.hTranscript, vkReturn, false)
	p := c.localPolicy()
	if !p.allowed(path) || len(p.SessionFolders) != 1 || len(p.AllowedFolders) != 0 || resolveUserPath(p, filepath.Base(path)) != path {
		t.Fatal("session grant not applied")
	}
	mustOK(t, checkPathPolicy(p, undoOpSpec{Kind: opRead, SrcPath: path}))
	if _, err := os.Stat(c.friendStore().path); !os.IsNotExist(err) {
		t.Fatal("session persisted")
	}
	if c.entries[i].folderGrant != nil || c.entries[i].kind != folderGrantReceipt || c.entries[i].text != T("folder.granted", filepath.Base(path), T("folder.session")) || c.pendingFolderContinuation != nil {
		t.Fatal("grant did not collapse")
	}
	for n, d := range []string{path, path, p.KnownFolders[0]} {
		if n > 0 {
			c.onDropFolder(d)
		}
		choices := c.entries[c.choiceOwner()].choices
		if c.pendingFolderContinuation != nil || len(choices) != 2 || choices[0].Label != T("folder.find") || choices[1].Label != T("folder.sort") || c.capabilities[choices[0].Action].path != d {
			t.Fatal("missing folder actions")
		}
	}
	c.startNewChat()
	if c.localPolicy().allowed(path) {
		t.Fatal("access survived new chat")
	}
	c.onDropFolder(path)
	i = c.choiceOwner()
	c.onChoiceClick(c.entries[i].choices[2])
	if c.pendingFolderContinuation != nil || c.localPolicy().allowed(path) || c.entries[i].text != T("folder.refused", filepath.Base(path)) {
		t.Fatal("decline")
	}
	mustOK(t, c.changeFolder(folderRow{path, false}, true))
	c.resetConversation()
	if len(c.localPolicy().SessionFolders) != 0 {
		t.Fatal("session survived reset")
	}
}

func TestFolderGrantPermanentAndPanel(t *testing.T) {
	c, path := folderChat(t)
	c.onDropFolder(path)
	i := c.choiceOwner()
	for _, j := range []int{0, 1} {
		chip := c.transcript.layout.bubbles[i].choiceRects[j]
		x, y := (chip.Left+chip.Right)/2, (chip.Top+chip.Bottom)/2-c.transcript.scrollY
		lp := uintptr(uint16(x)) | uintptr(uint16(y))<<16
		sendMsg(c.hTranscript, wmLButtonDown, 0, lp)
		sendMsg(c.hTranscript, wmLButtonUp, 0, lp)
	}
	c.startNewChat()
	cfg := c.friendStore().load()
	if len(cfg.AllowedFolders) != 1 || cfg.AllowedFolders[0] != path || !c.localPolicy().allowed(path) {
		t.Fatal("permanent access was lost")
	}
	other := t.TempDir()
	mustOK(t, c.changeFolder(folderRow{other, false}, true))
	c.panelCommand(idFolderAccess)
	if !c.foldersOpen || len(c.folderRows) != 2 || !c.folderRows[0].always || c.folderRows[1].always {
		t.Fatal("folder groups")
	}
	c.panelCommand(idPanelRow)
	if c.localPolicy().allowed(path) || len(c.friendStore().load().AllowedFolders) > 0 || !c.localPolicy().allowed(other) {
		t.Fatal("permanent revoke")
	}
	c.panelCommand(idPanelRow)
	if c.localPolicy().allowed(other) || len(c.folderRows) > 0 {
		t.Fatal("session revoke")
	}
}

func TestFolderGrantBoundaries(t *testing.T) {
	c, path := folderChat(t)
	p := c.localPolicy()
	for _, dir := range []string{"C:\\", "D:\\", os.Getenv("USERPROFILE")} {
		if classifyFolder(p, dir) != folderTemporary || len((&folderGrantState{class: folderTemporary}).controls()) != 2 {
			t.Fatal("permanent option exposed", dir)
		}
		wantError(t, c.changeFolder(folderRow{dir, true}, true), errPolicyDenied)
	}
	for _, dir := range []string{os.Getenv("SystemRoot"), os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("ProgramData"), filepath.Join(os.Getenv("USERPROFILE"), "AppData"), os.Getenv("AppData"), os.Getenv("LocalAppData"), p.UndoRoot, filepath.Join(path, ".ssh"), filepath.Join(path, ".env")} {
		if classifyFolder(p, dir) != folderBlocked {
			t.Fatal("not blocked", dir)
		}
		p.SessionFolders = []string{dir}
		if p.allowed(dir) {
			t.Fatal("bypassed protection", dir)
		}
		c.onDropFolder(dir)
		if c.pendingFolderContinuation != nil {
			t.Fatal("offered protected folder")
		}
	}
	if grantDirectory(p, filepath.Join(path, "missing", "test.txt"), true) != "" {
		t.Fatal("escalated to grandparent")
	}
	t.Setenv("USERPROFILE", path)
	if folderLabel(filepath.Join(path, "Photos")) != T("folder.home")+" › Photos" {
		t.Fatal("profile exposed")
	}
	c.onDropFolder(path)
	if e := c.entries[c.choiceOwner()]; len(e.choices) != 2 || !strings.Contains(e.text, T("folder.warning")) {
		t.Fatal("missing warning")
	}
}

func TestFolderGrantContinuation(t *testing.T) {
	checkFolderContinuation(t, "Read this note")
}

func checkFolderContinuation(t *testing.T, query string) {
	t.Helper()
	c, path := folderChat(t)
	// A numeric temporary directory suffix can trigger outgoing redaction.
	// Include a deterministic match in the filename as well.
	file := filepath.Join(path, "note0000000000000.txt")
	putFile(t, file, "sample")
	call := safetyCall(t, "read_text_file", map[string]string{"path": file})
	client := safetyModel(t, "done", []toolCall{call}, []toolCall{call})
	client.provider = "custom"
	c.client = client
	c.runner = newFSAgentRunner(client, c.runner.engine)
	prompt := query + " " + file
	c.setInputText(prompt)
	c.doSend()
	pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
	if pending := c.pendingFolderContinuation; pending == nil || pending.grant.path != path || pending.request.UserText != prompt {
		t.Fatal("missing continuation", c.lastKitReply())
	}
	i := c.choiceOwner()
	c.setInputText("next draft")
	c.onChoiceClick(c.entries[i].choices[1])
	if !c.busy || c.pendingFolderContinuation != nil || c.entries[i].folderGrant != nil {
		t.Fatal("no automatic retry")
	}
	pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
	if c.lastKitReply() != "done" || len(c.history) != 2 || getWindowText(c.hInput) != "next draft" {
		t.Fatal("incorrect replay", c.lastKitReply(), len(c.history))
	}
	users := 0
	for _, m := range c.modelHistory {
		if m.Role == "user" {
			if m.Content != query+" "+RedactOutgoingText(file) || strings.Contains(m.Content, "0000000000000") {
				t.Fatal("incorrect replay or unmasked filename")
			}
			users++
		}
	}
	if users != 1 {
		t.Fatal("wrong number of original requests", users)
	}
}

func TestFolderGrantMutationStillRequiresConfirmation(t *testing.T) {
	p, d := fixture(t)
	path := d + "-outside"
	dst := filepath.Join(path, "new.txt")
	call := safetyCall(t, "create_file", map[string]string{"path": dst, "text": "hello"})
	client := safetyModel(t, "done", []toolCall{call}, []toolCall{call})
	r := newFSAgentRunner(client, &undoEngine{Policy: p})
	req := agentRequest{UserText: "create " + dst, APIKey: "fixture"}
	out, err := r.Run(context.Background(), req)
	mustOK(t, err)
	if out.deniedFolder != path {
		t.Fatal("missing parent grant", out.Reply)
	}
	r.engine.setSessionFolders([]string{path})
	out, err = r.Run(context.Background(), req)
	mustOK(t, err)
	if out.ConfirmationID == "" {
		t.Fatal("missing separate confirmation", out.Reply)
	}
	if _, err = os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("file created without confirmation")
	}
}
