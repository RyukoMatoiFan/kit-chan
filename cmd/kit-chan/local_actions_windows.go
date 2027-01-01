package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var errWindowGone = errors.New("window no longer available")

func (p *uiaWorkerPool) focusWindow(h uintptr, pid uint32) error {
	err := p.bringSafeWindowToFront(h, pid)
	if errors.Is(err, errNoTargetWindow) {
		if w, ok := p.window(h); !ok || w.pid != pid {
			return errWindowGone
		}
	}
	return err
}

func practicalToolDefs() []toolDef {
	str := toolSchema{"type": "string", "minLength": 1}
	defs := []toolDef{appToolDef()}
	add := func(name, desc string, props toolSchema, required ...string) {
		schema, _ := json.Marshal(objectSchema(props, required...))
		defs = append(defs, toolDef{Type: "function", Function: toolFunction{Name: name, Description: desc, Parameters: schema}})
	}
	add("find_recent_files", "Filename tokens, mtime", toolSchema{"query": str, "date": toolSchema{"type": "string", "enum": []string{"today", "week", "any"}}, "type": toolSchema{"type": "string", "enum": []string{"documents", "photos", "pdf"}}})
	add("read_document", "PDF/DOCX/XLSX; OCR by consent", toolSchema{"path": str}, "path")
	add("check_scam_signals", "Local verdict; browser checks URL", toolSchema{"text": str, "browser": toolSchema{"type": "boolean"}})
	return defs
}

// Never serialized or reconstructed from chat text. An ID is usable only on
// the most recent executor bubble, in this window and session.
type localAction struct {
	turn                             *undoTurn
	search                           *fsArguments
	label, kind, path, text, session string
	digest                           [32]byte
	hwnd                             uintptr
	pid                              uint32
	folderOnly                       bool
}

func friendlyFolderName(path string) string {
	base := displayLiteral(path)
	if i18n.Language() == "ru" {
		switch strings.ToLower(strings.TrimSpace(base)) {
		case "desktop":
			return "Рабочий стол"
		case "downloads":
			return "Загрузки"
		case "documents":
			return "Документы"
		case "pictures":
			return "Изображения"
		}
	}
	return base
}

func revealAction(path string, directory bool) localAction {
	if directory {
		return localAction{label: T("recent.open_folder") + " · " + cleanButtonLabel(friendlyFolderName(filepath.Base(path))), kind: "reveal", path: path}
	}
	return localAction{label: T("recent.show") + " · " + cleanButtonLabel(filepath.Base(path)), kind: "reveal", path: path}
}

func fileActions(path string) []localAction {
	name := " · " + cleanButtonLabel(filepath.Base(path))
	a := []localAction{{label: T("recent.show") + name, kind: "reveal", path: path}}
	if canOpenDocument(path) {
		a = append(a, localAction{label: T("doc.open") + name, kind: "open", path: path})
	}
	return a
}
func (c *chatWindow) issueLocal(a localAction) replyChoice {
	id, err := newTurnID()
	if err != nil {
		return replyChoice{}
	}
	id = "local:" + id
	if c.capabilities == nil {
		c.capabilities = map[string]localAction{}
	}
	a.session = c.sessionID
	c.capabilities[id] = a
	return replyChoice{a.label, id}
}
func (a localAction) reusable() bool {
	switch a.kind {
	case "friend_copy", "friend_save", "settings", "reveal", "focus_window", "net", "downloads":
		return true
	}
	return false
}
func (c *chatWindow) consumeLocal(id string) (localAction, bool) {
	a, ok := c.capabilities[id]
	if !a.reusable() || a.session != c.sessionID {
		delete(c.capabilities, id)
	}
	return a, ok && a.session == c.sessionID
}
func (c *chatWindow) localReply(text string, actions []localAction, extra ...replyChoice) {
	c.replyWithActions(true, text, actions, extra...)
}
func (c *chatWindow) replyWithActions(local bool, text string, actions []localAction, extra ...replyChoice) {
	// Attach after appendKit clears previous choices. Local text is literal,
	// never parsed as model markers or added to model history.
	streaming := c.streamEntryID != 0
	c.clearChoices()
	if c.streamEntryID != 0 {
		c.finishStream(text, replyChoice{})
	} else {
		c.appendKit(text)
	}
	i := c.latestKit()
	c.entries[i].localOnly = local
	c.entries[i].choices = nil
	for _, a := range actions {
		if ch := c.issueLocal(a); ch.Action != "" {
			c.entries[i].choices = append(c.entries[i].choices, ch)
		}
	}
	for _, ch := range extra {
		if len(c.entries[i].choices) >= 5 {
			break
		}
		c.entries[i].choices = append(c.entries[i].choices, ch)
	}
	c.transcript.update(i)
	c.fitWindow()
	if !streaming {
		c.scrollEnd()
	}
}
func (c *chatWindow) clearLocal() {
	c.localSeq++
	c.capabilities = nil
	c.refineSearch = false
	c.closePlayBar()
	c.play = playbook{}
}
func (c *chatWindow) localPolicy() policyOptions {
	if c.runner != nil && c.runner.engine != nil {
		return c.runner.engine.view().Policy.resolved()
	}
	return policyOptions{KnownFolders: []string{}, DisableRegistrySyncScan: true}
}
func (a localAction) openFile(p policyOptions, hwnd uintptr) error {
	pin, err := p.resolved().pinUser(a.path, opRead, false)
	if err != nil {
		return err
	}
	defer pin.close()
	return a.openPinned(pin, hwnd)
}

