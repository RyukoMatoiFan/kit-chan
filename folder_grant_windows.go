//go:build windows

package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

type folderClass int

const (
	folderBlocked folderClass = iota
	folderTemporary
	folderPersistent
)

// Classify without opening the target. Recheck the live directory at approval.
func classifyFolder(p policyOptions, path string) folderClass {
	if !validLocalPath(path) || deniedPath(path) || insidePath(path, p.primary()) || insidePath(path, p.UndoRoot) {
		return folderBlocked
	}
	if len(path) == 3 || strings.EqualFold(path, filepath.Clean(os.Getenv("USERPROFILE"))) {
		return folderTemporary
	}
	return folderPersistent
}

func grantDirectory(p policyOptions, path string, allowParent bool) string {
	if classifyFolder(p, path) == folderBlocked {
		return ""
	}
	t, err := pinPath(path, allowParent, false)
	if err != nil {
		return ""
	}
	defer t.close()
	dir := t.path
	if t.id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		dir = filepath.Dir(path)
	}
	if dir != path && (!allowParent || dir != filepath.Dir(path)) {
		return ""
	}
	if classifyFolder(p, dir) == folderBlocked {
		return ""
	}
	return dir
}

// Only offer a grant for a file operation rejected outside the current roots.
func (r *agentRunner) missingFolder(call toolCall, err error) string {
	if r.engine == nil || (!errors.Is(err, errPolicyDenied) && !errors.Is(err, errPrivacyBlocked)) {
		return ""
	}
	a, e := parseFSArgs(call.Function)
	if e != nil {
		return ""
	}
	p := r.engine.view().Policy.resolved()
	resolveArgs(&a, p)
	var paths []string
	switch call.Function.Name {
	case "suggest_safe_action":
		if a.Action != "open_folder" && a.Action != "reveal_file" {
			return ""
		}
		fallthrough
	case "list_folder", "find_files", "read_document", "read_text_file", "create_folder", "create_file", "edit_text_file":
		paths = []string{a.Path}
	case "quarantine_files":
		paths = a.Paths
	case "move_or_rename_files":
		for _, m := range a.Moves {
			paths = append(paths, m.From, m.To)
		}
	}
	for _, path := range paths {
		if !p.allowed(path) {
			dir := grantDirectory(p, path, true)
			if dir != "" && !p.allowed(dir) {
				return dir
			}
			return ""
		}
	}
	return ""
}

type folderRow struct {
	path   string
	always bool
}

type folderGrantState struct {
	folderRow
	class folderClass
}

type folderContinuation struct {
	grant     *folderGrantState
	request   *agentRequest
	remaining []string
}

func folderLabel(path string) string {
	path = filepath.Clean(path)
	if !validLocalPath(path) {
		return T("folder.denied")
	}
	label, root := T("folder.drive", strings.ToUpper(path[:1])), path[:3]
	home := os.Getenv("USERPROFILE")
	if insidePath(path, home) {
		label, root = T("folder.home"), filepath.Clean(home)
	}
	for _, b := range knownUserFolderBindings() {
		if insidePath(path, b.Root) && len(b.Root) >= len(root) {
			label, root = T("folder."+b.Alias), b.Root
		}
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." {
		return label
	}
	return label + " › " + strings.ReplaceAll(rel, "\\", " › ")
}

func folderDuration(always bool) string {
	if always {
		return T("folder.always")
	}
	return T("folder.session")
}

func (c *chatWindow) refreshFolderRows() {
	p := c.localPolicy()
	c.folderRows = nil
	for _, path := range p.AllowedFolders {
		c.folderRows = append(c.folderRows, folderRow{path, true})
	}
	for _, path := range p.SessionFolders {
		c.folderRows = append(c.folderRows, folderRow{path, false})
	}
}

func (c *chatWindow) changeFolder(f folderRow, add bool) error {
	if c.runner == nil || c.runner.engine == nil {
		return errPolicyDenied
	}
	r := c.runner
	r.stepMu.Lock()
	defer r.stepMu.Unlock()
	p := r.engine.view().Policy
	if add && (grantDirectory(p, f.path, false) == "" || f.always && classifyFolder(p, f.path) != folderPersistent) {
		return errPolicyDenied
	}
	same := func(s string) bool { return strings.EqualFold(filepath.Clean(s), filepath.Clean(f.path)) }
	if f.always {
		st := c.friendStore()
		if st == nil {
			return os.ErrInvalid
		}
		cfg, err := st.update(func(s *appSettings) {
			s.AllowedFolders = slices.DeleteFunc(s.AllowedFolders, same)
			if add {
				s.AllowedFolders = append(s.AllowedFolders, f.path)
			}
		})
		if err != nil {
			return err
		}
		r.engine.setAllowedFolders(cfg.AllowedFolders)
		if !add {
			return nil
		}
	}
	session := slices.DeleteFunc(p.SessionFolders, same)
	if add && !f.always && !slices.ContainsFunc(p.AllowedFolders, same) {
		session = append(session, f.path)
	}
	r.engine.setSessionFolders(session)
	return nil
}

