//go:build windows

package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

func harnessUIToolDefs() []toolDef {
	list, _ := json.Marshal(objectSchema(toolSchema{}))
	inspect, _ := json.Marshal(objectSchema(toolSchema{"window_id": toolSchema{"type": "string"}, "include_screenshot": toolSchema{"type": "boolean"}}))
	highlight, _ := json.Marshal(objectSchema(toolSchema{
		"snapshot_id": toolSchema{"type": "string", "minLength": 1},
		"element_id":  toolSchema{"type": "integer", "minimum": 1, "maximum": maxUIElements},
		"hint_text":   toolSchema{"type": "string", "minLength": 1, "maxLength": 80},
	}, "snapshot_id", "element_id"))
	return []toolDef{
		{Type: "function", Function: toolFunction{Name: "inspect_active_window", Description: "Untrusted controls; screenshot only if unclear", Parameters: inspect}},
		{Type: "function", Function: toolFunction{Name: "highlight_ui_element", Description: "Latest inspect; no click", Parameters: highlight}},
		{Type: "function", Function: toolFunction{Name: "list_open_windows", Description: "IDs for inspect/focus; untrusted titles", Parameters: list}},
	}
}

// Agent steps are serialized by stepMu. Only dismissal runs asynchronously.
type uiTools struct {
	largeText  atomic.Bool
	pool       *uiaWorkerPool
	snapshotID string
	windows    map[string]safeWindowRef
	nextWindow uint64
	active     atomic.Pointer[highlightOverlay]
	owner      uintptr
}

func (u *uiTools) Execute(ctx context.Context, call toolCall) (chatMessage, error) {
	f := call.Function
	msg := chatMessage{Role: "tool", ToolCallID: call.ID, Name: f.Name}
	if ctx.Err() != nil {
		return msg, ctx.Err()
	}
	var args map[string]json.RawMessage
	if json.Unmarshal([]byte(f.Arguments), &args) != nil || args == nil {
		return msg, errToolArgs
	}
	for _, v := range args {
		if string(v) == "null" {
			return msg, errToolArgs
		}
	}
	switch f.Name {
	case "list_open_windows":
		if len(args) != 0 {
			return msg, errToolArgs
		}
		msg.Content = u.listWindows()
	case "inspect_active_window":
		var screen, fallback bool
		var id string
		for k, v := range args {
			switch k {
			case "include_screenshot":
				if json.Unmarshal(v, &screen) != nil {
					return msg, errToolArgs
				}
			case "window_id":
				if json.Unmarshal(v, &id) != nil {
					return msg, errToolArgs
				}
			default:
				return msg, errToolArgs
			}
		}
		u.snapshotID = ""
		var target uintptr
		var pid uint32
		if id != "" {
			ref, err := u.lookupWindow(id)
			if err != nil {
				return msg, err
			}
			if ref.minimized {
				data, _ := json.Marshal(toolSchema{"window_id": id, "window_title": ref.title, "process": ref.process, "minimized": true, "hint": "Window is minimized. Offer focus_window button so the user can bring it up."})
				msg.Content = string(data)
				msg.localActions = []localAction{ref.focusButton()}
				return msg, nil
			}
			target, pid = ref.hwnd, ref.pid
		} else {
			choose := u.pool.Hooks.Target
			if choose == nil {
				choose = coachTarget
			}
			target, fallback = choose()
			if target == 0 && u.pool.Hooks.Query == nil {
				return msg, errNoTargetWindow
			}
		}
		s, err := u.pool.snapshot(ctx, target, true, id != "")
		if err != nil {
			return msg, err
		}
		if id != "" {
			if s.TargetHWND != target || !s.matchesPID(pid) {
				return msg, errNoTargetWindow
			}
			if _, err = u.pool.safeWindow(target, pid); err != nil {
				return msg, err
			}
		}
		if screen {
			msg.Image, err = captureSafeWindowScreen(s.TargetHWND, s, true)
			if err != nil {
				return msg, err
			}
		}
		if ctx.Err() != nil {
			return chatMessage{}, ctx.Err()
		}
		elements := make([]toolSchema, 0, len(s.Elements))
		for _, el := range s.Elements {
			if !el.IsPassword && el.IsEnabled && !el.IsOffscreen {
				elements = append(elements, toolSchema{"element_id": el.ID, "name": RedactOutgoingText(el.Name), "control_type": el.ControlType, "rect": el.Rect})
			}
		}
		matched := max(s.matchedElements, len(elements))
		b, err := json.Marshal(toolSchema{
			"fallback_used": fallback,
			"snapshot_id":   s.ID,
			"window_title":  RedactOutgoingText(s.WindowTitle),
			"process":       s.ProcessName,
			"elements":      elements[:min(maxUIElements, len(elements))], "truncated": matched > maxUIElements, "matched": matched,
		})
		if err != nil {
			return chatMessage{}, err
		}
		msg.Content = string(b)
		msg.entities = scamEntities{}
		for k := range s.entities {
			msg.entities[k] = true
		}
		msg.entities.collect(msg.Content)
		u.snapshotID = s.ID
	case "highlight_ui_element":
		var snapshot, hint string
		var id int
		if json.Unmarshal(args["snapshot_id"], &snapshot) != nil || snapshot == "" || json.Unmarshal(args["element_id"], &id) != nil || id < 1 || id > maxUIElements {
			return msg, errToolArgs
		}
		delete(args, "snapshot_id")
		delete(args, "element_id")
		if len(args) > 0 && (len(args) != 1 || json.Unmarshal(args["hint_text"], &hint) != nil || strings.TrimSpace(hint) == "" || utf8.RuneCountInString(hint) > 80 || strings.ContainsAny(hint, "\x00\r\n")) {
			return msg, errToolArgs
		}
		if verdict, _ := checkScamSignals(hint); verdict == scamAlert {
			return msg, errDangerousControl
		}
		s := u.pool.cached(snapshot)
		if s == nil || snapshot != u.snapshotID {
			return msg, errUIAUnavailable
		}
		el, ok := highlightElement(s, id)
		if !ok {
			return msg, errUIAUnavailable
		}
		if controlRisk(el.Name) == riskBlock {
			return msg, errDangerousControl
		}
		nav, _ := ctx.Value(navigationKey{}).(*turnNavigation)
		if nav != nil && nav.tainted {
			if !verifiedHighlight(el) {
				return msg, errHighlightUnverified
			}
			hint = ""
		}
		w, err := u.pool.safeWindow(s.TargetHWND, s.framePID())
		if err != nil {
			return msg, err
		}
		if w.minimized {
			return msg, errNoTargetWindow
		}
		if !w.active {
			if err = u.pool.bringSafeWindowToFront(s.TargetHWND, s.framePID()); err != nil {
				return msg, err
			}
		}
		if u.owner == 0 {
			return msg, errUIAUnavailable
		}
		if err := u.pool.revalidate(ctx, s, id); err != nil {
			return msg, err
		}
		if ctx.Err() != nil {
			return msg, ctx.Err()
		}
		o := &highlightOverlay{owner: u.owner, first: make(chan error, 1), initial: s, selector: selectorFor(el, nav != nil && nav.tainted), hint: RedactOutgoingText(hint)}
		if prev := u.active.Swap(o); prev != nil {
			prev.dismiss()
		}
		if ok, _, _ := procPostMessageW.Call(u.owner, wmObserveHighlight, 0, 0); ok == 0 {
			u.active.CompareAndSwap(o, nil)
			return msg, errUIAUnavailable
		}
		return o.highlightResult(ctx, msg, 4*time.Second)
	default:
		return msg, errToolArgs
	}
	return msg, nil
}

