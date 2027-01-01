//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

var errUndoConflict = errors.New("undo needs review: conflicts or skipped operations")

func (r *agentRunner) epoch() uint64 {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.currentEpoch
}

var errEpochStale = errors.New("agent session epoch is stale after undo rewind")

type stepEvent struct {
	Phase, Operation, Name string
	Table                  bool
	Count                  int
}
type agentRequest struct {
	topic           chatSession
	ContextTail     string
	Modes           agentModes
	CoachDifferent  bool
	ChoiceOrigin    bool
	SessionID       string
	OnStepEvent     func(stepEvent)
	APIKey          string
	UserText        string
	trustedInput    *mutationScope
	History         []chatMessage
	ScreenJPEG      []byte
	ScreenAnnotated bool
	SessionEpoch    uint64
	MaxSteps        int
	Timeout         time.Duration
	OnDelta         func(string)
	OnStepStatus    func(string)
}

type agentOutcome struct {
	localOnly       bool
	deniedFolder    string
	Budget          TurnBudget
	Facts           FactStore
	Receipt         *Receipt
	Task            taskContext
	localActions    []localAction
	ConfirmationID  string
	TurnID          string
	TurnTxs         []*undoManifest
	Reply           string
	UpdatedHistory  []chatMessage
	LastTx          *undoManifest
	editDiff        string
	HighlightActive bool
	SuggestedAction string
	directExecuted  bool
	StepsUsed       int
	Rewound         bool
}

type agentRunner struct {
	senses  *senseProviders
	probe   func(string) pcDiagSummary
	search  webSearch
	ui      *uiTools
	Client  *apiClient
	Tools   []toolDef
	Execute func(context.Context, toolCall) (chatMessage, error)

	pending        *pendingConfirmation
	stateMu        sync.Mutex
	currentEpoch   uint64
	activeCancel   context.CancelFunc
	rewoundActions map[string]struct{}
	pendingNotice  string
	rewinding      bool

	lastTx  *undoManifest
	lastKey string
	txKeys  map[string]string

	// Rewind cancels under stateMu before waiting for a running tool.
	stepMu sync.Mutex
	engine *undoEngine
	stepTx *undoManifest
}

func newFSAgentRunner(client *apiClient, engine *undoEngine) *agentRunner {
	r := &agentRunner{Client: client, Tools: append(append(harnessFSToolDefs(), harnessUIToolDefs()...), practicalToolDefs()...), engine: engine, ui: &uiTools{pool: &screenWorkers}}
	r.Execute = func(ctx context.Context, call toolCall) (chatMessage, error) {
		if call.Function.Name == "list_open_windows" || call.Function.Name == "inspect_active_window" || call.Function.Name == "highlight_ui_element" {
			return r.ui.Execute(ctx, call)
		}
		fs := fsTools{ui: r.ui, Engine: engine, Endpoint: client.endpoint}
		return fs.Execute(ctx, call)
	}
	return r
}

func actionKey(call toolCall) string {
	raw := strings.TrimSpace(call.Function.Arguments)
	if json.Valid([]byte(raw)) {
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var v any
		if dec.Decode(&v) == nil {
			b, _ := json.Marshal(v)
			raw = string(b)
		}
	}
	return call.Function.Name + "\x00" + raw
}

func agentRewindNotice(summary string) chatMessage {
	return chatMessage{Role: "system", Content: "User requested Undo. Do not repeat this action without a new user request. " + RedactOutgoingText(summary)}
}

func (r *agentRunner) RewindOnUndo(call toolCall, selected ...*undoManifest) error {
	key := actionKey(call)
	r.stateMu.Lock()
	if r.rewinding {
		r.stateMu.Unlock()
		return errEpochStale
	}
	r.rewinding = true
	r.currentEpoch++
	r.pending = nil
	if r.activeCancel != nil {
		r.activeCancel()
	}
	if r.rewoundActions == nil {
		r.rewoundActions = make(map[string]struct{})
	}
	if len(selected) > 0 && selected[0] != nil {
		if original, ok := r.txKeys[selected[0].TxID]; ok {
			key = original
		}
	}
	r.rewoundActions[key] = struct{}{}
	r.pendingNotice = call.Function.Name
	// Snapshot the requested transaction before a late commit can replace it.
	before := r.lastTx
	var target *undoManifest
	if len(selected) > 0 {
		target = selected[0]
	} else if r.lastKey == key {
		target = r.lastTx
	}
	r.stateMu.Unlock()
	defer func() {
		r.stateMu.Lock()
		r.rewinding = false
		r.stateMu.Unlock()
	}()

	r.stepMu.Lock()
	defer r.stepMu.Unlock()
	// A second operation may have committed while Undo was waiting.
	// Restore it first so the earlier operation sees its original post-state.
	r.stateMu.Lock()
	late := r.lastTx
	r.stateMu.Unlock()
	var lateErr error
	if late != nil && late != before && (target == nil || target.TurnID == "") {
		lateErr = r.restoreStep(late)
		if lateErr != nil && !errors.Is(lateErr, errUndoConflict) {
			return lateErr
		}
		if target != nil && target.TxID == late.TxID {
			return lateErr
		}
	}
	if target != nil {
		if err := r.restoreStep(target); err != nil {
			return err
		}
	}
	return lateErr
}

