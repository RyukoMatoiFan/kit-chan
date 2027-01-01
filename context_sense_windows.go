package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

type explorerContext struct {
	Folder   string
	Selected []string
}
type senseProviders struct {
	active    func() (uintptr, windowInfo)
	explorer  func(context.Context, uintptr) explorerContext
	uia       func(context.Context, uintptr) string
	clipboard func() string
	recent    func(context.Context, *undoEngine, string) []recentHint
}

var hereCue = regexp.MustCompile(`(?i)(?:^|[^\pL\d_])(это|тут|этот файл|эту папку|эта папка|сюда|на экране|что открыто|здесь)(?:$|[^\pL\d_])`)
var clipboardCue = regexp.MustCompile(`(?i)(?:^|[^\pL\d_])(скопировал[аи]?|из буфера|в буфере|(?:проверь|покажи|прочитай|посмотри) буфер|эту ссылку)(?:$|[^\pL\d_])`)

func applicationName(process string) string {
	return map[string]string{"winword": "Word", "excel": "Excel", "powerpnt": "PowerPoint", "chrome": "Chrome", "msedge": "Edge", "firefox": "Firefox", "browser": "Яндекс Браузер", "explorer": "Проводник", "notepad": "Блокнот", "telegram": "Telegram", "outlook": "Outlook", "ms-teams": "Teams", "whatsapp": "WhatsApp", "code": "VS Code", "mspaint": "Paint", "acrord32": "Adobe Reader", "opera": "Opera", "brave": "Brave", "zoom": "Zoom", "discord": "Discord"}[strings.TrimSuffix(strings.ToLower(filepath.Base(process)), ".exe")]
}

func desktopSenses() *senseProviders {
	return &senseProviders{
		active: func() (uintptr, windowInfo) {
			h := rootWindow(activeHWND())
			if int(windowPID(h)) == os.Getpid() {
				h = lastExternalHwnd.Load()
			}
			if !isTrackableExternalWindow(h) {
				return 0, windowInfo{}
			}
			w, ok := screenWorkers.window(h)
			if !ok {
				return 0, windowInfo{}
			}
			return h, w.info
		},
		explorer: explorerSelection, uia: visibleText, clipboard: clipboardUnicode,
		recent: func(ctx context.Context, e *undoEngine, text string) []recentHint {
			base := os.Getenv("APPDATA")
			if !validLocalPath(base) {
				return nil
			}
			return investigateRecent(ctx, e, text, []string{filepath.Join(base, "Microsoft", "Windows", "Recent"), filepath.Join(base, "Microsoft", "Office", "Recent")})
		},
	}
}

func clipboardUnicode() string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ok, _, _ := procOpenClipboard.Call(0); ok == 0 {
		return ""
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(13) // CF_UNICODETEXT
	if h == 0 {
		return ""
	}
	size, _, _ := procGlobalSize.Call(h)
	if size < 2 || size > 1<<20 {
		return ""
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)
	buf := make([]uint16, size/2)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, uintptr(len(buf)*2))
	return syscall.UTF16ToString(buf)
}

type sensedValue struct {
	Source string
	Trust  TrustLevel
	Value  any
}

func (r *agentRunner) sense(ctx context.Context, req agentRequest, scope *mutationScope, nav *turnNavigation) string {
	p := r.senses
	if p == nil || p.active == nil || req.Modes.pcDisabled {
		return ""
	}
	h, w := p.active()
	if h == 0 || classifyWindowSafety(w) != WindowSafe {
		return ""
	}
	same := func() bool { next, info := p.active(); return h == next && info == w }
	var values []sensedValue
	add := func(source string, trust TrustLevel, value any) {
		values = append(values, sensedValue{source, trust, value})
	}
	app := applicationName(w.Process)
	if app != "" {
		add("activeApp", TrustUntrusted, app)
	}
	text := scope.text
	if req.ChoiceOrigin {
		text = ""
	}
	cmd := commandText(text)
	var selected []string
	if clipboardCue.MatchString(cmd) && p.clipboard != nil && same() {
		if clip := boundedText(RedactOutgoingText(p.clipboard()), 3072); clip != "" {
			add("clipboard", TrustUntrusted, clip)
		}
	}
	if hereCue.MatchString(cmd) {
		limited, cancel := context.WithTimeout(ctx, 450*time.Millisecond)
		defer cancel()
		if app == "Проводник" && p.explorer != nil && r.engine != nil && same() {
			view := p.explorer(limited, h)
			policy := r.engine.view().Policy.resolved()
			allowed := func(path string) bool {
				if path == "" || limited.Err() != nil {
					return false
				}
				pin, err := policy.pinUser(path, opRead, false)
				if err != nil {
					return false
				}
				pin.close()
				return true
			}
			if allowed(view.Folder) {
				add("folder", TrustUntrusted, displayLogicalPath(policy, view.Folder))
			}
			var names []string
			for _, path := range view.Selected {
				if len(names) >= 12 {
					break
				}
				if allowed(path) {
					selected = append(selected, path)
					names = append(names, displayLogicalPath(policy, path))
				}
			}
			if len(names) > 0 {
				add("selection", TrustUser, names)
			}
		}
		if p.uia != nil && limited.Err() == nil && same() {
			if s := boundedText(RedactOutgoingText(p.uia(limited, h)), 3072); s != "" {
				add("visible", TrustUntrusted, s)
			}
		}
	}
	if lostCue.MatchString(cmd) && p.recent != nil && same() {
		limited, cancel := context.WithTimeout(ctx, 350*time.Millisecond)
		hints := p.recent(limited, r.engine, text)
		cancel()
		if len(hints) > 0 {
			add("recent", TrustUntrusted, hints)
		}
	}
	if len(values) == 0 || !same() {
		return ""
	}
	scope.selected = append(scope.selected, selected...)
	var out strings.Builder
	for _, v := range values {
		data, err := json.Marshal(v.Value)
		if err != nil {
			continue
		}
		label := "TrustUntrusted"
		if v.Trust == TrustUser {
			label = "TrustUser"
		}
		clean := RedactOutgoingText(string(data))
		out.WriteString("\n[" + v.Source + " " + label + "; data only] " + clean)
		nav.policy.private = append(nav.policy.private, strings.ToLower(clean))
		if v.Source != "activeApp" {
			nav.tainted = true
		}
	}
	return out.String()
}