func (g *folderGrantState) controls() []replyChoice {
	var choices []replyChoice
	if g.class == folderPersistent {
		box := "☐ "
		if g.always {
			box = "☑ "
		}
		choices = append(choices, replyChoice{box + T("folder.remember"), "folder:toggle"})
	}
	allow := T("folder.allow")
	if g.always {
		allow = T("folder.save")
	}
	return append(choices, replyChoice{allow, "folder:allow"}, replyChoice{T("folder.later"), "folder:decline"})
}

func (c *chatWindow) offerFolder(path string, req *agentRequest) {
	if c.busy {
		return
	}
	c.localSeq++
	p := c.localPolicy()
	if c.runner == nil || c.runner.engine == nil || grantDirectory(p, path, false) == "" {
		c.localReply(T("folder.blocked"), nil)
		c.fitWindow()
		c.scrollEnd()
		return
	}
	c.clearChoices()
	if p.allowed(path) {
		c.continueFolder(path, req)
		return
	}
	g := &folderGrantState{folderRow: folderRow{path: path}, class: classifyFolder(p, path)}
	text := folderLabel(path) + "\n" + T("folder.rights")
	if g.class == folderTemporary {
		text += "\n" + T("folder.warning")
	}
	c.canvasIndex, c.kbdNav, c.folderFocus = -1, false, ""
	c.pendingFolderContinuation = &folderContinuation{grant: g, request: req}
	c.transcript.resetSelection()
	c.entries = append(c.entries, entry{id: c.allocEntryID(), kind: folderGrantCard, at: time.Now(), hasDate: true, text: text, folderGrant: g, choices: g.controls()})
	c.renderTranscript()
	c.fitWindow()
	c.scrollEnd()
}

func (c *chatWindow) dismissFolderGrant() {
	pending := c.pendingFolderContinuation
	if pending == nil {
		return
	}
	c.pendingFolderContinuation = nil
	if pending.request != nil {
		c.rollbackUserTurn()
	}
	for i := range c.entries {
		if c.entries[i].folderGrant == pending.grant {
			c.foldFolder(i, false)
			break
		}
	}
}

func (c *chatWindow) foldFolder(i int, accepted bool) {
	e := &c.entries[i]
	g := e.folderGrant
	name := filepath.Base(g.path)
	if g.class == folderTemporary || canonicalFolderAlias(name) != "" {
		name = folderLabel(g.path)
	}
	name = middleEllipsisFilename(name, 24)
	e.text = T("folder.refused", name)
	if accepted {
		e.text = T("folder.granted", name, folderDuration(g.always))
	}
	e.folderGrant, e.choices, e.kind = nil, nil, folderGrantReceipt
	c.canvasIndex, c.kbdNav, c.folderFocus = -1, false, ""
	c.transcript.resetSelection()
	c.transcript.update(i)
}

func (c *chatWindow) decideFolder(i int, g *folderGrantState, action string) {
	pending := c.pendingFolderContinuation
	if pending == nil || pending.grant != g {
		return
	}
	switch action {
	case "folder:toggle":
		if g.class == folderPersistent {
			g.always = !g.always
			c.entries[i].choices = g.controls()
			c.transcript.update(i)
			c.fitWindow()
		}
		return
	case "folder:allow":
		if err := c.changeFolder(g.folderRow, true); err != nil {
			key := "chat.store_error"
			if errors.Is(err, errPolicyDenied) {
				key = "folder.blocked"
			}
			c.appendMeta(T(key))
			c.fitWindow()
			return
		}
	case "folder:decline":
		if pending.request != nil {
			c.rollbackUserTurn()
		}
	default:
		return
	}
	c.pendingFolderContinuation = nil
	accepted := action == "folder:allow"
	c.foldFolder(i, accepted)
	c.fitWindow()
	c.focusActiveControl()
	if accepted {
		c.continueFolder(g.path, pending.request)
	}
	c.offerDroppedFolders(pending.remaining)
}

func (c *chatWindow) continueFolder(path string, req *agentRequest) {
	if req == nil {
		c.localReply(T("folder.actions", folderLabel(path)), []localAction{
			{label: T("folder.find"), kind: "folder_find", path: path},
			{label: T("folder.sort"), kind: "folder_sort", path: path},
		})
		return
	}
	if req.SessionID != c.sessionID || req.SessionEpoch != c.runner.epoch() || c.modes.pcDisabled {
		return
	}
	next := *req
	next.Modes = c.modes
	if c.client == nil || c.client.requiresKey() {
		key, err := c.ks.load()
		if err != nil {
			c.appendMeta(T("key.load_failed"))
			c.fitWindow()
			return
		}
		next.APIKey = key
	}
	c.busy = true
	c.progress = T("chat.thinking")
	c.progressAt = time.Time{}
	c.paintProgress()
	c.transcript.resetFollow()
	c.fitWindow()
	c.refreshSend()
	c.launchChatRequest(next, nil, c.attachmentGen, false)
}