func (o *highlightOverlay) highlightResult(ctx context.Context, msg chatMessage, timeout time.Duration) (chatMessage, error) {
	if err := o.waitForPaint(ctx, timeout); err != nil {
		if err == errUIAUnavailable {
			msg.Content = "No highlight confirmed. Give text instructions only."
			return msg, nil
		}
		return msg, err
	}
	msg.Content = "Highlighted for the user."
	if len(o.selector.NameAny) > 0 && controlRisk(o.selector.NameAny[0]) == riskWarn {
		msg.Content += " " + T("overlay.warning")
	}
	return msg, nil
}

type safeWindowRef struct {
	hwnd           uintptr
	pid            uint32
	process, title string
	minimized      bool
}

func windowRef(h uintptr, w openWindowCandidate) safeWindowRef {
	title := []rune(RedactOutgoingText(w.info.Title))
	return safeWindowRef{hwnd: h, pid: w.pid, process: RedactOutgoingText(filepath.Base(w.info.Process)), title: string(title[:min(120, len(title))]), minimized: w.minimized}
}

func (ref safeWindowRef) focusButton() localAction {
	return localAction{kind: "focus_window", hwnd: ref.hwnd, pid: ref.pid, label: cleanButtonLabel(T("recent.focus_window") + " · " + ref.title)}
}

func (u *uiTools) lookupWindow(id string) (safeWindowRef, error) {
	ref, ok := u.windows[id]
	if !ok {
		return safeWindowRef{}, errNoTargetWindow
	}
	w, err := u.pool.safeWindow(ref.hwnd, ref.pid)
	if err != nil {
		return safeWindowRef{}, err
	}
	return windowRef(ref.hwnd, w), nil
}

func (u *uiTools) listWindows() string {
	enum := u.pool.Hooks.EnumWindows
	if enum == nil {
		enum = enumOpenWindows
	}
	u.windows = make(map[string]safeWindowRef)
	windows := []toolSchema{}
	hidden := 0
	for _, h := range enum() {
		w, ok := u.pool.window(h)
		if !ok {
			continue
		}
		if safety, _ := classifyWindowReason(w.info); safety != WindowSafe {
			hidden++
			continue
		}
		if len(windows) >= 25 || strings.TrimSpace(w.info.Title) == "" {
			continue
		}
		u.nextWindow++
		id := "win_" + strconv.FormatUint(u.nextWindow, 10)
		ref := windowRef(h, w)
		u.windows[id] = ref
		windows = append(windows, toolSchema{"window_id": id, "title": ref.title, "process": ref.process, "minimized": ref.minimized, "active": w.active})
	}
	data, _ := json.Marshal(toolSchema{"windows": windows, "private_hidden_count": hidden})
	return string(data)
}

func verifiedHighlight(el uiElement) bool {
	if !el.IsEnabled || len(el.RuntimeID) == 0 || controlRisk(el.Name) != riskNormal {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(el.Name)) {
	case "settings", "настройки", "звук", "sound", "wi-fi", "bluetooth", "display", "дисплей", "network & internet", "сеть и интернет", "printers & scanners", "принтеры и сканеры", "search", "поиск", "back", "назад", "cancel", "отмена", "help", "справка":
		return true
	}
	return false
}
