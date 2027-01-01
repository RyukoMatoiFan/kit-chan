package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

type pendingConfirmation struct {
	id       string
	epoch    uint64
	expires  time.Time
	prepared PreparedOperation
	grants   []ActionGrant
	step     undoStep
	prior    []*undoManifest
	event    stepEvent
	notify   func(stepEvent)
}

func untrustedTool(name string) bool {
	switch name {
	case topicHistoryToolName, "open_app", "list_open_windows", "web_search", "find_recent_files", "read_document", "check_scam_signals", "read_text_file", "inspect_active_window", "list_folder", "list_files", "find_files", "list_allowed_folders":
		return true
	}
	return false
}

func mutationSize(call toolCall) int {
	switch call.Function.Name {
	case "create_file", "edit_text_file", "create_folder":
		return 1
	case "move_or_rename_files", "quarantine_files":
		return describeStep(call).Count
	}
	return 0
}

// Paths are untrusted even in executor-generated text. Never interpret markers.
func displayLiteral(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return '�'
		}
		if r == '[' {
			return '［'
		}
		return r
	}, RedactOutgoingText(s))
}

func editPreview(before, after string) string {
	clean := func(s string) []rune {
		return []rune(displayLiteral(strings.NewReplacer("\r\n", " ↵ ", "\n", " ↵ ", "\t", " ⇥ ").Replace(s)))
	}
	a, b := clean(before), clean(after)
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	start := max(0, i-24)
	excerpt := func(s []rune) string {
		end := min(len(s), start+140)
		v := string(s[start:end])
		if start > 0 {
			v = "…" + v
		}
		if end < len(s) {
			v += "…"
		}
		return "«" + v + "»"
	}
	return T("confirm.diff", excerpt(a), excerpt(b))
}

func (r *agentRunner) pauseMutation(out *agentOutcome, call toolCall, step undoStep, epoch uint64, notify func(stepEvent)) error {
	return r.pauseScopedMutation(out, call, step, epoch, notify, nil)
}
func (r *agentRunner) pauseScopedMutation(out *agentOutcome, call toolCall, step undoStep, epoch uint64, notify func(stepEvent), scope *mutationScope) error {
	a, err := parseFSArgs(call.Function)
	if err != nil {
		return err
	}
	n := mutationSize(call)
	if n < 1 || n > maxBatchFiles {
		return errBatchLimit
	}
	if err = r.engine.allowMutation(); err != nil {
		return err
	}
	policy := r.engine.view().Policy.resolved()
	resolveArgs(&a, policy)
	if scope != nil && !scope.allows(policy, a) {
		return errOutsideScope
	}
	ops, err := mutationOps(call.Function.Name, policy, a)
	if err != nil {
		return err
	}
	if _, err = policy.batchRoot(ops); err != nil {
		if errors.Is(err, errSyncRootBlocked) {
			for _, op := range ops {
				for _, path := range []string{op.SrcPath, op.DstPath} {
					if path != "" && isInsideSyncRoot(policy, path, 0) {
						out.localActions = cloudActions(filepath.Dir(path))
						return err
					}
				}
			}
		}
		return err
	}
	prepared, err := prepareOperation(policy, ops, actionKey(call))
	if err != nil {
		return err
	}
	var plan string
	switch call.Function.Name {
	case "move_or_rename_files":
		plan = T("confirm.move", n)
		for _, m := range a.Moves {
			plan += "\n" + displayLiteral(m.From) + " → " + displayLiteral(m.To)
		}
	case "quarantine_files":
		plan = T("confirm.quarantine", n) + " · " + r.engine.retentionText()
		for _, path := range a.Paths {
			plan += "\n" + displayLiteral(path)
		}
	default:
		plan = T("confirm."+call.Function.Name, displayLiteral(a.Path))
	}
	if call.Function.Name == "edit_text_file" {
		op := prepared.ops[0]
		before, err := readToolText(policy, op.SrcPath)
		if err != nil {
			return err
		}
		if verifyFile(op.SrcPath, op.expected) != nil {
			return errChanged
		}
		out.editDiff = "\n" + editPreview(before, string(op.NewContent))
	}
	id, err := newTurnID()
	if err != nil {
		return err
	}
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if epoch != r.currentEpoch || r.rewinding {
		return errEpochStale
	}
	grants, err := issueGrants(id, epoch, step.TurnID, prepared.ops)
	if err != nil {
		return err
	}
	r.pending = &pendingConfirmation{id, epoch, time.Now().Add(2 * time.Minute), prepared, grants, step, append([]*undoManifest(nil), out.TurnTxs...), describeStep(call), notify}
	out.ConfirmationID = id
	out.Reply = plan + "\n" + T("confirm.unchanged") + "\n" + T("confirm.restore")
	out.SuggestedAction = ""
	return nil
}

