//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"

	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const maxToolText = 200 << 10
const maxSearchEntries = 4096
const maxSearchResults = 200

var errOutsideScope = errors.New("target outside user request")

// Only native input can supply these fields. Never parse attached document
// envelopes, OCR text, tool arguments or model-written choice labels as scope.
type mutationScope struct {
	text            string
	selected, shown []string
}

var scopeTerms = regexp.MustCompile(`"([^"]+)"|«([^»]+)»|[^\s,;"«»]+`)

func (s mutationScope) allows(p policyOptions, a fsArguments) bool {
	roots := append([]string(nil), s.selected...)
	bindings := folderBindings(p)
	exact := make(map[string]bool)
	bare := make(map[string]bool)
	for _, term := range scopeTerms.FindAllString(s.text, -1) {
		name := strings.Trim(strings.Trim(term, ".,;!?"), "\"«»")
		if name == "" {
			continue
		}
		// Do not let an alias followed by traversal expand into a broader root.
		if _, rest, ok := strings.Cut(strings.ReplaceAll(name, "/", `\`), `\`); ok && !safeRelativeSubpath(strings.TrimRight(rest, `\`)) {
			continue
		}
		path := resolveUserPath(p, name)
		if validLocalPath(path) {
			roots = append(roots, path)
			continue
		}
		if strings.ContainsAny(name, `\/:*?<>|`) {
			continue
		}
		bare[strings.ToLower(name)] = true
		// A bare name identifies a direct child, never an arbitrary recursive
		// match. A nested result has to have been shown by the native UI.
		for _, b := range bindings {
			child := filepath.Join(b.Root, name)
			if filepath.Ext(name) != "" || strings.HasPrefix(term, "\"") || strings.HasPrefix(term, "«") {
				roots = append(roots, child)
			} else {
				// An unquoted extensionless name only binds an exact child.
				exact[strings.ToLower(child)] = true
			}
		}
		for _, shown := range s.shown {
			if strings.EqualFold(name, filepath.Base(shown)) {
				roots = append(roots, shown)
			}
		}
	}
	allowed := func(path string) bool {
		if !validLocalPath(path) {
			return false
		}
		if exact[strings.ToLower(path)] {
			return true
		}
		for _, root := range roots {
			if validLocalPath(root) && len(root) > 3 && insidePath(path, root) {
				return true
			}
		}
		return false
	}
	if a.Path != "" && !allowed(a.Path) {
		return false
	}
	for _, path := range a.Paths {
		if !allowed(path) {
			return false
		}
	}
	for _, move := range a.Moves {
		if !allowed(move.From) {
			return false
		}
		if allowed(move.To) {
			continue
		}
		// A bare destination binds only this exact sibling, never other operations.
		dir := filepath.Dir(move.From)
		if !validLocalPath(move.To) || !p.allowed(dir) || !strings.EqualFold(dir, filepath.Dir(move.To)) || !bare[strings.ToLower(filepath.Base(move.To))] {
			return false
		}
	}
	return true
}

var errToolArgs = errors.New("invalid file tool arguments")

// Progress gets only known logical roots, never a path or arbitrary model text.
func isTablePath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".xlsx" || ext == ".csv"
}

func describeStep(call toolCall) stepEvent {
	ev := stepEvent{Phase: "started", Operation: call.Function.Name}
	var a fsArguments
	if json.Unmarshal([]byte(call.Function.Arguments), &a) != nil {
		return ev
	}
	path := a.Path
	switch ev.Operation {
	case "move_or_rename_files":
		ev.Count = len(a.Moves)
		if ev.Count > 0 {
			path = a.Moves[0].From
		}
	case "quarantine_files":
		ev.Count = len(a.Paths)
		if ev.Count > 0 {
			path = a.Paths[0]
		}
	case "read_document", "read_text_file":
		ev.Table = isTablePath(path)
		ev.Count = 1
	case "edit_text_file", "create_folder", "create_file":
		ev.Count = 1
	}
	root, _, _ := strings.Cut(strings.ReplaceAll(path, "/", "\\"), "\\")
	switch root {
	case "Downloads", "Pictures", "Documents", "Desktop":
		ev.Name = root
	}
	return ev
}

type fsTools struct {
	ui       *uiTools
	Engine   *undoEngine
	Endpoint string // trusted configuration, never supplied by a tool call
}

type fileMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type searchHooks struct {
	fullScan  bool
	beforePin func(string)
}

func (h *searchHooks) skip(entry os.DirEntry, reject func(time.Time) bool) bool {
	if h != nil && h.fullScan {
		return false
	}
	modified, ordinary := ordinaryLeaf(entry)
	return ordinary && reject(modified)
}
func (a fsArguments) pinLeaf(p policyOptions, path string) (*pinnedTarget, error) {
	if a.hooks != nil && a.hooks.beforePin != nil {
		a.hooks.beforePin(path)
	}
	return p.pinUser(path, opRead, false)
}

type fsArguments struct {
	hooks             *searchHooks
	App               string
	searchBudget      int
	quick             bool
	Largest           bool `json:"-"`
	Query, Date, Type string
	Browser           bool
	Path              string
	Pattern           string
	Depth             int
	Moves             []fileMove
	Paths             []string
	Text              string
	Network           bool
	Action, Label     string
	WindowID          string `json:"window_id"`
	Execute           bool
}

type fsSuggestion struct{ Action, Path string }

func (s fsSuggestion) validate(p policyOptions) error {
	if s.Action == "reveal_file" || s.Action == "open_folder" {
		p = p.resolved()
		target := resolveUserPath(p, s.Path)
		if checkPathPolicy(p, undoOpSpec{Kind: opRead, SrcPath: target}) != nil {
			return wrapPrivacyError("agent.file_denied")
		}
		return nil
	}
	spec, ok := safeActionWhitelist[s.Action]
	if !ok || s.Path != "" || !strings.HasPrefix(spec.SettingsURI, "ms-settings:") {
		return errPolicyDenied
	}
	return nil
}

// Only the UI's explicit confirmation handler should call this method.
func (s fsSuggestion) confirm(p policyOptions, hwnd uintptr) error {
	if err := s.validate(p); err != nil {
		return err
	}
	if s.Action == "reveal_file" || s.Action == "open_folder" {
		return errPolicyDenied
	}
	return executeWhitelistedSettingsAction(hwnd, s.Action)
}

type toolSchema map[string]any

func objectSchema(props toolSchema, required ...string) toolSchema {
	if required == nil {
		required = []string{}
	}
	return toolSchema{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

func harnessFSToolDefs() []toolDef {
	str := toolSchema{"type": "string", "minLength": 1}
	move := objectSchema(toolSchema{"from": str, "to": str}, "from", "to")
	array := func(item toolSchema) toolSchema {
		return toolSchema{"type": "array", "minItems": 1, "maxItems": maxBatchFiles, "items": item}
	}
	var defs []toolDef
	add := func(name, desc string, props toolSchema, required ...string) {
		schema, _ := json.Marshal(objectSchema(props, required...))
		defs = append(defs, toolDef{Type: "function", Function: toolFunction{Name: name, Description: desc, Parameters: schema}})
	}
	add("list_allowed_folders", "Use logical roots, never guess user", toolSchema{})
	add("list_folder", "80 entries; no repeat", toolSchema{"path": str}, "path")
	add("find_files", "Globs split by ;", toolSchema{"path": str, "pattern": str, "depth": toolSchema{"type": "integer", "minimum": 0, "maximum": 4}}, "path", "pattern")
	add("read_text_file", "UTF-8, 200 KiB", toolSchema{"path": str}, "path")
	add("create_folder", "Existing parent", toolSchema{"path": str}, "path")
	add("move_or_rename_files", "No overwrite", toolSchema{"moves": array(move)}, "moves")
	add("quarantine_files", "Undoable delete", toolSchema{"paths": array(str)}, "paths")
	add("create_file", "New UTF-8 only", toolSchema{"path": str, "text": toolSchema{"type": "string", "maxLength": maxToolText}}, "path", "text")
	add("edit_text_file", "Keep BOM/EOL", toolSchema{"path": str, "text": toolSchema{"type": "string", "maxLength": maxToolText}}, "path", "text")
	add("pc_diagnostics", "Network opt-in", toolSchema{"network": toolSchema{"type": "boolean"}})
	ids := []string{"open_folder", "reveal_file", "focus_window"}
	for id := range safeActionWhitelist {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	add("suggest_safe_action", "execute=true only for explicit Settings/folder/reveal. Explorer=Desktop. Else queue 4 max; no label/CHOICE. Focus: window_id.", toolSchema{"action": toolSchema{"type": "string", "enum": ids}, "path": str, "window_id": str, "label": toolSchema{"type": "string"}, "execute": toolSchema{"type": "boolean"}}, "action")
	return defs
}

func parseFSArgs(call toolFunction) (fsArguments, error) {
	a := fsArguments{Depth: 4}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(call.Arguments), &fields) != nil || fields == nil {
		return a, errToolArgs
	}
	for _, d := range append(harnessFSToolDefs(), practicalToolDefs()...) {
		if d.Function.Name != call.Name {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage
			Required   []string
		}
		if json.Unmarshal(d.Function.Parameters, &schema) != nil {
			return a, errToolArgs
		}
		for key, v := range fields {
			if schema.Properties[key] == nil || string(v) == "null" || string(v) == "\"\"" && key != "text" && key != "label" {
				return a, errToolArgs
			}
		}
		for _, key := range schema.Required {
			if fields[key] == nil {
				return a, errToolArgs
			}
		}
		dec := json.NewDecoder(strings.NewReader(call.Arguments))
		dec.DisallowUnknownFields()
		if dec.Decode(&a) != nil || a.Depth < 0 || a.Depth > 4 {
			return a, errToolArgs
		}
		return a, nil
	}
	return a, errToolArgs
}

func parseSearchPatterns(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ';' || r == ',' || r == '|'
	})
	var patterns []string
	for _, part := range parts {
		pat := strings.TrimSpace(part)
		if pat == "" {
			continue
		}
		if strings.ContainsAny(pat, "\\/:") {
			return nil, errToolArgs
		}
		if _, err := filepath.Match(pat, ""); err != nil {
			return nil, errToolArgs
		}
		patterns = append(patterns, searchFold(pat))
	}
	if len(patterns) == 0 {
		return nil, errToolArgs
	}
	return patterns, nil
}

func matchesSearchPatterns(patterns []string, name string) bool {
	lower := searchFold(name)
	for _, pat := range patterns {
		if ok, _ := filepath.Match(pat, lower); ok {
			return true
		}
	}
	return false
}

type SearchCoverage struct {
	Complete     bool
	Truncated    bool
	SkippedRoots []string
	SkipReasons  map[string]string
}

func (c *SearchCoverage) skip(root, reason string) {
	c.Complete = false
	if c.SkipReasons == nil {
		c.SkipReasons = map[string]string{}
	}
	if _, ok := c.SkipReasons[root]; !ok {
		c.SkippedRoots = append(c.SkippedRoots, root)
	}
	c.SkipReasons[root] = reason
}
func (c *SearchCoverage) limit() { c.Complete = false; c.Truncated = true }
func (c SearchCoverage) notice() string {
	if c.Complete {
		return ""
	}
	text := T("recent.partial")
	if len(c.SkippedRoots) > 0 {
		text += " " + T("recent.skipped") + " " + displayLiteral(strings.Join(c.SkippedRoots, ", "))
	}
	return text
}

// Windows ReadDir backs Info with WIN32_FIND_DATA. Unknown entries and
// reparse points must still go through the full policy check.
func ordinaryLeaf(e os.DirEntry) (time.Time, bool) {
	if e.Type() != 0 {
		return time.Time{}, false
	}
	info, err := e.Info()
	if err != nil || !info.Mode().IsRegular() || info.Size() < 0 {
		return time.Time{}, false
	}
	attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return info.ModTime(), ok && attrs.FileAttributes&(syscall.FILE_ATTRIBUTE_DIRECTORY|syscall.FILE_ATTRIBUTE_REPARSE_POINT|0x40) == 0
}

func searchAllowed(ctx context.Context, p policyOptions, a fsArguments) (string, error) {
	raw, since, until := searchDates(a.Pattern, time.Now())
	if raw == "" && !since.IsZero() {
		raw = "*"
	}
	inRange := func(t time.Time) bool { return since.IsZero() || !t.Before(since) && !t.After(until) }
	patterns, err := parseSearchPatterns(raw)
	if err != nil {
		return "", err
	}
	var results, fallback []string
	coverage := SearchCoverage{Complete: true}
	var alternatives []string
	var direct []string
	for _, pat := range patterns {
		if exts := categoryExtensions(strings.Trim(pat, "*")); exts != "" {
			for _, ext := range strings.Fields(exts) {
				direct = append(direct, "*"+ext)
			}
			continue
		}
		direct = append(direct, pat)
		if !strings.ContainsAny(pat, "[]") {
			alternatives = append(alternatives, searchVariants(pat)[1:]...)
		}
	}
	patterns = direct
	match := func(name string) bool {
		return matchesSearchPatterns(patterns, name) || matchesSearchPatterns(alternatives, name)
	}
	budget := maxSearchEntries
	type searchNode struct {
		path  string
		depth int
	}
	queue := []searchNode{{path: a.Path, depth: a.Depth}}
	for idx := 0; idx < len(queue) && budget > 0 && len(results) < maxSearchResults; idx++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		node := queue[idx]
		isRoot := idx == 0
		err := func() error {
			pin, err := p.pinUser(node.path, opRead, false)
			if err != nil {
				return err
			}
			defer pin.close()
			f, err := os.Open(node.path)
			if err != nil {
				return err
			}
			defer f.Close()
			for budget > 0 && len(results) < maxSearchResults {
				entries, err := f.ReadDir(min(budget, 64))
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
				for _, entry := range entries {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					if budget == 0 || len(results) >= maxSearchResults {
						return nil
					}
					budget--
					if len(patterns) > 0 && a.hooks.skip(entry, func(t time.Time) bool { return !match(entry.Name()) || !inRange(t) }) {
						continue
					}
					child := filepath.Join(node.path, entry.Name())
					leaf, err := a.pinLeaf(p, child)
					if err != nil {
						if p.allowed(child) {
							coverage.skip(displayLogicalPath(p, node.path), "inaccessible")
						}
						continue
					}
					dir := leaf.id.Attributes&0x10 != 0
					if !dir && !since.IsZero() {
						info, err := os.Stat(child)
						if err != nil {
							coverage.skip(displayLogicalPath(p, node.path), "stat")
						}
						if err != nil || !inRange(info.ModTime()) {
							leaf.close()
							continue
						}
					}
					leaf.close()
					if len(patterns) == 0 || (!dir && matchesSearchPatterns(patterns, entry.Name())) {
						results = append(results, displayLogicalPath(p, child))
					} else if !dir && matchesSearchPatterns(alternatives, entry.Name()) && len(fallback) < maxSearchResults {
						fallback = append(fallback, displayLogicalPath(p, child))
					}
					if len(patterns) > 0 && dir && node.depth > 0 && budget > 0 {
						queue = append(queue, searchNode{path: child, depth: node.depth - 1})
					}
				}
			}
			return nil
		}()
		if err != nil {
			if ctx.Err() != nil || isRoot && (!validLocalPath(node.path) || !p.allowed(node.path)) {
				return "", err
			}
			coverage.skip(displayLogicalPath(p, node.path), "inaccessible")
		}
	}
	if len(results) == 0 {
		results = fallback
	}
	if budget == 0 || len(results) > 80 {
		coverage.limit()
	}
	data, err := json.Marshal(struct {
		SearchCoverage
		Paths []string
	}{coverage, results[:min(80, len(results))]})
	return string(data), err
}

func readToolText(p policyOptions, path string) (string, error) {
	if err := PrivacyCheckFile(p, path); err != nil {
		return "", err
	}
	pin, err := p.pinUser(path, opRead, false)
	if err != nil {
		return "", err
	}
	defer pin.close()
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxToolText+1))
	if err != nil {
		return "", err
	}
	text, _, err := decodeText(data)
	if len(data) > maxToolText || len(text) > maxToolText || err != nil {
		return "", wrapPrivacyError("agent.file_unreadable")
	}
	return text, nil
}

func (t fsTools) Execute(ctx context.Context, call toolCall) (chatMessage, error) {
	msg := chatMessage{Role: "tool", ToolCallID: call.ID, Name: call.Function.Name}
	if ctx.Err() != nil {
		return msg, ctx.Err()
	}
	a, err := parseFSArgs(call.Function)
	if err != nil {
		return msg, err
	}
	p := t.Engine.view().Policy.resolved()
	resolveArgs(&a, p)

	switch call.Function.Name {
	case "open_app":
		if appByID(a.App) == nil {
			return msg, errToolArgs
		}
		msg.Content, msg.localActions = appOffer(a.App)
	case "find_recent_files":
		var coverage SearchCoverage
		msg.Content, msg.localActions, err = recentReport(ctx, t.Engine, a, &coverage)
		if err == nil {
			data, _ := json.Marshal(struct {
				SearchCoverage
				Text string
			}{coverage, msg.Content})
			msg.Content = string(data)
		}
	case "read_document":
		msg.Content, msg.localActions, err = readDocument(p, a.Path)
	case "check_scam_signals":
		msg.Content, msg.localActions = scamResult(ctx, a.Text, a.Browser || a.Text == "")
		msg.entities = scamEntities{}
		msg.entities.collect(a.Text)
	case "list_allowed_folders":
		data, mErr := json.Marshal(struct {
			Folders []string `json:"folders"`
		}{Folders: allowedFolderAliases(p)})
		msg.Content, err = string(data), mErr
	case "list_folder", "find_files":
		msg.Content, err = searchAllowed(ctx, p, a)
	case "read_text_file":
		msg.Content, err = readToolText(p, a.Path)
	case "create_folder", "move_or_rename_files", "quarantine_files", "create_file", "edit_text_file":
		// Agent mutations go exclusively through the native confirmation handler.
		return msg, errPolicyDenied
	case "pc_diagnostics":
		msg.Content = collectPCDiag().Format()
		if a.Network {
			if t.Endpoint == "" {
				return msg, errToolArgs
			}
			msg.Content += "\n" + runNetDiag(ctx, t.Endpoint).Message
		}
	case "suggest_safe_action":
		msg.Content, msg.localActions, err = t.suggest(ctx, p, a)
	default:
		return msg, errToolArgs
	}
	if err != nil {
		return msg, err
	}
	if untrustedTool(call.Function.Name) {
		if msg.entities == nil {
			msg.entities = scamEntities{}
		}
		msg.entities.collect(msg.Content)
	}
	msg.Content = RedactOutgoingText(msg.Content)
	return msg, nil
}

// Only the runner supplies this state. Missing authority defaults to a button.
type navigationKey struct{}
type turnNavigation struct {
	policy             DataPolicy
	tainted, multiStep bool
	executed           *localAction
}

func cleanButtonLabel(label string) string {
	label = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("[]［］", r) {
			return -1
		}
		return r
	}, RedactOutgoingText(label))
	label = strings.Join(strings.Fields(label), " ")
	r := []rune(label)
	return strings.TrimSpace(string(r[:min(len(r), 48)]))
}

func (t fsTools) suggest(ctx context.Context, p policyOptions, a fsArguments) (string, []localAction, error) {
	if a.Action != "focus_window" && a.WindowID != "" || a.Action != "open_folder" && a.Action != "reveal_file" && a.Path != "" {
		return "", nil, errPolicyDenied
	}
	var button localAction
	var pin *pinnedTarget
	switch a.Action {
	case "open_folder", "reveal_file":
		if a.Path == "" {
			return "", nil, errToolArgs
		}
		var err error
		pin, err = p.pinUser(a.Path, opRead, false)
		if err != nil {
			return "", nil, wrapPrivacyError("agent.file_denied")
		}
		defer pin.close()
		directory := pin.id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0
		if a.Action == "open_folder" && !directory {
			return "", nil, errPolicyDenied
		}
		button = revealAction(a.Path, directory)
		button.folderOnly = a.Action == "open_folder"
	case "focus_window":
		if t.ui == nil {
			return "", nil, errNoTargetWindow
		}
		ref, err := t.ui.lookupWindow(a.WindowID)
		if err != nil {
			return "", nil, err
		}
		button = ref.focusButton()
	case actionCheckNet:
		button = localAction{kind: "net", label: actionLabel(a.Action)}
	case actionDownloads:
		button = localAction{kind: "downloads", label: actionLabel(a.Action)}
	default:
		if err := (fsSuggestion{Action: a.Action}).validate(p); err != nil {
			return "", nil, err
		}
		button = localAction{kind: "settings", text: a.Action, label: actionLabel(a.Action)}
	}
	nav, _ := ctx.Value(navigationKey{}).(*turnNavigation)
	if nav != nil && nav.executed != nil && button.sameTarget(*nav.executed) {
		data, _ := json.Marshal(toolSchema{"already_executed": true, "action": a.Action})
		return string(data), nil, nil
	}
	if a.Execute && safeActionWhitelist[a.Action].Risk != actionElevated && nav != nil && !nav.tainted && !nav.multiStep && nav.executed == nil && (button.kind == "settings" || button.kind == "reveal") {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		var err error
		if button.kind == "settings" {
			err = executeWhitelistedSettingsAction(0, button.text)
		} else {
			err = button.openPinned(pin, 0)
		}
		if err != nil {
			return "", nil, err
		}
		nav.executed = &button
		data, _ := json.Marshal(toolSchema{"executed": true, "action": a.Action, "label": button.label})
		return string(data), nil, nil
	}
	data, _ := json.Marshal(toolSchema{"queued_button": true, "action": a.Action, "reason": "confirmation_required"})
	return string(data), []localAction{button}, nil
}

func resolveArgs(a *fsArguments, p policyOptions) {
	if a.Path != "" {
		a.Path = resolveUserPath(p, a.Path)
	}
	for i := range a.Paths {
		a.Paths[i] = resolveUserPath(p, a.Paths[i])
	}
	for i := range a.Moves {
		a.Moves[i].From = resolveUserPath(p, a.Moves[i].From)
		a.Moves[i].To = resolveUserPath(p, a.Moves[i].To)
	}
}

func mutationOps(name string, p policyOptions, a fsArguments) ([]undoOpSpec, error) {
	var ops []undoOpSpec
	switch name {
	case "create_folder":
		ops = append(ops, undoOpSpec{Kind: opCreateDir, DstPath: a.Path})
	case "move_or_rename_files":
		for _, move := range a.Moves {
			ops = append(ops, undoOpSpec{Kind: opMoveRename, SrcPath: move.From, DstPath: move.To})
		}
	case "quarantine_files":
		for _, path := range a.Paths {
			ops = append(ops, undoOpSpec{Kind: opQuarantine, SrcPath: path})
		}
	case "create_file":
		if len(a.Text) > maxToolText {
			return nil, errBatchLimit
		}
		ops = append(ops, undoOpSpec{Kind: opCreateFile, DstPath: a.Path, NewContent: []byte(a.Text)})
	case "edit_text_file":
		if len(a.Text) > maxToolText {
			return nil, errBatchLimit
		}
		if _, err := readToolText(p, a.Path); err != nil {
			return nil, err
		}
		ops = append(ops, undoOpSpec{Kind: opEditFile, SrcPath: a.Path, NewContent: []byte(a.Text), PreserveNL: true, MaxBytes: maxToolText})
	}
	return ops, nil
}