func (r *agentRunner) RewindTurn(turn *undoTurn) error {
	if turn == nil || len(turn.Txs) == 0 {
		return errManifestTampered
	}
	return r.RewindOnUndo(toolCall{Function: toolFunction{Name: "undo", Arguments: turn.TurnID}}, &turn.Txs[0])
}

type partialUndo struct {
	result restoreResult
	cause  error
}

func (p *partialUndo) Error() string { return p.cause.Error() }
func (p *partialUndo) Unwrap() error { return p.cause }
func (p *partialUndo) summary() string {
	return T("undo.partial", p.result.Restored, len(p.result.Conflicts), len(p.result.Skipped))
}

func (r *agentRunner) restoreStep(tx *undoManifest) error {
	result, err := r.engine.RestoreTurn(tx.groupID())
	if err != nil {
		if result.Restored > 0 || len(result.Conflicts) > 0 || len(result.Skipped) > 0 {
			return &partialUndo{result.restoreResult, err}
		}
		return err
	}
	r.stateMu.Lock()
	for _, m := range result.Txs {
		if key, ok := r.txKeys[m.TxID]; ok {
			r.rewoundActions[key] = struct{}{}
		}
	}
	if r.lastTx != nil && r.lastTx.groupID() == tx.groupID() {
		r.lastTx = nil
	}
	r.stateMu.Unlock()
	if len(result.Conflicts) > 0 || len(result.Skipped) > 0 {
		return &partialUndo{result.restoreResult, errUndoConflict}
	}
	return nil
}

func (r *agentRunner) executeMutation(ctx context.Context, epoch uint64, call toolCall) error {
	_, _, err := r.executeStep(ctx, epoch, call)
	return err
}

func (r *agentRunner) executeStep(ctx context.Context, epoch uint64, call toolCall) (chatMessage, *undoManifest, error) {
	return r.executeTurnStep(ctx, epoch, call, undoStep{})
}

func (r *agentRunner) executeTurnStep(ctx context.Context, epoch uint64, call toolCall, step undoStep) (chatMessage, *undoManifest, error) {
	if ctx.Err() != nil {
		return chatMessage{}, nil, errEpochStale
	}
	return r.executeChecked(ctx, epoch, actionKey(call), step, func() (chatMessage, error) {
		if r.Execute == nil {
			return chatMessage{}, errPolicyDenied
		}
		return r.Execute(ctx, call)
	})
}
func (r *agentRunner) executeChecked(ctx context.Context, epoch uint64, key string, step undoStep, run func() (chatMessage, error)) (chatMessage, *undoManifest, error) {
	r.stepMu.Lock()
	defer r.stepMu.Unlock()
	r.stateMu.Lock()
	_, blocked := r.rewoundActions[key]
	stale := ctx.Err() != nil || epoch != r.currentEpoch || blocked || r.rewinding
	r.stateMu.Unlock()
	if stale {
		return chatMessage{}, nil, errEpochStale
	}

	r.stepTx = nil
	m, err := run()
	if r.stepTx != nil {
		r.stateMu.Lock()
		if r.txKeys == nil {
			r.txKeys = make(map[string]string)
		}
		r.txKeys[r.stepTx.TxID] = key
		r.lastTx, r.lastKey = r.stepTx, key
		if epoch != r.currentEpoch {
			r.rewoundActions[key] = struct{}{}
		}
		r.stateMu.Unlock()
	}
	return m, r.stepTx, err
}

func coachErrorKey(err error) string {
	switch {
	case errors.Is(err, errHighlightUnverified):
		return "coach.unverified"
	case errors.Is(err, errUIPI):
		return "coach.elevated"
	case errors.Is(err, noOCRLanguages):
		return "coach.no_ocr"
	}
	return ""
}

