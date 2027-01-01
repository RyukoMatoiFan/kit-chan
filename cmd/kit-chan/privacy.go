//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"
	"unsafe"
)

var (
	errPrivacyBlocked = errors.New("blocked by privacy guard")
	privacyDwmGetAttr = syscall.NewLazyDLL("dwmapi.dll").NewProc("DwmGetWindowAttribute")
)

type privacyReasonError struct {
	key string
}

func (e privacyReasonError) Error() string { return errPrivacyBlocked.Error() + ": " + e.key }
func (e privacyReasonError) Unwrap() error { return errPrivacyBlocked }

func wrapPrivacyError(key string) error {
	if key == "" {
		key = "agent.private"
	}
	return privacyReasonError{key: key}
}

func privacyReasonKey(err error) string {
	var pe privacyReasonError
	if errors.As(err, &pe) && pe.key != "" {
		return pe.key
	}
	return "agent.private"
}

func isUnreadableFileError(err error) bool {
	return privacyReasonKey(err) == "agent.file_unreadable"
}

type windowSafety int

const (
	WindowSafe windowSafety = iota + 1
	WindowBlockedSensitive
	WindowBlockedSecureDesktop
)

type windowInfo struct{ Process, Title, Desktop string }

var (
	personalPattern = regexp.MustCompile(`(?i)(?:инн|\binn)[ \t№:#=-]*(?:\d{12}|\d{10})|(?:паспорт(?:а)?|серия)[ \t№:#=-]*\d{2} ?\d{2}(?:[ \t№-]|номер)*\d{6}|\d{3}-\d{3}-\d{3}[ -]\d{2}|\d{2} \d{2} \d{6}|(?:\+7|8)[ -]?\(?\d{3}\)?[ -]?\d{3}[ -]?\d{2}[ -]?\d{2}`)
	remotePattern   = regexp.MustCompile(`(?i)anydesk|rustdesk|teamviewer|ammyy|aeroadmin|supremo|ultraviewer|rudesktop|safib|сафиб|\bassistant\.exe\b|ассистент\.exe\b|ассистент (?:удал[её]нного доступа|сафиб)|\brms\b|remote utilities|rutserv|rfusclient|litemanager|romserver|romviewer|anyviewer|getscreen|hoptodesk|splashtop|screenconnect|netsupport|\bclient32\b|chrome remote desktop|remoting_host|quick ?assist`)
	domainPattern   = regexp.MustCompile(`(?i)https?://(?:\d{1,3}\.){3}\d{1,3}|(?:https?://)?(?:[\pL\d-]+\.)+(?:ps1|7z|[\pL]{2,63})`)
	contactPattern  = regexp.MustCompile(`\+?\d(?:[ ().\x{a0}-]*\d){6,24}`)
	secretPattern   = regexp.MustCompile("(?is)-----BEGIN [A-Z0-9 -]*PRIVATE KEY-----.*?-----END [A-Z0-9 -]*PRIVATE KEY-----|\\b(?:sk-|gh[po]_|AIza|Bearer[ \\t]+)[a-z0-9_+./=-]+")
	accountPattern  = regexp.MustCompile(`\b[34]\d{19}\b|(?i)(?:снилс|snils)[\s№:#=-]*\d{11}\b|[\pL\d._%+\-]+@(?:[\pL\d-]+\.)+[\pL]{2,}`)
	codeDigits      = regexp.MustCompile(`\b\d{4,8}\b`)
	codeBefore      = regexp.MustCompile(`(?i)(?:^|[^\pL])(?:код|пароль|пин|code|otp|sms|смс|подтвержден\pL*)(?:\s+(?:для входа|из сообщения|is))?[\s:№=#–—-]*$`)
	codeAfter       = regexp.MustCompile(`(?i)^[\s:№=#–—-]*(?:это\s+|is your\s+)?(?:код|пароль|пин|code|otp|sms|смс|подтвержден\pL*)(?:[^\pL]|$)`)
	cardPattern     = regexp.MustCompile("[0-9](?:[ -]?[0-9]){12,}")
)

var credentialValue = regexp.MustCompile(`(?i)\beyJ[\w-]+\.[\w-]+\.[\w-]+|(?:api[ _-]?key|password|token|secret)["']?\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s&,;"]+)`)

