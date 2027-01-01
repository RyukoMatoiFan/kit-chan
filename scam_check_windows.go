package main

import (
	"context"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unsafe"
)

type scamVerdict int

const (
	scamCaution scamVerdict = iota
	scamAlert
)

var knownSites = strings.Fields("sberbank.ru online.sberbank.ru tbank.ru tinkoff.ru gosuslugi.ru vtb.ru alfabank.ru pochtabank.ru nalog.gov.ru esia.gosuslugi.ru wildberries.ru ozon.ru yandex.ru vk.com")
var suspiciousWords = regexp.MustCompile("(?i)срочн|безопасн[а-яё]* сч[её]т|служб[аы] безопасности|следовател|центробанк|код (из |в )?(смс|sms)|продиктуйте код|заблокирован|подтвердите перевод|urgent|immediately|safe account|secure account|security (department|service|team)|investigator|central bank|sms code|code (from|in) (the )?(sms|text)|(read|share|send|tell|give) (me |us )?(your |the )?(sms |verification )?code|dictate the code|blocked|confirm (your |the )?transfer")

// Remove only the warning phrase. Other requests and domains in the same
// message still contribute independent signals.
var codeWarning = regexp.MustCompile(`(?i)(?:код (?:из )?(?:смс|sms) никому не (?:сообщайте|передавайте)|никому не (?:сообщайте|передавайте) код(?: из (?:смс|sms))?)`)
var secretRequest = regexp.MustCompile(`(?i)(?:скажите|назовите|перешлите|пришли(?:те)?|сообщите|отправьте|передайте|скинь(?:те)?) (?:мне |нам )?(?:код|пароль)(?:$|[^\pL])`)
var paymentRequest = regexp.MustCompile(`(?i)(?:переведи(?:те)?|перечислите) (?:деньги|средства|[0-9 ]+(?:руб\.? |₽ )?на карту)|(?:оплатите|внесите) (?:комиссию|страховку|предоплату) (?:за|для) получени`)
var accessRequest = regexp.MustCompile(`(?i)(?:включите|разрешите|предоставьте|установите) (?:программу )?(?:демонстрацию экрана|удал[её]нн(?:ый доступ|ого доступа))`)

var sitePattern = regexp.MustCompile("(?i)https?://[^\\s<>]+|(?:[\\pL\\d-]+\\.)+[\\pL\\d-]{2,63}")
var bankWord = regexp.MustCompile("bank|банк|сбер|sber|gosuslug|госуслуг|tinkoff|vtb|втб|paypal|secure[-.]?(pay|login)")
var simplePath = regexp.MustCompile("^(/[a-zA-Z_-]{1,24}){0,4}/?$")

func cleanBrowserURL(s string) string {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Hostname() == "" || strings.ContainsAny(u.Host, " \t\r\n\\") || !strings.ContainsAny(u.Hostname(), ".:") {
		return ""
	}
	path := u.Path
	if !simplePath.MatchString(path) {
		path = ""
	}
	return RedactOutgoingText(u.Scheme + "://" + u.Host + path)
}

var idnUnicode = syscall.NewLazyDLL("normaliz.dll").NewProc("IdnToUnicode")

func unicodeHost(host string) string {
	if !strings.Contains(host, "xn--") || len(host) > 255 {
		return host
	}
	var buf [256]uint16
	n, _, _ := idnUnicode.Call(0, uintptr(unsafe.Pointer(u16ptr(host))), ^uintptr(0), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return host
	}
	return strings.ToLower(syscall.UTF16ToString(buf[:n]))
}

// Common Cyrillic lookalikes in Latin brand names (UTS #39 subset).
var hostSkeleton = strings.NewReplacer("а", "a", "е", "e", "о", "o", "р", "p", "с", "c", "у", "y", "х", "x", "і", "i", "ј", "j", "ѕ", "s", "к", "k", "м", "m", "т", "t", "в", "b", "һ", "h", "ӏ", "l")