func (a localAction) openPinned(pin *pinnedTarget, hwnd uintptr) error {
	if pin.id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		if a.kind == "reveal" {
			return openFolderInExplorer(hwnd, pin.path)
		}
		return errPolicyDenied
	}
	switch a.kind {
	case "reveal":
		if a.folderOnly {
			return errPolicyDenied
		}
		return shellReveal(pin.path)
	case "open":
		if canOpenDocument(pin.path) {
			return shellOpen(hwnd, pin.path)
		}
	}
	return errPolicyDenied
}

func (c *chatWindow) localStarter(hit int) bool {
	if hit != welcomeStarterFiles && hit != welcomeStarterFamily && hit != welcomeStarterScam && hit != welcomeStarterPCHelp {
		return false
	}
	if c.keyOpen {
		c.closeKeyPanel()
	}
	c.localSeq++
	text := strings.TrimSpace(getWindowText(c.hInput))
	switch hit {
	case welcomeStarterPCHelp:
		c.choosePlay()
	case welcomeStarterFamily:
		c.familyReport(text)
	case welcomeStarterFiles:
		c.localProblem = T("start.find")
		c.searchLocal(fsArguments{Query: text})
	case welcomeStarterScam:
		c.localProblem = T("start.scam")
		c.backgroundLocal("status.window", func() func() {
			result, actions := scamResult(context.Background(), text, text == "")
			return func() {
				c.localProblem += "\n" + result
				c.localReply(result, append(actions, localAction{label: T("scam.again"), kind: "check"}))
			}
		})
	}
	return true
}
func (c *chatWindow) searchLocal(a fsArguments) {
	if c.runner == nil || c.runner.engine == nil {
		c.appendError(T("confirm.failed"))
		return
	}
	engine := c.runner.engine.view()
	c.backgroundLocal("status.files", func() func() {
		text, actions, err := recentResult(context.Background(), &engine, a)
		return func() {
			if err != nil {
				c.appendError(T("confirm.failed"))
				return
			}
			if len(actions) != 1 || (actions[0].kind != "continue_search" && actions[0].kind != "refine_search") {
				actions = append(actions, localAction{label: T("recent.again"), kind: "search"})
			}
			c.localReply(text, actions)
		}
	})
}
func (c *chatWindow) performLocal(a localAction) {
	var err error
	switch a.kind {
	case "folder_find", "folder_sort":
		if checkPathPolicy(c.localPolicy(), undoOpSpec{Kind: opRead, SrcPath: a.path}) != nil {
			c.offerFolder(a.path, nil)
			return
		}
		p := c.localPolicy()
		name := displayLogicalPath(p, a.path)
		for _, b := range folderBindings(p) {
			if strings.EqualFold(b.Root, a.path) && strings.EqualFold(resolveUserPath(p, b.Alias), a.path) {
				name = b.Alias
				break
			}
		}
		c.setInputText(a.label + " «" + name + "» " + getWindowText(c.hInput))
		setFocus(c.hInput)
	case "refine_search":
		c.refineSearch = true
		c.appendMeta(T("recent.refine"))
		setFocus(c.hInput)
	case "continue_search":
		c.searchLocal(*a.search)
	case "launch_app":
		c.offerApp(a.text, true)
	case "shared_code":
		c.localReply(T("scam.emergency"), nil)
	case "restore":
		c.restore(a.turn)
	case "settings":
		err = executeWhitelistedSettingsAction(c.hwnd, a.text)
	case "focus_window":
		pool := &screenWorkers
		if c.runner != nil && c.runner.ui != nil {
			pool = c.runner.ui.pool
		}
		err = pool.focusWindow(a.hwnd, a.pid)
	case "open", "reveal":
		err = a.openFile(c.localPolicy(), c.hwnd)
	case "scan":
		p := c.localPolicy()
		c.localSeq++
		seq := c.localSeq
		go func() {
			pages, err := a.render(p)
			runOnUI(c.hwnd, func() {
				if seq == c.localSeq && !c.busy {
					if err != nil || c.preview(pages) != nil {
						c.appendError(T("doc.failed"))
						c.fitWindow()
					}
				}
			})
		}()
	case "family":
		c.familyReport(a.text)
	case "friend_copy", "friend_save":
		c.friendAction(a)
	case "copy", "save", "snapshot":
		err = c.reportAction(a)
		if a.kind == "snapshot" && err != nil {
			c.captureFailure(err)
			return
		}
	case "search":
		c.localStarter(welcomeStarterFiles)
	case "check":
		c.localStarter(welcomeStarterScam)
	case "play":
		c.startPlay(a.text)
	case "resume":
		c.showPlayStep()
	case "next":
		c.advancePlay(coachDone)
	case "stop":
		c.advancePlay(coachStop)
	case "net":
		c.runSafeAction(actionCheckNet)
	case "downloads":
		c.showRecentDownloadsAction()
	case "large":
		c.setLargeText(true)
		if c.mascot != nil && c.mascot.onLargeTextToggle != nil {
			c.mascot.onLargeTextToggle(true)
		}
	default:
		err = errToolArgs
	}
	if err != nil {
		if errors.Is(err, errPrivacyBlocked) {
			c.appendError(T(privacyReasonKey(err)))
		} else if msg := humanError(err); msg != "" {
			c.appendError(msg)
		} else {
			c.appendError(T("confirm.failed"))
		}
	}
	c.fitWindow()
}