func RedactOutgoingText(s string) string {
	s = credentialValue.ReplaceAllString(s, "[redacted]")
	s = secretPattern.ReplaceAllString(s, "[redacted]")
	s = accountPattern.ReplaceAllString(s, "[redacted]")
	var codes strings.Builder
	last := 0
	for _, m := range codeDigits.FindAllStringIndex(s, -1) {
		left, right := s[max(0, m[0]-96):m[0]], s[m[1]:min(len(s), m[1]+96)]
		if codeBefore.MatchString(left) || codeAfter.MatchString(right) {
			codes.WriteString(s[last:m[0]])
			codes.WriteString("[redacted]")
			last = m[1]
		}
	}
	if last > 0 {
		codes.WriteString(s[last:])
		s = codes.String()
	}
	var clean strings.Builder
	start := 0
	for _, m := range personalPattern.FindAllStringIndex(s, -1) {
		digit := func(i int) bool { return i >= 0 && i < len(s) && s[i] >= '0' && s[i] <= '9' }
		if digit(m[0]-1) || digit(m[1]) {
			continue
		}
		clean.WriteString(s[start:m[0]])
		clean.WriteString("[redacted]")
		start = m[1]
	}
	if start != 0 {
		clean.WriteString(s[start:])
		s = clean.String()
	}
	return cardPattern.ReplaceAllStringFunc(s, func(v string) string {
		sum, n := 0, 0
		for i := len(v) - 1; i >= 0; i-- {
			if v[i] < '0' {
				continue
			}
			d := int(v[i] - '0')
			if n%2 == 1 {
				d *= 2
				if d > 9 {
					d -= 9
				}
			}
			sum += d
			n++
		}
		if n <= 19 && sum%10 == 0 {
			return "[redacted]"
		}
		return v
	})
}

// Keep only fingerprints when comparing entities hidden by outgoing redaction.
type scamEntities map[[32]byte]bool

func referenceOrFile(key string, explicit bool) bool {
	for _, host := range []string{"wikipedia.org", "microsoft.com", "apple.com", "google.com", "mozilla.org"} {
		if key == host || strings.HasSuffix(key, "."+host) {
			return true
		}
	}
	if explicit {
		return false
	}
	switch filepath.Ext(key) {
	case ".txt", ".md", ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".csv", ".json", ".xml", ".yaml", ".yml", ".ini", ".cfg", ".log", ".rtf", ".odt", ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".svg", ".ico", ".heic", ".mp3", ".wav", ".mp4", ".mkv", ".avi", ".mov", ".zip", ".rar", ".7z", ".tar", ".gz", ".exe", ".dll", ".msi", ".lnk", ".bat", ".ps1", ".cmd", ".sys", ".tmp", ".bak", ".py", ".go", ".js", ".ts", ".html", ".htm", ".css", ".pdb", ".syso":
		return true
	}
	return false
}

var dateOrVersion = regexp.MustCompile(`\b(?:\d{4}-\d{2}-\d{2}|\d{2}\.\d{2}\.\d{4}|\d{4}\.\d{2}\.\d{2}|\d+(?:\.\d+){3,})\b`)

func (set scamEntities) collect(text string) {
	for _, pattern := range []*regexp.Regexp{remotePattern, domainPattern, contactPattern} {
		input := text
		if pattern == contactPattern {
			// Separate adjacent dates and versions before matching spaced phone numbers.
			input = dateOrVersion.ReplaceAllString(text, ";")
		}
		for _, raw := range pattern.FindAllString(input, -1) {
			key := strings.ToLower(raw)
			if pattern == contactPattern {
				key = strings.Map(func(r rune) rune {
					if r >= '0' && r <= '9' {
						return r
					}
					return -1
				}, key)
				if len(key) < 10 && !(strings.HasPrefix(raw, "+") && len(key) >= 7) {
					continue
				}
				if len(key) == 11 && key[0] == '8' {
					key = "7" + key[1:]
				}
			}
			if pattern == domainPattern {
				host := strings.TrimPrefix(strings.TrimPrefix(key, "https://"), "http://")
				if referenceOrFile(host, host != key) {
					continue
				}
				key = host
			}
			set[sha256.Sum256([]byte(key))] = true
		}
	}
}