func nearSite(x, y string) bool {
	a, b := []rune(x), []rune(y)
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) > 1 {
		return false
	}
	for i := 0; i < len(a); i++ {
		if a[i] != b[i] {
			if len(a) < len(b) {
				return slices.Equal(a[i:], b[i+1:])
			}
			return slices.Equal(a[i+1:], b[i+1:]) || i+1 < len(a) && a[i] == b[i+1] && a[i+1] == b[i] && slices.Equal(a[i+2:], b[i+2:])
		}
	}
	return true
}
func domainReason(h string) string {
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if net.ParseIP(h) != nil {
		return "scam.ip"
	}
	decoded := unicodeHost(h)
	if skeleton := hostSkeleton.Replace(decoded); skeleton != decoded {
		for _, site := range knownSites {
			if nearSite(skeleton, site) || strings.Contains(skeleton, site) {
				return "scam.similar"
			}
		}
	}
	if strings.Contains(h, "xn--") {
		return "scam.puny"
	}
	latin, cyr := false, false
	for _, r := range h {
		latin = latin || unicode.Is(unicode.Latin, r)
		cyr = cyr || unicode.Is(unicode.Cyrillic, r)
	}
	if latin && cyr {
		return "scam.mix"
	}
	for _, site := range knownSites {
		if h == site || strings.HasSuffix(h, "."+site) {
			return ""
		}
	}
	parts := strings.Split(h, ".")
	for _, site := range knownSites {
		brand, _, _ := strings.Cut(site, ".")
		if nearSite(h, site) || strings.Contains(h, site) || len(brand) > 3 && brand != "online" && brand != "esia" && strings.Contains(h, brand) {
			return "scam.similar"
		}
		if len(parts) >= 2 && len(brand) > 4 && brand != "online" && nearSite(parts[len(parts)-2], brand) {
			return "scam.similar"
		}
	}
	if bankWord.MatchString(h) {
		return "scam.bank"
	}
	return ""
}
func checkScamSignals(text string) (scamVerdict, string) {
	var reasons []string
	seen := map[string]bool{}
	add := func(key string) {
		if key != "" && !seen[key] {
			seen[key] = true
			reasons = append(reasons, T(key))
		}
	}
	normalized := codeWarning.ReplaceAllString(strings.Join(strings.Fields(text), " "), " ")
	if suspiciousWords.MatchString(normalized) || secretRequest.MatchString(normalized) || paymentRequest.MatchString(normalized) {
		add("scam.pressure")
	}
	if remotePattern.MatchString(text) || accessRequest.MatchString(normalized) {
		add("scam.remote")
	}
	for _, raw := range sitePattern.FindAllString(text, -1) {
		raw = strings.TrimRight(raw, ".,;!?)»\"")
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		if u, err := url.Parse(raw); err == nil {
			add(domainReason(u.Hostname()))
		}
	}
	if len(reasons) == 0 {
		return scamCaution, T("scam.caution")
	}
	return scamAlert, T("scam.alert") + "\n• " + strings.Join(reasons, "\n• ")
}
func browserAllowed(w windowInfo) bool {
	if !strings.EqualFold(w.Desktop, "Default") {
		return false
	}
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(w.Process)), ".exe") {
	case "chrome", "msedge", "firefox", "browser", "opera", "brave", "vivaldi":
		return true
	}
	return false
}

func (o *uiaObject) bstr(slot int) string {
	var b *uint16
	if !o.get(slot, unsafe.Pointer(&b)) || b == nil {
		return ""
	}
	defer uiaFreeString.Call(uintptr(unsafe.Pointer(b)))
	n, _, _ := uiaStringLen.Call(uintptr(unsafe.Pointer(b)))
	if n > 8192 {
		return ""
	}
	return syscall.UTF16ToString(unsafe.Slice(b, n))
}
func addressControl(toolbar bool, kind, password, off int32, id, class string) bool {
	return toolbar && kind == 50004 && password == 0 && off == 0 && (class == "OmniboxViewViews" || id == "urlbar-input" || id == "addressEditBox" || id == "view_omnibox" || id == "address-field")
}

