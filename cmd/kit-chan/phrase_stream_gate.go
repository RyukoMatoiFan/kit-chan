//go:build windows

package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PhraseStreamGate emits replacement snapshots, never suffixes. One instance
// belongs to one completion. Final delivery belongs to the turn owner.
type PhraseStreamGate struct {
	emit    func(string)
	raw     strings.Builder
	shown   int
	blocked bool
	last    string
}

func (g *PhraseStreamGate) Push(delta string) {
	if g.blocked || delta == "" {
		return
	}
	g.raw.WriteString(delta)
	s := g.raw.String()
	if !utf8.ValidString(s) {
		return
	}
	if dangerousReply(s) {
		g.blocked = true
		g.publish(T("scam.caution"))
		return
	}
	if g.emit == nil || commandMarker.MatchString(adviceFormatting.Replace(s)) {
		return
	}
	// A trailing token may still become a marker, URL, decimal or filename.
	// Wait for whitespace lookahead, including across chunk boundaries.
	end := 0
	code := 0
	for i := 0; i < len(s); {
		if s[i] == '`' {
			n := 1
			for i+n < len(s) && s[i+n] == '`' {
				n++
			}
			if code == 0 {
				code = n
			} else if n >= code {
				code = 0
			}
			i += n
			continue
		}
		if code == 0 {
			switch s[i] {
			case '\n':
				end = i + 1
			case '.', '!', '?':
				if i+1 < len(s) {
					r, _ := utf8.DecodeRuneInString(s[i+1:])
					if unicode.IsSpace(r) {
						end = i + 1
					}
				}
			}
		}
		i++
	}
	if code != 0 || end <= g.shown {
		return
	}
	tail := strings.ToLower(strings.TrimSpace(s[end:]))
	if i := strings.LastIndexFunc(tail, unicode.IsSpace); i >= 0 {
		tail = strings.TrimSpace(tail[i:])
	}
	if tail != "" {
		for _, m := range []string{"win+r", "cmd", "powershell", "pwsh", "regedit", "diskpart", "anydesk", "rustdesk", "teamviewer", "отключи антивирус", "код из смс"} {
			if strings.HasPrefix(m, tail) {
				return
			}
		}
	}
	g.shown = end
	preview := markdownReply(RedactOutgoingText(s[:end]))
	if dangerousReply(preview) || dangerousReply(visibleReply(preview)) {
		g.blocked = true
		g.publish(T("scam.caution"))
		return
	}
	g.publish(preview)
}

func (g *PhraseStreamGate) publish(s string) {
	if s != "" && s != g.last {
		g.last = s
		if g.emit != nil {
			g.emit(s)
		}
	}
}

func (g *PhraseStreamGate) result(text string, err error) string {
	if g.blocked {
		return T("scam.caution")
	}
	if err != nil {
		return g.last
	}
	if dangerousReply(text) || dangerousReply(visibleReply(text)) {
		return T("scam.caution")
	}
	return RedactOutgoingText(text)
}

// Use executor-owned fields only. Never display raw observations or arguments.
func localFact(name string, m chatMessage) string {
	switch name {
	case "find_files", "find_recent_files":
		var data struct{ Paths []string }
		_ = json.Unmarshal([]byte(m.Content), &data)
		for _, a := range m.localActions {
			if a.kind == "reveal" && !a.folderOnly {
				data.Paths = append(data.Paths, a.path)
			}
		}
		if len(data.Paths) > 0 {
			base := cleanButtonLabel(filepath.Base(data.Paths[0]))
			if base != "" && !commandMarker.MatchString(base) && !dangerousReply(base) && !strings.ContainsAny(base, "[]`\r\n") {
				return T("recent.found") + " · " + RedactOutgoingText(base)
			}
		}
	case "read_document", "read_text_file", "list_folder", "list_open_windows", "inspect_active_window", "pc_diagnostics", "highlight_ui_element":
		return T("fact.checked")
	}
	return ""
}