func (c *chatWindow) showRecentDownloadsAction() {
	p := c.localPolicy()
	dir := resolveUserPath(p, "Downloads")
	pin, err := p.pinUser(dir, opRead, false)
	if err != nil {
		c.appendError(T("agent.file_denied"))
		return
	}
	defer pin.close()
	items, err := listRecentDownloads(dir, 10)
	if err != nil || len(items) == 0 {
		c.appendMeta(T("recent.empty"))
		c.fitWindow()
		return
	}
	var actions []localAction
	for _, it := range items {
		if p.allowed(it.Path) && validLocalPath(it.Path) && filepath.Dir(it.Path) == dir {
			actions = append(actions, fileActions(it.Path)[0])
		}
	}
	c.localReply(T("pchelp.downloads_header"), actions)
}

// Capture all window state before dispatch. Only the returned closure may
// touch the window, after checking ownership on the UI thread.
func (c *chatWindow) backgroundLocal(status string, work func() func()) {
	c.localSeq++
	gen, h := c.localSeq, c.hwnd
	id := c.addEntry(eMeta, T(status))
	c.fitWindow()
	finish := func(apply func()) {
		runOnUI(h, func() {
			for i := range c.entries {
				if c.entries[i].id == id {
					c.entries = append(c.entries[:i], c.entries[i+1:]...)
					c.transcript.update(i)
					break
				}
			}
			if gen == c.localSeq && !c.busy && !c.inPanel() {
				apply()
			}
			c.fitWindow()
		})
	}
	store := c.friendStore()
	go func() {
		defer recoverPanic(store, "local", func(code, note string) {
			finish(func() { c.showFriendNote(code, "", note) })
		})
		finish(work())
	}()
}

// Only direct user requests may start local playbooks. Never interpret model
// choices, attachments, or arbitrary mentions of a file as commands.
func localTask(text string) string {
	if strings.EqualFold(text, T("start.find")) {
		return "files"
	}
	if _, ok := simpleFileRequest(text); ok {
		return "files"
	}
	task := detectTask(text).intent
	if task == "" && (containsCue(commandText(text), "документ", "document") || quotedFragment.MatchString(text)) && containsCue(commandText(text), "найди ", "поищи ", "где ", "find ", "search ", "where is ", "where's ") {
		return "files"
	}
	return task
}