// Only the native choice handler can consume the capability. No model tool
// accepts an ID or supplies replacement arguments.
func (r *agentRunner) resolveConfirmation(ctx context.Context, id, session string, accept bool) (agentOutcome, error) {
	var out agentOutcome
	r.stateMu.Lock()
	p := r.pending
	if p == nil || p.id != id || session != p.step.SessionID || r.activeCancel != nil || r.rewinding {
		r.stateMu.Unlock()
		return out, errEpochStale
	}
	r.pending = nil
	if p.epoch != r.currentEpoch || !time.Now().Before(p.expires) {
		r.stateMu.Unlock()
		return out, errEpochStale
	}
	if !accept {
		r.stateMu.Unlock()
		out.Reply = T("confirm.cancelled")
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	r.activeCancel = cancel
	r.stateMu.Unlock()
	defer func() { cancel(); r.stateMu.Lock(); r.activeCancel = nil; r.stateMu.Unlock() }()
	if p.notify != nil {
		p.notify(p.event)
	}
	_, tx, err := r.executeChecked(ctx, p.epoch, p.prepared.key, p.step, func() (chatMessage, error) {
		if err := r.engine.allowMutation(); err != nil {
			return chatMessage{}, err
		}
		local := r.engine.view()
		local.sessionEpoch, local.step = p.epoch, p.step
		for _, op := range p.prepared.ops {
			if err := checkPathPolicy(local.Policy, op); err != nil {
				return chatMessage{}, errChanged
			}
		}
		tx, err := local.executeAuthorized(ctx, p.prepared.ops, func() error {
			if len(p.grants) != len(p.prepared.ops) || !time.Now().Before(p.expires) {
				return errChanged
			}
			for i, g := range p.grants {
				if err := g.consume(id, r.epoch(), p.step.TurnID, p.prepared.ops[i]); err != nil {
					return err
				}
			}
			return nil
		})
		r.stepTx = tx
		return chatMessage{}, err
	})
	stale := tx == nil || r.epoch() != p.epoch
	if p.notify != nil {
		ev := p.event
		ev.Phase = "succeeded"
		if err != nil || stale {
			ev.Phase = "failed"
			ev.Count = 0
		}
		p.notify(ev)
	}
	if err != nil {
		return out, err
	}
	if stale {
		return out, errEpochStale
	}
	out.TurnID = p.step.TurnID
	out.TurnTxs = append(p.prior, tx)
	out.LastTx = tx
	receipt := receiptFor(tx)
	out.Receipt = &receipt
	out.Reply = receipt.Change
	if p.prepared.ops[0].Kind == opQuarantine {
		out.Reply += " · " + r.engine.retentionText()
	}
	if tx.quotaWarning {
		out.Reply += "\n" + T("undo.quota")
	}
	return out, nil
}

func confirmationChoices(id string) []replyChoice {
	return []replyChoice{{T("confirm.yes"), "approve:" + id}, {T("confirm.no"), "cancel:" + id}}
}

func (c *chatWindow) beginConfirmation(accept bool) {
	c.committing = true
	c.busy = true
	c.progress = ""
	if accept {
		c.progress = T("status.change")
	}
	c.progressAt = time.Time{}
	c.paintProgress()
	c.refreshSend()
	c.fitWindow()
}

func (c *chatWindow) confirmChoice(id string, accept bool) {
	r, session, h := c.runner, c.sessionID, c.hwnd
	if r == nil {
		return
	}
	c.beginConfirmation(accept)
	go func() {
		out, err := r.resolveConfirmation(context.Background(), id, session, accept)
		runOnUI(h, func() {
			c.committing = false
			c.busy = false
			c.refreshSend()
			c.syncUndo()
			defer c.fitWindow()
			if c.sessionID != session {
				return
			}
			if err != nil {
				if msg := humanError(err); msg != "" {
					c.appendError(msg)
				} else {
					c.appendError(T("confirm.failed"))
				}
				return
			}
			msg := chatMessage{Role: "assistant", Content: out.Reply}
			c.history = append(c.history, msg)
			c.modelHistory = append(c.modelHistory, msg)
			c.appendKit(out.Reply)
			if out.LastTx != nil {
				for i := range c.entries {
					if u := c.entries[i].turn; u != nil && u.TurnID == out.TurnID {
						c.entries[i].turn = nil
						c.transcript.update(i)
					}
				}
				c.activeTurn = &undoTurn{}
				for _, tx := range out.TurnTxs {
					c.activeTurn.add(tx)
				}
				c.receipt = out.LastTx
				c.bindReply(c.activeTurn)
			}
			if c.historyStore.save(c.history) != nil {
				c.showSadError(errCodeStore01, T("chat.store_error"), "store")
			}
		})
	}()
}

type PreparedOperation struct {
	key string
	ops []undoOpSpec
}

func prepareOperation(p policyOptions, ops []undoOpSpec, key string) (PreparedOperation, error) {
	var empty PreparedOperation
	if len(ops) == 0 || len(ops) > maxBatchFiles {
		return empty, errBatchLimit
	}
	ops = append([]undoOpSpec(nil), ops...)
	remaining := int64(maxBatchBytes)
	for i := range ops {
		op := &ops[i]
		op.NewContent = append([]byte(nil), op.NewContent...)
		if err := checkPathPolicy(p, *op); err != nil {
			return empty, err
		}
		if op.SrcPath != "" {
			snap, err := snapshotLimited(op.SrcPath, remaining)
			if err != nil {
				return empty, err
			}
			if snap == nil {
				return empty, errChanged
			}
			op.expected = snap
			remaining -= snap.Size
		}
	}
	return PreparedOperation{key, ops}, nil
}

// ActionGrant is a value snapshot of one row in the native card. Copies share
// one consumption bit. No grant or replacement argument comes from the model.
type ActionGrant struct {
	ID, TurnID                    string
	Op                            undoOpKind
	SourcePath, DestPath          string
	ExpectedSize, ExpectedModTime int64
	TurnGen                       uint64
	identity, parent              fileIdentity
	before                        string
	content                       [32]byte
	preserveNL                    bool
	used                          *atomic.Bool
}

func issueGrants(id string, gen uint64, turn string, ops []undoOpSpec) ([]ActionGrant, error) {
	grants := make([]ActionGrant, len(ops))
	for i, op := range ops {
		g := ActionGrant{ID: id, TurnID: turn, TurnGen: gen, Op: op.Kind, SourcePath: op.SrcPath, DestPath: op.DstPath, content: sha256.Sum256(op.NewContent), preserveNL: op.PreserveNL, used: new(atomic.Bool)}
		if op.SrcPath != "" {
			s := op.expected
			if s == nil || s.CanonicalPath != op.SrcPath {
				return nil, errChanged
			}
			g.ExpectedSize, g.ExpectedModTime, g.identity, g.before = s.Size, s.ModTimeUnixNs, s.Identity, s.SHA256
		}
		if op.DstPath != "" {
			parent, err := pinPath(filepath.Dir(op.DstPath), false, false)
			if err != nil {
				return nil, err
			}
			g.parent = parent.id
			parent.close()
		}
		grants[i] = g
	}
	return grants, nil
}

func (g ActionGrant) consume(id string, gen uint64, turn string, op undoOpSpec) error {
	if g.used == nil || !g.used.CompareAndSwap(false, true) || id == "" || g.ID != id || g.TurnGen != gen || g.TurnID != turn || g.Op != op.Kind || g.SourcePath != op.SrcPath || g.DestPath != op.DstPath || g.content != sha256.Sum256(op.NewContent) || g.preserveNL != op.PreserveNL {
		return errChanged
	}
	if g.SourcePath != "" {
		want := fileSnapshot{CanonicalPath: g.SourcePath, Identity: g.identity, Size: g.ExpectedSize, ModTimeUnixNs: g.ExpectedModTime, SHA256: g.before}
		if op.expected == nil || *op.expected != want || verifyFile(g.SourcePath, &want) != nil {
			return errChanged
		}
	}
	if g.DestPath != "" {
		parent, err := pinPath(g.DestPath, true, false)
		if err != nil {
			return errChanged
		}
		defer parent.close()
		if parent.path != filepath.Dir(g.DestPath) || parent.id != g.parent {
			return errChanged
		}
	}
	return nil
}