func toolResult(call toolCall, m chatMessage, err error) chatMessage {
	result := chatMessage{Role: "tool", ToolCallID: call.ID, Name: call.Function.Name}
	switch {
	case err == nil:
		result.Content = RedactOutgoingText(m.Content)
		result.Image = m.Image
		if strings.TrimSpace(result.Content) == "" {
			result.Content = "Tool returned no text."
		}
	case errors.Is(err, context.DeadlineExceeded):
		result.Content = "Tool timed out."
	case errors.Is(err, errEpochStale), errors.Is(err, context.Canceled):
		result.Content = "Tool cancelled."
	case errors.Is(err, errSearchUnavailable):
		result.Content = T("search.unavailable")
	case errors.Is(err, workbookError{}):
		result.Content = T("err.workbook")
	case isUnreadableFileError(err):
		result.Content = "File is unreadable or too large to read as text."
	case errors.Is(err, errNoTargetWindow):
		result.Content = "No visible external app window was found to inspect. Ask the user to open or click the window they need help with."
	case coachErrorKey(err) != "":
		result.Content = T(coachErrorKey(err))
	case errors.Is(err, errDangerousControl):
		result.Content = T("overlay.blocked")
	case errors.Is(err, errUIAUnavailable):
		result.Content = "Could not inspect or highlight the target window right now (it may have moved, closed, or timed out). Ask the user to click the window and try again."
	case errors.Is(err, errPrivacyBlocked) && call.Function.Name == "web_search":
		result.Content = "PRIVACY_BLOCKED. Only short public reference terms are allowed. Never include local or personal data."
	case errors.Is(err, errPolicyDenied), errors.Is(err, errPrivacyBlocked):
		result.Content = "Tool denied by policy."
	default:
		result.Content = "Tool failed."
	}
	return result
}

// A narrower follow-up cannot establish coverage of previously skipped roots.
type turnSearch struct {
	partial, followup bool
	coverage          SearchCoverage
	lines             []string
	seen              map[string]bool
}

func safeSearchReply(text string) string {
	text = RedactOutgoingText(text)
	if dangerousReply(text) {
		return T("recent.partial")
	}
	return text
}

func (s *turnSearch) record(name string, obs Observation, result chatMessage) string {
	switch name {
	case "read_text_file", "read_document":
		if s.partial && obs.Failure == nil {
			s.followup = true
		}
		return ""
	case "find_files", "find_recent_files", "list_folder":
	default:
		return ""
	}
	var data struct {
		SearchCoverage
		Text  string
		Paths []string
	}
	if json.Unmarshal([]byte(result.Content), &data) != nil {
		return ""
	}
	partial := obs.Failure != nil && obs.Failure.Code == ResultTruncated
	var preview []string
	if partial {
		s.partial = true
		data.Complete = false
		preview = append(preview, data.notice())
		for _, root := range data.SkippedRoots {
			s.coverage.skip(root, data.SkipReasons[root])
		}
	} else if s.partial && (len(data.Paths) > 0 || len(result.localActions) > 0) {
		s.followup = true
	}
	if s.seen == nil {
		s.seen = make(map[string]bool)
	}
	add := func(line string) {
		key := strings.ToLower(line)
		if line != "" && !s.seen[key] {
			s.seen[key] = true
			s.lines = append(s.lines, line)
			if partial {
				preview = append(preview, line)
			}
		}
	}
	for _, path := range data.Paths {
		add(displayLiteral(path))
	}
	if name == "find_recent_files" && strings.HasPrefix(data.Text, data.notice()) {
		for _, line := range strings.Split(strings.TrimPrefix(data.Text, data.notice()), "\n") {
			add(line)
		}
	}
	return safeSearchReply(strings.Join(preview, "\n"))
}

