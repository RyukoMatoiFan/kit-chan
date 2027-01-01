package main

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

type replyChoice struct{ Label, Action string }

var choiceTag = regexp.MustCompile(`\[\[CHOICE:[^\r\n]*?\]\]`)

func extractChoices(s string) (string, []replyChoice) {
	var choices []replyChoice
	clean := choiceTag.ReplaceAllStringFunc(s, func(tag string) string {
		if len(choices) == 4 {
			return ""
		}
		label, action, _ := strings.Cut(tag[len("[[CHOICE:"):len(tag)-2], "|ACTION:")
		action = strings.TrimSpace(action)
		if isAllowedAction(action) {
			label = actionLabel(action)
		} else {
			action = ""
		}
		label = strings.TrimSpace(label)
		if label == "" || strings.EqualFold(label, T("confirm.yes")) || strings.ContainsRune(label, 0) || !isValidChoiceLabel(label) {
			return ""
		}
		for _, c := range choices {
			if strings.EqualFold(c.Label, label) {
				return ""
			}
		}
		choices = append(choices, replyChoice{label, action})
		return ""
	})
	return strings.TrimSpace(clean), choices
}

func isValidChoiceLabel(label string) bool {
	hasWord := false
	for _, r := range label {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			hasWord = true
			break
		}
	}
	if !hasWord {
		return false
	}
	switch strings.ToLower(label) {
	case "short option 1", "short option 2", "short option 3", "option 1", "option 2":
		return false
	}
	return true
}

// Only the ambiguous prefix is buffered. Once recognized, even a very
// long unfinished marker costs constant space.
type markerStreamFilter struct {
	prefix          string
	inside, closing bool
}

func (f *markerStreamFilter) push(chunk string) string {
	var out strings.Builder
	for i := 0; i < len(chunk); i++ {
		b := chunk[i]
		if f.inside {
			if b == ']' && f.closing {
				f.inside, f.closing = false, false
			} else {
				f.closing = b == ']'
			}
			continue
		}
		if f.prefix == "" && b != '[' {
			out.WriteByte(b)
			continue
		}
		f.prefix += chunk[i : i+1]
		for !strings.HasPrefix("[[ACTION:", f.prefix) && !strings.HasPrefix("[[CHOICE:", f.prefix) {
			out.WriteByte(f.prefix[0])
			f.prefix = f.prefix[1:]
		}
		if f.prefix == "[[ACTION:" || f.prefix == "[[CHOICE:" {
			f.prefix = ""
			f.inside = true
		}
	}
	return out.String()
}

func (f *markerStreamFilter) finish() string {
	tail := f.prefix
	*f = markerStreamFilter{}
	return tail
}

func stripReplyMarkers(s string) string {
	var f markerStreamFilter
	return f.push(s) + f.finish()
}

func visibleReply(s string) string {
	return sanitizePlainReply(stripReplyMarkers(s))
}

func replyCopyText(s string) string {
	clean := stripReplyMarkers(s)
	header, body, ok := strings.Cut(strings.TrimSpace(clean), "\n")
	if !ok || !strings.HasPrefix(header, "```") || strings.Contains(header[3:], "`") {
		return clean
	}
	// Only unwrap a single enclosing block. Separate Markdown blocks are data.
	for rest := body; rest != ""; {
		line, next, more := strings.Cut(rest, "\n")
		if strings.TrimSpace(line) == "```" {
			if more {
				return clean
			}
			content := body[:len(body)-len(rest)]
			return strings.TrimSuffix(strings.TrimSuffix(content, "\n"), "\r")
		}
		rest = next
	}
	return clean
}

func (c *chatWindow) clearChoices() {
	c.dismissFolderGrant()
	c.capabilities = nil
	first := len(c.entries)
	for i := range c.entries {
		if len(c.entries[i].choices) > 0 {
			c.entries[i].choices = nil
			first = min(first, i)
		}
	}
	if first < len(c.entries) {
		c.transcript.update(first)
	}
}

func (c *chatWindow) choiceOwner() int {
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].kind == eKit || len(c.entries[i].choices) > 0 {
			return i
		}
	}
	return -1
}

func (c *chatWindow) latestKit() int {
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].kind == eKit {
			return i
		}
	}
	return -1
}

func (c *chatWindow) onChoiceClick(choice replyChoice) {
	if c.pendingFolderContinuation != nil || c.acceptQuickClick(time.Now()) {
		c.dispatchChoice(choice, c.runSafeAction)
	}
}
func (c *chatWindow) acceptQuickClick(now time.Time) bool {
	if c.busy || c.reading || now.Sub(c.lastQuickClick) < 400*time.Millisecond {
		return false
	}
	c.lastQuickClick = now
	return true
}

func (c *chatWindow) dispatchChoice(choice replyChoice, runAction func(string)) {
	if c.busy || c.reading {
		return
	}
	i := c.choiceOwner()
	if i < 0 || !slices.Contains(c.entries[i].choices, choice) {
		return
	}
	if c.intro.step != 0 {
		c.introChoice(choice.Action)
		return
	}
	if g := c.entries[i].folderGrant; g != nil {
		c.decideFolder(i, g, choice.Action)
		return
	}
	if strings.HasPrefix(choice.Action, "local:") {
		a, ok := c.consumeLocal(choice.Action)
		if ok {
			if !a.reusable() {
				c.clearChoices()
			}
			c.performLocal(a)
		}
		return
	}
	c.clearChoices()
	if op, id, ok := strings.Cut(choice.Action, ":"); ok && (op == "approve" || op == "cancel") {
		c.confirmChoice(id, op == "approve")
		return
	}
	if isAllowedAction(choice.Action) {
		runAction(choice.Action)
		return
	}
	if choice.Label == T("choice.fallback_other") {
		setWindowText(c.hInput, "")
		setFocus(c.hInput)
		return
	}
	c.choiceOrigin = true
	defer func() { c.choiceOrigin = false }()
	setWindowText(c.hInput, choice.Label)
	c.doSend()
}