func localFileQuery(text string) string {
	if strings.EqualFold(text, T("start.find")) {
		return ""
	}
	if q := quotedFragment.FindString(text); q != "" {
		r := []rune(q)
		return strings.TrimSpace(string(r[1 : len(r)-1]))
	}
	const sep = " \t\r\n:;,!?«»\""
	text = strings.Trim(text, sep)
	for text != "" {
		i := strings.IndexAny(text, sep)
		if i < 0 {
			i = len(text)
		}
		switch strings.ToLower(text[:i]) {
		case "найди", "поищи", "где", "мой", "моя", "мои", "файл", "файлы", "документ", "документы", "скачанный", "скачанные", "недавние", "недавний", "недавнюю", "последний", "последнюю", "свежий", "find", "search", "for", "where", "is", "where's", "my", "recent", "downloaded", "file", "files", "document", "documents":
			text = strings.TrimLeft(text[i:], sep)
		default:
			return text
		}
	}
	return ""
}

func localScamBody(text string) string {
	lower := strings.ToLower(text)
	for _, cue := range []string{"проверь сообщение на обман", "это не обман", "это обман", "check for scam", "is this a scam"} {
		if strings.HasPrefix(lower, cue) {
			return strings.TrimLeft(string([]rune(text)[len([]rune(cue)):]), " ?:.!\r\n")
		}
	}
	return text
}

func cancelCommand(text string) bool {
	s := strings.Trim(strings.ToLower(commandText(text)), " \t\r\n.,!?")
	switch s {
	case "отмена", "отмени", "отмени поиск", "не надо", "не надо искать", "не нужно", "не ищи", "передумала", "передумал", "я передумала", "я передумал", "стоп", "cancel", "stop", "never mind", "nevermind":
		return true
	}
	return false
}

func searchRefinement(text string) bool {
	s := strings.TrimSpace(strings.ToLower(commandText(text)))
	if text == "" || cancelCommand(text) || strings.HasSuffix(s, "?") {
		return false
	}
	if task := localTask(text); task != "" && (task != "files" || containsCue(s, "найди", "поищи ", "где ", "find ", "search ", "where ")) {
		return false
	}
	for _, prefix := range []string{"другая тема", "смена темы", "смени тему", "сменить тему", "давай сменим тему", "сменим тему", "давай о другом", "другой вопрос", "теперь ", "как ", "что ", "расскажи ", "открой ", "объясни ", "new topic", "how ", "what ", "open "} {
		if strings.HasPrefix(s, prefix) {
			return false
		}
	}
	return true
}

func (c *chatWindow) localRequest(text string) bool {
	if cancelCommand(text) {
		return true
	}
	if c.modes.pcDisabled || c.runner == nil || c.coach != nil {
		return false
	}
	if c.refineSearch && searchRefinement(text) {
		return true
	}
	task := localTask(text)
	if task == "files" && !strings.EqualFold(text, T("start.find")) {
		if _, ok := simpleFileRequest(text); !ok {
			return false
		}
		if lostCue.MatchString(commandText(text)) {
			return false
		}
	}
	text = commandText(text)
	switch task {
	case "files":
		if !strings.EqualFold(text, T("start.find")) && !containsCue(text, "найди", "поищи ", "где ", "find ", "search ", "where is", "where's") {
			return false
		}
	case "scam", "open_app":
	default:
		if newPlaybook(task).step() == "" || !containsCue(text, "нет ", "пропал", "не работа", "не печата", "мало ", "законч", "не слыш", "не подключ", "крупнее", "побольше", "увеличь", "no ", "not working", "larger text", "bigger font", "low disk") {
			return false
		}
	}
	return true
}
func (c *chatWindow) routeLocal(text string) bool {
	if cancelCommand(text) {
		c.refineSearch = false
		setWindowText(c.hInput, "")
		c.appendYou(text)
		c.appendMeta(T("chat.cancelled"))
		return true
	}
	if c.refineSearch && text != "" && !searchRefinement(text) {
		c.refineSearch = false
	}
	if !c.localRequest(text) {
		return false
	}
	task := localTask(text)
	if c.keyOpen {
		c.closeKeyPanel()
	}
	c.localSeq++
	c.coachFeedback = ""
	c.followupMode = false
	c.appendYou(text)
	setWindowText(c.hInput, "")
	if c.refineSearch {
		c.refineSearch = false
		if quotedFragment.MatchString(text) {
			text = localFileQuery(text)
		}
		c.searchLocal(fsArguments{Query: text, searchBudget: 16 * maxSearchEntries})
		return true
	}
	switch task {
	case "files":
		a, _ := simpleFileRequest(text)
		c.searchLocal(a)
	case "open_app":
		c.offerApp(requestedApp(commandText(text)), false)
	case "scam":
		body := localScamBody(text)
		setWindowText(c.hInput, strings.TrimSpace(body))
		c.localStarter(welcomeStarterScam)
		setWindowText(c.hInput, "")
	default:
		c.startPlay(task)
	}
	return true
}