var coverageClaim = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:это вс[её](?: файлы)?|других (?:файлов )?нет|нигде|ничего не найдено|нет других|больше нет|все файлы найдены|all files|all matches|no other|nothing found)(?:$|[^\pL])`)

func (s *turnSearch) reply(answer string) string {
	lines := []string{s.coverage.notice()}
	if s.followup {
		// Keep useful observations preceding an unsupported completeness claim.
		if claim := coverageClaim.FindStringIndex(answer); claim != nil {
			answer = strings.TrimSpace(answer[:claim[0]])
		}
		lines = append(lines, answer)
	} else {
		answer = ""
	}
	for _, line := range s.lines {
		if !strings.Contains(answer, line) {
			lines = append(lines, line)
		}
	}
	return safeSearchReply(strings.Join(lines, "\n"))
}

func (req *agentRequest) navigation(history []chatMessage) *turnNavigation {
	nav := &turnNavigation{tainted: len(req.ScreenJPEG) > 0}
	if req.topic.IsTopic {
		for _, text := range []string{req.topic.Instructions, req.topic.Notebook} {
			if strings.TrimSpace(text) != "" {
				nav.tainted = true
				nav.policy.private = append(nav.policy.private, strings.ToLower(text))
			}
		}
	}
	for _, m := range history {
		if m.privateContext || len(m.Image) > 0 || m.Role == "tool" || strings.Contains(m.Content, "<<FILE ") || strings.Contains(m.Content, "[Read-only PC diagnostics:") {
			nav.tainted = true
			nav.policy.private = append(nav.policy.private, strings.ToLower(m.Content))
		}
	}
	return nav
}

func (r *agentRunner) Run(ctx context.Context, req agentRequest) (out agentOutcome, err error) {
	out.TurnID, err = newTurnID()
	if err != nil {
		return out, err
	}
	step := undoStep{SessionID: req.SessionID, TurnID: out.TurnID}
	if req.MaxSteps <= 0 {
		req.MaxSteps = 10
	}
	if req.Timeout <= 0 {
		req.Timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	out.Budget.maxModels = min(10, req.MaxSteps)
	out.Facts = FactStore{}
	out.Task = detectTask(req.UserText)
	ctx = context.WithValue(ctx, budgetKey{}, &out.Budget)
	timing := &turnTiming{start: time.Now()}
	ctx = context.WithValue(ctx, timingKey{}, timing)
	history := prepareOutgoingMessages(req.History, true)
	r.stateMu.Lock()
	if req.SessionEpoch != r.currentEpoch || r.rewinding || r.activeCancel != nil {
		r.stateMu.Unlock()
		return out, errEpochStale
	}
	r.pending = nil
	r.activeCancel = cancel
	if r.pendingNotice != "" {
		history = append(history, agentRewindNotice(r.pendingNotice))
		r.pendingNotice = ""
	}
	if strings.TrimSpace(req.UserText) != "" || len(req.ScreenJPEG) > 0 {
		clear(r.rewoundActions)
		clearReasoning(history)
		userText := RedactOutgoingText(req.UserText)
		if req.ScreenAnnotated && len(req.ScreenJPEG) > 0 {
			userText += "\n\n" + T("prompt.annotated_screen")
		}
		history = append(history, chatMessage{Role: "user", Content: userText, Image: req.ScreenJPEG})
	}
	r.stateMu.Unlock()
	defer func() {
		r.stateMu.Lock()
		defer r.stateMu.Unlock()
		r.activeCancel = nil
		if req.SessionEpoch != r.currentEpoch {
			out = agentOutcome{Rewound: true, StepsUsed: out.StepsUsed}
			err = errEpochStale
			history = append(history, agentRewindNotice(r.pendingNotice))
			r.pendingNotice = ""
		}
		for i := range history {
			history[i].Image = nil
			// A fully masked placeholder cannot be replayed as reasoning.
			if history[i].ReasoningContent == "[redacted]" {
				history[i].ReasoningContent = ""
			}
		}
		out.UpdatedHistory = history
		if r.ui != nil {
			o := r.ui.active.Load()
			out.HighlightActive = o != nil && !o.cancelled.Load() && o.hwnd.Load() != 0
		}
	}()
	nav := req.navigation(history)
	scope := req.trustedInput
	if scope != nil {
		local := *scope
		local.selected = append([]string(nil), scope.selected...)
		scope = &local
	}
	if scope == nil {
		scope = &mutationScope{}
		if !req.ChoiceOrigin && !strings.Contains(req.UserText, "<<FILE ") && !strings.Contains(req.UserText, "[Read-only PC diagnostics:") {
			scope.text = req.UserText
		}
	}
	ctx = context.WithValue(ctx, navigationKey{}, nav)
	var fallback string
	var quarantined bool
	defer func() {
		if out.ConfirmationID == "" && quarantined {
			out.Reply += "\n" + r.engine.retentionText()
		}
		if fallback != "" {
			out.Reply = fallback + "\n" + out.Reply
		}
	}()

	finish := func(text string) {
		out.Reply = text
		history = append(history, chatMessage{Role: "assistant", Content: text})
	}
	if text, actions := r.uniqueFile(ctx, req); text != "" {
		out.localOnly = true
		out.localActions = actions
		finish(text)
		history[len(history)-1].privateContext = true
		return out, nil
	}
	mode := req.Modes.thinkingMode()
	failed := req.CoachDifferent || failureCue(req.UserText)
	deep := mode == "deep"
	plan := failed || planningCue(req.UserText)
	escalate := func() bool {
		if deep || mode == "deep" || timing.degraded || out.Budget.ModelCalls >= out.Budget.maxModels || !r.Client.supportsThinking() {
			return false
		}
		deep = true
		if req.OnStepEvent != nil {
			req.OnStepEvent(stepEvent{Operation: "think_deeper", Phase: "thinking"})
		}
		if req.OnStepStatus != nil {
			req.OnStepStatus(T("status.deep"))
		}
		return true
	}
	web := req.Modes.web != "off"
	var tools []toolDef
	topicSearch := req.canSearchTopic()
	if topicSearch {
		tools = append(tools, topicHistoryTool)
	}
	if !req.Modes.pcDisabled {
		tools = append(tools, r.Tools...)
	}
	if web {
		tools = append(tools, webTool)
	}
	autoThink := mode == "auto" && r.Client.supportsThinking()
	if autoThink {
		tools = append(tools, thinkTool)
	}
	pack := req.ContextTail + r.preflight(ctx, req, nav)
	pack += r.sense(ctx, req, scope, nav)
	// A native click is user intent, but its model-written label cannot
	// introduce paths. Keep the stricter navigation rule for such clicks.
	trust := DataLabel{Source: SourceUser, Tainted: nav.tainted}.trust()
	nav.tainted = nav.tainted || req.ChoiceOrigin
	if (nav.tainted || pack != "") && len(history) > 0 && history[len(history)-1].Role == "user" {
		history[len(history)-1].privateContext = true
	}
	var previous string
	var searches turnSearch
	var cycles toolCycles
	repeated := false
	forceFinal := false
	limitReached := false
	for out.Budget.ModelCalls < out.Budget.maxModels {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if !forceFinal && out.Budget.ToolCalls > 0 && out.Budget.ModelCalls == out.Budget.maxModels-1 {
			forceFinal = true
			limitReached = true
		}
		out.StepsUsed++
		canThink := autoThink && !deep && !timing.degraded && out.Budget.Repairs == 0
		client := r.Client.withThinking(deep)
		client.finalOnly = repeated || forceFinal
		prompt := stepPrompt(history, failed, req.Modes.pcDisabled, limitReached)
		if pack != "" && (req.UserText != "" || len(req.ScreenJPEG) > 0) && len(prompt) > 0 {
			prompt = slices.Clone(prompt)
			for i := len(prompt) - 1; i >= 0; i-- {
				if prompt[i].Role == "user" {
					prompt[i].Content += pack
					break
				}
			}
		}
		gate := PhraseStreamGate{emit: req.OnDelta}
		if searches.partial {
			// A model preview cannot establish completeness after a partial scan.
			gate.emit = nil
		}
		var delta func(string)
		if req.OnDelta != nil {
			if plan && !deep && !timing.degraded && client.supportsThinking() && out.Budget.ModelCalls+1 < out.Budget.maxModels {
				gate.emit = nil
			}
			delta = gate.Push
		}
		msg, err := client.completeWithTools(ctx, req.APIKey, prompt, tools, delta)
		if timing.degraded {
			deep = false
			canThink = false
		}
		if errors.Is(err, errTurnLimit) {
			break
		}
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && (ae.Kind == errKindEmpty || ae.Kind == errKindParse) && escalate() {
				failed = true
				continue
			}
			out.Reply = gate.result(msg.Content, err)
			return out, err
		}
		if gate.blocked || dangerousReply(msg.Content) {
			finish(T("scam.caution"))
			return out, nil
		}
		if invalidCalls(msg.ToolCalls) {
			if escalate() {
				failed = true
				continue
			}
			finish(T("agent.repeat"))
			return out, nil
		}
		if !out.Budget.tools(msg.ToolCalls) {
			if out.Budget.ToolCalls > 0 && !forceFinal && out.Budget.ModelCalls < out.Budget.maxModels {
				forceFinal = true
				limitReached = true
				continue
			}
			break
		}
		if canThink && len(msg.ToolCalls) == 1 && msg.ToolCalls[0].Function.Name == "think_deeper" && escalate() {
			continue
		}
		if len(msg.ToolCalls) == 0 {
			if searches.partial {
				finish(searches.reply(gate.result(msg.Content, nil)))
				history[len(history)-1].privateContext = true
				return out, nil
			}
			msg.Content = gate.result(msg.Content, nil)
			if msg.Content != T("scam.caution") && (plan || msg.FinishReason == "length" || visibleReply(msg.Content) == "") && escalate() {
				continue
			}
		} else if client.finalOnly {
			finish(T("agent.repeat"))
			return out, nil
		}
		clean := sanitizeOutgoingMessages([]chatMessage{msg})[0]
		history = append(history, clean)
		if len(msg.ToolCalls) == 0 {
			out.Reply = clean.Content
			return out, nil
		}

		hardRepair := false
		emptyOnly := false
		stop, private, privateKey := false, false, "agent.private"

		// A batch of suggestions is a walkthrough, even if the model
		// mistakenly requested immediate execution for one of its steps.
		suggestions := len(out.localActions)
		for _, call := range msg.ToolCalls {
			if call.Function.Name == "suggest_safe_action" {
				suggestions++
				if suggestions > 1 {
					nav.multiStep = true
				}
			}
			if untrustedTool(call.Function.Name) || call.Function.Name == "pc_diagnostics" || call.Function.Name == "highlight_ui_element" {
				trust = TrustUntrusted
				nav.tainted = true
			}
		}
		for index, call := range msg.ToolCalls {
			key := actionKey(call)
			if private {
				history = append(history, toolResult(call, chatMessage{}, errPrivacyBlocked))
				continue
			}
			if key == previous && call.Function.Name == "suggest_safe_action" && index > 0 {
				history = append(history, toolResult(call, chatMessage{Content: "Duplicate suggestion skipped."}, nil))
				continue
			}
			if stop || key == previous {
				stop = true
				failed = true
				history = append(history, toolResult(call, chatMessage{Content: "Skipped to prevent a repeated action. Use the observations already gathered above to answer the user."}, nil))
				continue
			}
			if !cycles.allow(key) {
				previous = ""
				history = append(history, toolResult(call, chatMessage{Content: "Already checked twice. Use earlier observations or change the search or cursor."}, nil))
				failed = true
				continue
			}
			previous = key
			name := call.Function.Name
			if (name == topicHistoryToolName && !topicSearch) || (name == "web_search" && !web) || (name == "think_deeper" && !canThink) || (req.Modes.pcDisabled && name != topicHistoryToolName && name != "web_search" && name != "think_deeper") {
				history = append(history, toolResult(call, chatMessage{}, errPolicyDenied))
				failed = true
				continue
			}
			step.StepIndex++
			if mutationSize(call) > 0 {
				var binding *mutationScope
				if trust == TrustUntrusted {
					binding = scope
				}
				if err := r.pauseScopedMutation(&out, call, step, req.SessionEpoch, req.OnStepEvent, binding); err != nil {
					if out.deniedFolder = r.missingFolder(call, err); out.deniedFolder != "" {
						return out, nil
					}
					if errors.Is(err, errOutsideScope) {
						for _, pending := range msg.ToolCalls[index:] {
							history = append(history, toolResult(pending, chatMessage{}, errPolicyDenied))
						}
						finish(T("guard.scope"))
						return out, nil
					}
					if reason := humanError(err); reason != "" {
						for _, pending := range msg.ToolCalls[index:] {
							history = append(history, toolResult(pending, chatMessage{Content: reason}, nil))
						}
						finish(reason)
						return out, nil
					}
					return out, err
				}
				for _, pending := range msg.ToolCalls[index:] {
					history = append(history, toolResult(pending, chatMessage{Content: "Not executed. Waiting for user review."}, nil))
				}
				finish(out.Reply)
				return out, nil
			}
			if req.OnStepStatus != nil && ctx.Err() == nil {
				req.OnStepStatus(progressText(describeStep(call)))
			}
			var event stepEvent
			if req.OnStepEvent != nil {
				event = describeStep(call)
				req.OnStepEvent(event)
			}
			var result chatMessage
			var tx *undoManifest
			var execErr error
			switch name {
			case "think_deeper":
				if !escalate() {
					execErr = errPolicyDenied
				} else {
					result.Content = "Deep thinking enabled."
				}
			case topicHistoryToolName:
				result.Content, execErr = req.searchTopic(call.Function.Arguments, time.Now())
			case "web_search":
				var a struct{ Query string }
				if json.Unmarshal([]byte(call.Function.Arguments), &a) != nil {
					execErr = errToolArgs
				} else {
					result.Content, execErr = r.search.search(ctx, a.Query)
				}
			default:
				result, tx, execErr = r.executeTurnStep(ctx, req.SessionEpoch, call, step)
			}
			if out.deniedFolder = r.missingFolder(call, execErr); out.deniedFolder != "" {
				if req.OnStepEvent != nil {
					event.Phase = "failed"
					req.OnStepEvent(event)
				}
				return out, nil
			}
			if reason := guardMessage(execErr); reason != "" {
				for _, pending := range msg.ToolCalls[index:] {
					history = append(history, toolResult(pending, chatMessage{Content: reason}, nil))
				}
				finish(reason)
				return out, nil
			}
			obs := observe(name, result.Content, execErr)
			out.Facts.record(obs)
			if name != "think_deeper" && name != "web_search" && obs.Text != "" && (obs.Failure == nil || obs.Failure.Code == ResultTruncated) {
				stepPartial := searches.record(name, obs, result)
				timing.mark(&timing.fact)
				if req.OnDelta != nil && ctx.Err() == nil {
					if stepPartial != "" {
						req.OnDelta(stepPartial)
					} else if fact := localFact(name, result); fact != "" {
						req.OnDelta(fact)
					}
				}
			}
			failed = failed || execErr != nil
			if obs.Failure != nil && obs.Failure.Code != ResultTruncated {
				failed = true
				switch obs.Failure.Code {
				case InvalidArgument, StaleObservation:
					hardRepair = true
				case EmptyResult:
					emptyOnly = true
				}
			}
			if req.OnStepEvent != nil {
				event.Phase = "succeeded"
				if tx != nil {
					event.Count = len(tx.Ops)
				}
				if execErr != nil {
					event.Phase = "failed"
					event.Count = 0
				}
				req.OnStepEvent(event)
			}
			if name != "web_search" && errors.Is(execErr, errPrivacyBlocked) && !isUnreadableFileError(execErr) {
				private = true
				privateKey = privacyReasonKey(execErr)
				if req.OnStepStatus != nil {
					req.OnStepStatus(T("status.private"))
				}
				if req.OnStepEvent != nil {
					req.OnStepEvent(stepEvent{Phase: "started", Operation: "privacy"})
				}
			}
			if name == "web_search" {
				nav.tainted = true
			}
			if execErr == nil && (untrustedTool(name) || name == "pc_diagnostics") {
				nav.policy.private = append(nav.policy.private, strings.ToLower(result.Content))
			}
			if execErr == nil {
				if nav.executed != nil && !out.directExecuted {
					out.directExecuted = true
					out.localActions = slices.DeleteFunc(out.localActions, nav.executed.sameTarget)
				}
				for _, a := range result.localActions {
					if nav.executed != nil && nav.executed.sameTarget(a) || slices.ContainsFunc(out.localActions, a.sameTarget) {
						continue
					}
					if len(out.localActions) >= 4 {
						if name == "suggest_safe_action" {
							result.Content = `{"queued_button":false,"reason":"button_limit"}`
						}
						break
					}
					out.localActions = append(out.localActions, a)
				}
			}
			if name == "open_app" && execErr == nil {
				out.localActions = result.localActions
				history = append(history, toolResult(call, result, nil))
				for _, pending := range msg.ToolCalls[index+1:] {
					history = append(history, toolResult(pending, chatMessage{}, context.Canceled))
				}
				finish(result.Content)
				return out, nil
			}
			if untrustedTool(call.Function.Name) && execErr == nil {
				// Keep the verdict and scan consent prompt under executor control.
				scan := len(result.localActions) > 0 && result.localActions[0].kind == "scan"
				if call.Function.Name == "check_scam_signals" || scan {
					out.localActions = result.localActions
					if scan {
						result.Content = RedactOutgoingText(T("doc.scan") + " " + result.localActions[0].label)
					}
					history = append(history, toolResult(call, result, nil))
					for _, pending := range msg.ToolCalls[index+1:] {
						history = append(history, toolResult(pending, chatMessage{}, context.Canceled))
					}
					finish(result.Content)
					return out, nil
				}
				if call.Function.Name == "inspect_active_window" {
					var meta struct {
						Fallback bool   `json:"fallback_used"`
						Title    string `json:"window_title"`
					}
					if json.Unmarshal([]byte(result.Content), &meta) == nil && meta.Fallback {
						fallback = T("agent.fallback", displayLiteral(meta.Title))
					}
				}
			}
			if key := coachErrorKey(execErr); key != "" {
				fallback = T(key)
			}
			if errors.Is(execErr, errDangerousControl) {
				private = true
				privateKey = "overlay.blocked"
			}
			if tx != nil {
				cycles.advance()
				previous = ""
				if call.Function.Name == "quarantine_files" {
					quarantined = true
				}
				out.LastTx = tx
				out.TurnTxs = append(out.TurnTxs, tx)
			}

			reply := toolResult(call, result, execErr)
			if obs.Failure != nil {
				reply.Content = toolEnvelope(reply.Content, obs.Failure.Code, "")
			}
			history = append(history, reply)
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		if private {
			finish(T(privateKey))
			return out, nil
		}
		if stop {
			if repeated || out.StepsUsed >= req.MaxSteps {
				finish(T("agent.repeat"))
				return out, nil
			}
			repeated = true
		}
		if hardRepair {
			if !out.Budget.repair() {
				if len(out.Facts) > 0 && !forceFinal && out.Budget.ModelCalls < out.Budget.maxModels {
					forceFinal = true
					previous = ""
				} else {
					finish(T("agent.repeat"))
					return out, nil
				}
			} else {
				previous = ""
			}
		} else if emptyOnly {
			// Empty searches or empty folders are valid results, not fatal tool loops.
			_ = out.Budget.repair()
			previous = ""
		}
		if failed || plan || nav.multiStep || len(msg.ToolCalls) > 1 {
			escalate()
		}
	}
	finish(T("agent.limit"))
	return out, nil
}

type agentModes struct {
	thinking, web string
	pcDisabled    bool
}

func (m agentModes) thinkingMode() string {
	if m.thinking == "fast" || m.thinking == "deep" {
		return m.thinking
	}
	return "auto"
}

func containsCue(text string, cues ...string) bool {
	text = strings.ToLower(text)
	for _, cue := range cues {
		if strings.Contains(text, cue) {
			return true
		}
	}
	return false
}

func invalidCalls(calls []toolCall) bool {
	ids := make(map[string]bool, len(calls))
	for _, call := range calls {
		var args map[string]json.RawMessage
		if call.ID == "" || ids[call.ID] || call.Function.Name == "" || json.Unmarshal([]byte(call.Function.Arguments), &args) != nil || args == nil {
			return true
		}
		ids[call.ID] = true
	}
	return false
}

func planningCue(text string) bool {
	return containsCue(text, "пошаг", "по шагам", "составь план", "план действий", "разработай план", "проанализируй", "сравни", "troubleshoot", "analyze", "analyse", "compare", "спланир", "затем", "а потом", "step by step", "step-by-step", "make a plan", "plan the", "then ", "multi-step", "многошаг")
}

func failureCue(text string) bool {
	return containsCue(text, "не получилось", "не помогло", "не работает", "ошибк", "у меня иначе", "still fails", "doesn't work", "doesn’t work", "didn't work", "not working", "failed", "error")
}
func emptyToolResult(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" || s == "[]" || s == "{}" || s == "null" || s == T("recent.empty") {
		return true
	}
	if strings.HasPrefix(s, "{") {
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(s), &fields) == nil {
			for key, raw := range fields {
				switch strings.ToLower(key) {
				case "paths", "folders", "files", "results", "items", "elements", "matches":
					if string(raw) == "null" || string(raw) == "[]" {
						return true
					}
				case "found":
					if string(raw) == "false" {
						return true
					}
				}
			}
		}
	}
	return containsCue(s, "not found", "not_found", "no results", "no matches", "no files", "не найден", "ничего не нашёл", "ничего не нашел")
}

func auxiliaryTool(name, field, description string) toolDef {
	schema, _ := json.Marshal(objectSchema(toolSchema{field: toolSchema{"type": "string", "minLength": 1}}, field))
	return toolDef{Type: "function", Function: toolFunction{Name: name, Description: description, Parameters: schema}}
}

var webTool = auxiliaryTool("web_search", "query", "Public terms only")
var thinkTool = auxiliaryTool("think_deeper", "reason", "Plan once")

func stepPrompt(history []chatMessage, failed, chatOnly, limitReached bool) []chatMessage {
	if len(history) == 0 {
		return history
	}
	hint := ""
	if chatOnly {
		hint += " PC tools disabled."
	}
	if limitReached {
		hint += " Tool step limit reached; tools are now disabled. Summarize everything you already found clearly and concisely for the user, note what was not checked yet, and offer concrete next steps."
	} else if failed {
		hint += " Find a different solution. Do not repeat an action. Refresh stale observations before use."
	}
	if hint == "" {
		return history
	}
	msgs := slices.Clone(history)
	i := len(msgs) - 1
	if msgs[i].Role == "tool" {
		msgs[i].Content = toolEnvelope(msgs[i].Content, "", hint)
	} else if msgs[i].Role == "user" {
		msgs[i].Content += "\n" + hint
	}
	return msgs
}

func (a localAction) sameTarget(b localAction) bool {
	return a.kind == b.kind && a.text == b.text && strings.EqualFold(a.path, b.path) && a.hwnd == b.hwnd
}

// actionKey includes canonical JSON, including the cursor when supplied.
// A mutation starts a new task version, even if the arguments are identical.
type toolCycles struct {
	taskVersion uint64
	visits      map[string]uint8
}

func (c *toolCycles) advance() { c.taskVersion++; clear(c.visits) }
func (c *toolCycles) allow(key string) bool {
	if c.visits == nil {
		c.visits = make(map[string]uint8)
	}
	if c.visits[key] >= 2 {
		return false
	}
	c.visits[key]++
	return true
}