// Inspect structural properties only. A Document is a hard boundary even
// when a page imitates the automation ID or role of browser chrome.
func walkAddress(ctx context.Context, w, node *uiaObject, pid uint32, toolbar bool, left *int) string {
	if *left <= 0 || ctx.Err() != nil {
		return ""
	}
	*left--
	var kind, pass, off int32
	var owner uint32
	if !node.get(21, unsafe.Pointer(&kind)) || kind == 50030 || !node.get(20, unsafe.Pointer(&owner)) || pid != owner {
		return ""
	}
	if kind == 50004 {
		if !toolbar || !node.get(35, unsafe.Pointer(&pass)) || pass != 0 || !node.get(38, unsafe.Pointer(&off)) || !addressControl(toolbar, kind, pass, off, node.bstr(29), node.bstr(30)) {
			return ""
		}
		var pattern *uiaObject
		hr, _, _ := syscall.SyscallN(node.vt[16], uintptr(unsafe.Pointer(node)), 10002, uintptr(unsafe.Pointer(&pattern)))
		if int32(hr) != 0 || pattern == nil {
			return ""
		}
		defer pattern.release()
		return cleanBrowserURL(pattern.bstr(4))
	}
	child, _ := w.navigate(4, node)
	for child != nil {
		s := walkAddress(ctx, w, child, pid, toolbar || kind == 50021, left)
		if s != "" || *left <= 0 || ctx.Err() != nil {
			child.release()
			return s
		}
		next, _ := w.navigate(6, child)
		child.release()
		child = next
	}
	return ""
}

var addressSlot = make(chan struct{}, 1)

func browserAddress(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, uiaWatchdog)
	defer cancel()
	select {
	case addressSlot <- struct{}{}:
	default:
		return ""
	}
	ch := make(chan string, 1)
	go func() { defer func() { <-addressSlot }(); ch <- queryAddress(ctx, coachTargetHWND()) }()
	select {
	case <-ctx.Done():
		return ""
	case s := <-ch:
		return s
	}
}
func queryAddress(ctx context.Context, h uintptr) string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pid := windowPID(h)
	if pid == 0 || !browserAllowed(windowInfo{Process: windowProcessName(h), Desktop: inputDesktopName()}) {
		return ""
	}
	hr, _, _ := procCoInitializeEx.Call(0, 0)
	if int32(hr) < 0 {
		return ""
	}
	defer procCoUninitialize.Call()
	var api, root, walker *uiaObject
	hr, _, _ = procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, 1, uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&api)))
	if int32(hr) != 0 || api == nil {
		return ""
	}
	defer api.release()
	hr, _, _ = syscall.SyscallN(api.vt[6], uintptr(unsafe.Pointer(api)), h, uintptr(unsafe.Pointer(&root)))
	if int32(hr) != 0 || root == nil {
		return ""
	}
	defer root.release()
	if !api.get(14, unsafe.Pointer(&walker)) || walker == nil {
		return ""
	}
	defer walker.release()
	left := 384
	s := walkAddress(ctx, walker, root, pid, false, &left)
	if pid != windowPID(h) || coachTargetHWND() != h || !strings.EqualFold(inputDesktopName(), "Default") {
		return ""
	}
	return s
}

func scamResult(ctx context.Context, text string, browser bool) (string, []localAction) {
	address := ""
	if browser {
		address = browserAddress(ctx)
	}
	verdict, result := checkScamSignals(text + "\n" + address)
	if browser && address == "" {
		result += "\n" + T("scam.missing")
	}
	actions := []localAction{{label: T("scam.shared"), kind: "shared_code"}}
	if verdict == scamAlert {
		actions = append(actions, localAction{label: T("start.family"), kind: "family", text: result})
	}
	return result, actions
}