func cloudActions(dir string) []localAction {
	return []localAction{{label: T("guard.show_folder"), kind: "reveal", path: dir, folderOnly: true}, {label: T("start.family"), kind: "family", text: T("guard.sync")}}
}

var fileNoun = regexp.MustCompile(`^(?:договор|отчет|акт|счет|справк|паспорт)[а-я]*$`)
var filePrefix = regexp.MustCompile(`^(?:найди|поищи|где|find|search for|where is|where's)\s+`)
var moreThanSearch = regexp.MustCompile(`(?i)(?:^|\s)(и|или|затем|потом|что|как|почему|сколько|где|объясни|открой|удали|покажи|прочитай|измени|переименуй|перемести|сравни|and|then|or|what|how|open|edit|delete)(?:\s|$)`)

func simpleFileRequest(text string) (fsArguments, bool) {
	cmd := strings.ToLower(strings.TrimSpace(commandText(text)))
	rest := strings.TrimSpace(filePrefix.ReplaceAllString(cmd+" ", ""))
	if rest == cmd || strings.ContainsAny(strings.TrimRight(rest, "?!"), ",;:!?\n") || moreThanSearch.MatchString(rest) || hereCue.MatchString(cmd) || clipboardCue.MatchString(cmd) {
		return fsArguments{}, false
	}
	if quotedFragment.MatchString(text) {
		other := strings.TrimSpace(localFileQuery(cmd))
		if other != "" && other != "пожалуйста" && other != "please" {
			return fsArguments{}, false
		}
	}
	if len(quotedFragment.FindAllString(text, 2)) > 1 {
		return fsArguments{}, false
	}
	q := strings.TrimRight(localFileQuery(text), "?!")
	subject, _, _ := searchDates(q, time.Now())
	if !quotedFragment.MatchString(text) && !containsCue(cmd, "файл", "документ", "file", "document", "скачан", "download", "недавн", "recent") && categoryExtensions(strings.Fields(subject + " _")[0]) == "" && filepath.Ext(q) == "" {
		known := false
		for _, v := range searchVariants(subject) {
			if fileNoun.MatchString(v) {
				known = true
				break
			}
		}
		if !known {
			return fsArguments{}, false
		}
	}
	a := fsArguments{Query: q}
	if containsCue(cmd, "документ") {
		a.Query = strings.TrimSpace("документ " + q)
	} else if containsCue(cmd, "document") {
		a.Type = "documents"
	}
	return a, true
}

func (r *agentRunner) uniqueFile(ctx context.Context, req agentRequest) (string, []localAction) {
	if r.engine == nil || req.ChoiceOrigin || req.Modes.pcDisabled || len(req.ScreenJPEG) > 0 || req.CoachDifferent || strings.Contains(req.UserText, "<<FILE ") {
		return "", nil
	}
	a, ok := simpleFileRequest(req.UserText)
	if !ok || a.Query == "" && a.Type == "" {
		return "", nil
	}
	limited, cancel := context.WithTimeout(ctx, 85*time.Millisecond)
	defer cancel()
	a.quick = true
	var coverage SearchCoverage
	files, err := scanRecent(limited, r.engine, a, time.Now(), os.Open, &coverage)
	if err != nil || !coverage.Complete || len(files) != 1 {
		return "", nil
	}
	path := files[0].path
	return T("recent.found") + " " + displayLiteral(displayLogicalPath(r.engine.view().Policy, path)), fileActions(path)
}