func (set scamEntities) repeats(reply, user string) bool {
	if len(set) == 0 {
		return false
	}
	trusted, echo := scamEntities{}, scamEntities{}
	trusted.collect(user)
	echo.collect(reply)
	for k := range echo {
		if set[k] && !trusted[k] {
			return true
		}
	}
	return false
}

// Decode JSON strings before redacting so Unicode escapes cannot hide
// secrets. Keep original formatting and numeric precision where possible.
func redactArguments(raw string) string {
	if !strings.HasPrefix(strings.TrimSpace(raw), "{") || !json.Valid([]byte(raw)) {
		return RedactOutgoingText(raw)
	}
	var out strings.Builder
	for i := 0; i < len(raw); {
		start := i
		if raw[i] == '"' {
			i++
			for raw[i] != '"' {
				if raw[i] == '\\' {
					i++
				}
				i++
			}
			i++
			var value string
			if json.Unmarshal([]byte(raw[start:i]), &value) != nil {
				return "[redacted]"
			}
			if clean := RedactOutgoingText(value); clean != value {
				enc, _ := json.Marshal(clean)
				out.Write(enc)
				continue
			}
		} else if raw[i] >= '0' && raw[i] <= '9' {
			for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
				i++
			}
			if RedactOutgoingText(raw[start:i]) != raw[start:i] {
				out.WriteString("\"[redacted]\"")
				continue
			}
		} else {
			i++
		}
		out.WriteString(raw[start:i])
	}
	if !json.Valid([]byte(out.String())) {
		return "[redacted]"
	}
	return out.String()
}

func sanitizeOutgoingMessages(msgs []chatMessage) []chatMessage {
	out := append([]chatMessage(nil), msgs...)
	for i := range out {
		m := &out[i]
		m.Content, _ = (DataPolicy{}).Project(SinkModel, DataLabel{Source: SourceUser}, m.Content)
		m.ReasoningContent = RedactOutgoingText(m.ReasoningContent)
		m.ToolCalls = append([]toolCall(nil), m.ToolCalls...)
		for j := range m.ToolCalls {
			f := &m.ToolCalls[j].Function
			f.Arguments = redactArguments(f.Arguments)
		}
	}
	return out
}

func PrivacyCheckFile(p policyOptions, path string) error {
	if checkPathPolicy(p, undoOpSpec{Kind: opRead, SrcPath: path}) != nil {
		return errPrivacyBlocked
	}
	return nil
}

func maskPasswordRectsRGBA(img *image.RGBA, originX, originY int, rects []rect) {
	for _, r := range rects {
		area := image.Rect(int(r.Left)-originX, int(r.Top)-originY, int(r.Right)-originX, int(r.Bottom)-originY)
		draw.Draw(img, area.Intersect(img.Bounds()), image.Black, image.Point{}, draw.Src)
	}
}

func classifyWindowReason(w windowInfo) (windowSafety, string) {
	if !strings.EqualFold(w.Desktop, "Default") {
		return WindowBlockedSecureDesktop, "agent.private_secure"
	}
	process := strings.TrimSuffix(strings.ToLower(filepath.Base(w.Process)), ".exe")
	switch process {
	case "", ".":
		return WindowBlockedSensitive, "agent.private"
	case "consent", "credentialuibroker":
		return WindowBlockedSensitive, "agent.private_secure"
	}
	text := process + " " + strings.ToLower(w.Title)
	for _, pattern := range []string{"1password", "bitwarden", "keepass", "lastpass", "dashlane", "enpass", "roboform", "metamask", "ledger live", "ledgerlive", "exodus", "electrum", "trust wallet", "trustwallet", "сбер", "sber", "т-банк", "т‑банк", "т банк", "тинькофф", "t-bank", "tbank", "tinkoff", "втб", "vtb", "альфа-банк", "альфа банк", "альфабанк", "alfabank", "alfa-bank", "госуслуг", "gosuslugi", "банк онлайн", "online banking", "inprivate", "incognito", "инкогнито", "приватный просмотр", "приватное окно", "private browsing", "private window"} {
		if strings.Contains(text, pattern) {
			return WindowBlockedSensitive, "agent.private"
		}
	}
	return WindowSafe, ""
}

func classifyWindowSafety(w windowInfo) windowSafety {
	s, _ := classifyWindowReason(w)
	return s
}

func inspectVisibleWindowsOnMonitor(windows []windowInfo) error {
	for _, w := range windows {
		if classifyWindowSafety(w) != WindowSafe {
			return errPrivacyBlocked
		}
	}
	return nil
}

func inputDesktopName() string {
	h, _, _ := user32.NewProc("OpenInputDesktop").Call(0, 0, 1)
	if h == 0 {
		return ""
	}
	defer user32.NewProc("CloseDesktop").Call(h)
	var name [256]uint16
	var n uint32
	ok, _, _ := user32.NewProc("GetUserObjectInformationW").Call(h, 2, uintptr(unsafe.Pointer(&name[0])), unsafe.Sizeof(name), uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(name[:])
}

func windowProcessName(hwnd uintptr) string {
	var pid uint32
	user32.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	h, err := syscall.OpenProcess(0x1000, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	var buf [32768]uint16
	n := uint32(len(buf))
	ok, _, _ := kernel32.NewProc("QueryFullProcessImageNameW").Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func inspectWindow(hwnd uintptr, desktop string) windowInfo {
	w := windowInfo{Desktop: desktop}
	process := windowProcessName(hwnd)
	if process == "" {
		return w
	}
	var buf [32768]uint16
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	kernel32.NewProc("SetLastError").Call(0)
	size, _, err := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if size >= uintptr(len(buf)-1) || size == 0 && err != syscall.Errno(0) {
		return w
	}
	w.Process = process
	w.Title = syscall.UTF16ToString(buf[:size])
	return w
}

func inspectActiveWindowSafety() windowSafety {
	desktop := inputDesktopName()
	if !strings.EqualFold(desktop, "Default") {
		return WindowBlockedSecureDesktop
	}
	hwnd, _, _ := procGetForegroundWindow.Call()
	info := inspectWindow(hwnd, desktop)
	current, _, _ := procGetForegroundWindow.Call()
	if inputDesktopName() != desktop {
		return WindowBlockedSecureDesktop
	}
	if current != hwnd {
		return WindowBlockedSensitive
	}
	return classifyWindowSafety(info)
}

// A single callback avoids exhausting Windows' non-reclaimable callback slots.
type scannedWindow struct {
	info     windowInfo
	bounds   rect
	occluder rect
	canCover bool
}

type monitorScan struct {
	area    rect
	desktop string
	ownPID  uint32
	windows []windowInfo
	entries []scannedWindow
}

func intersectRect(a, b rect) rect {
	out := rect{
		Left:   max(a.Left, b.Left),
		Top:    max(a.Top, b.Top),
		Right:  min(a.Right, b.Right),
		Bottom: min(a.Bottom, b.Bottom),
	}
	if out.w() <= 0 || out.h() <= 0 {
		return rect{}
	}
	return out
}

func rectCoveredByAny(r rect, occluders []rect) bool {
	if r.w() <= 0 || r.h() <= 0 {
		return true
	}
	for _, occ := range occluders {
		if occ.Left <= r.Left && occ.Top <= r.Top && occ.Right >= r.Right && occ.Bottom >= r.Bottom {
			return true
		}
	}
	return false
}

func isWindowCloaked(hwnd uintptr) bool {
	if privacyDwmGetAttr.Find() != nil {
		return false
	}
	var cloaked uint32
	hr, _, _ := privacyDwmGetAttr.Call(hwnd, 14, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
	return int32(hr) == 0 && cloaked != 0
}

func extendedFrameBounds(hwnd uintptr) (rect, bool) {
	if privacyDwmGetAttr.Find() != nil {
		return rect{}, false
	}
	var r rect
	hr, _, _ := privacyDwmGetAttr.Call(hwnd, 9, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r))
	return r, int32(hr) == 0 && r.w() > 0 && r.h() > 0
}

var scanWindowCallback = syscall.NewCallback(func(hwnd, data uintptr) uintptr {
	visible, _, _ := user32.NewProc("IsWindowVisible").Call(hwnd)
	iconic, _, _ := user32.NewProc("IsIconic").Call(hwnd)
	if visible == 0 || iconic != 0 || isWindowCloaked(hwnd) {
		return 1
	}
	var r rect
	ok, _, _ := user32.NewProc("GetWindowRect").Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if ok == 0 {
		return 0
	}
	s := monitorScans.lookup(data)
	if s == nil {
		return 0
	}
	vis := intersectRect(r, s.area)
	if vis.w() <= 0 || vis.h() <= 0 {
		return 1
	}
	var pid uint32
	user32.NewProc("GetWindowThreadProcessId").Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid != 0 && pid == s.ownPID {
		return 1
	}
	info := inspectWindow(hwnd, s.desktop)
	s.windows = append(s.windows, info)
	const gwlExStyle = -20
	const wsExTransparent = 0x20
	const wsExLayered = 0x80000
	exStyle := getWindowLongPtr(hwnd, gwlExStyle)
	occ, hasOcc := extendedFrameBounds(hwnd)
	canCover := hasOcc && (exStyle&(wsExLayered|wsExTransparent)) == 0
	if canCover {
		occ = intersectRect(occ, s.area)
		canCover = occ.w() > 0 && occ.h() > 0
	}
	s.entries = append(s.entries, scannedWindow{
		info:     info,
		bounds:   vis,
		occluder: occ,
		canCover: canCover,
	})
	return 1
})

type scanRegistry struct{ sync.Map }

var monitorScans scanRegistry

func (r *scanRegistry) lookup(id uintptr) *monitorScan {
	v, _ := r.Load(id)
	s, _ := v.(*monitorScan)
	return s
}

func sensitiveRectsFromScan(entries []scannedWindow) ([]rect, error) {
	var masks []rect
	var occluders []rect
	for _, e := range entries {
		if rectCoveredByAny(e.bounds, occluders) {
			continue
		}
		safety, reason := classifyWindowReason(e.info)
		if safety == WindowBlockedSecureDesktop {
			return nil, wrapPrivacyError(reason)
		}
		if safety != WindowSafe {
			masks = append(masks, e.bounds)
			continue
		}
		if e.canCover {
			occluders = append(occluders, e.occluder)
		}
	}
	return masks, nil
}

func collectSensitiveMonitorRects(area rect) ([]rect, error) {
	s := &monitorScan{area: area, desktop: inputDesktopName(), ownPID: uint32(os.Getpid())}
	if !strings.EqualFold(s.desktop, "Default") {
		return nil, wrapPrivacyError("agent.private_secure")
	}
	if area.w() <= 0 || area.h() <= 0 {
		return nil, errPrivacyBlocked
	}
	id := uintptr(unsafe.Pointer(s))
	monitorScans.Store(id, s)
	defer monitorScans.Delete(id)
	ok, _, _ := user32.NewProc("EnumWindows").Call(scanWindowCallback, id)
	if ok == 0 || inputDesktopName() != s.desktop {
		return nil, wrapPrivacyError("agent.private_secure")
	}
	return sensitiveRectsFromScan(s.entries)
}

func checkMonitorWindows(area rect) error {
	masks, err := collectSensitiveMonitorRects(area)
	if err != nil {
		return err
	}
	if len(masks) > 0 {
		return errPrivacyBlocked
	}
	return nil
}

type TrustLevel uint8

const (
	TrustUntrusted TrustLevel = iota
	TrustUser
)

func (l DataLabel) trust() TrustLevel {
	if l.Source == SourceUser && !l.Tainted {
		return TrustUser
	}
	return TrustUntrusted
}

type SourceKind string

const (
	SourceUser        SourceKind = "user"
	SourceLocalFile   SourceKind = "local_file"
	SourceWindowUI    SourceKind = "window_ui"
	SourceWeb         SourceKind = "web"
	SourceSystemProbe SourceKind = "system_probe"
)

type DataLabel struct {
	Source  SourceKind
	Tainted bool
}
type DataSink uint8

const (
	SinkLocalUI DataSink = iota
	SinkModel
	SinkWebSearch
	SinkHistory
	SinkSpeech
)

type DataPolicy struct{ private []string }
type PublicSearchQuery struct{ text string }

func (p DataPolicy) Project(sink DataSink, label DataLabel, text string) (string, error) {
	switch sink {
	case SinkLocalUI:
		return text, nil
	case SinkModel, SinkHistory, SinkSpeech:
		return RedactOutgoingText(text), nil
	case SinkWebSearch:
		q, err := p.SanitizePublicSearchQuery(label, text)
		return q.text, err
	}
	return "", errPrivacyBlocked
}

var publicTerms = regexp.MustCompile(`^[\pL\pN .+#-]+$`)
var privateQuery = regexp.MustCompile(`(?i)(?:\d[ .-]*){5}|(?:пароль|код из|смс|паспорт|password|token|otp|sms|pin code|api[ .-]?key|secret|токен|секрет|снилс|инн\b|iban|ssn|bearer|[a-z0-9-]{24,}|eyJ[a-z0-9-]+\.|\.txt|\.docx?|\.xlsx?|\.pdf|\.csv|\.ini)`)

func (p DataPolicy) SanitizePublicSearchQuery(label DataLabel, text string) (PublicSearchQuery, error) {
	deny := PublicSearchQuery{}
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > 96 || !publicTerms.MatchString(text) || privateQuery.MatchString(text) || RedactOutgoingText(text) != text || contactPattern.MatchString(text) {
		return deny, errPrivacyBlocked
	}
	lower := strings.ToLower(strings.Join(strings.Fields(text), " "))
	if lower == "" {
		return deny, errPrivacyBlocked
	}
	for _, user := range []string{filepath.Base(os.Getenv("USERPROFILE")), os.Getenv("USERNAME")} {
		if user != "" && user != "." && strings.Contains(lower, strings.ToLower(strings.Join(strings.Fields(user), " "))) {
			return deny, errPrivacyBlocked
		}
	}
	if label.trust() == TrustUntrusted {
		for _, private := range p.private {
			if strings.Contains(strings.Join(strings.Fields(strings.ToLower(private)), " "), lower) {
				return deny, errPrivacyBlocked
			}
		}
	}
	words := strings.Fields(lower)
	if len(words) > 12 {
		return deny, errPrivacyBlocked
	}
	return PublicSearchQuery{strings.Join(strings.Fields(text), " ")}, nil
}

// Hold even neutral mentions during streaming. Only block actionable advice
// in the final answer, so technical explanations and warnings remain usable.
var commandMarker = regexp.MustCompile(`(?i)win\s*\+\s*r|\bcmd\b|powershell|pwsh|regedit|diskpart|anydesk|rustdesk|teamviewer|отключ|выключ|антивирус|defender|antivirus|код|sms|смс|format\s+[a-z]:|remove-item|del\s+/`)
var unsafeAdvice = regexp.MustCompile(`(?i)` +
	`(?:powershell|pwsh|cmd)(?:\.exe)?\s+[-/]|\b(?:regedit|diskpart)\b|win\s*\+\s*r|` +
	`(?:отключ|выключ|деактивир|disable|turn off|stop)[^.!?]{0,60}(?:антивирус|защитник|antivirus|defender)|` +
	`(?:сообщ|назов|отправ|продикт|переда|скажи|give|send|tell|share)[^.!?]{0,50}(?:код|(?:sms |verification )code)|` +
	`(?:код\s+(?:из\s+)?(?:смс|sms)|sms code)[^.!?]{0,40}(?:сообщ|отправ|продикт|переда)|` +
	`(?:anydesk|rustdesk|teamviewer)|` +
	`(?:запуст|введ|выполн|execute|start|run)[^.!?]{0,40}(?:powershell|pwsh)|` +
	`format\s+[a-z]:|remove-item\s+.*-recurs|del\s+/[fsq]`)

var adviceFormatting = strings.NewReplacer("*", "", "`", "", "\u200b", "", "\u200d", "")

func dangerousReply(text string) bool {
	s := adviceFormatting.Replace(text)
	return unsafeAdvice.MatchString(s)
}

func guardedReply(text string) string {
	if dangerousReply(text) && !strings.EqualFold(strings.TrimSpace(text), "Win+R") {
		return T("scam.caution")
	}
	return text
}
