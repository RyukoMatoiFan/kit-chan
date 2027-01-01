package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type catalogApp struct{ id, name, aliases, relative string }

var appCatalog = []catalogApp{
	{"browser", "", "браузер|браузер по умолчанию|default browser", ""},
	{"chrome", "Chrome", "хром|гугл хром|google chrome", "Google/Chrome/Application/chrome.exe"},
	{"edge", "Edge", "эдж|microsoft edge", "Microsoft/Edge/Application/msedge.exe"},
	{"yandex", "Яндекс.Браузер", "яндекс|яндекс браузер|яндекс.браузер", "Yandex/YandexBrowser/Application/browser.exe"},
	{"firefox", "Firefox", "файрфокс|mozilla firefox", "Mozilla Firefox/firefox.exe"},
	{"calculator", "", "калькулятор|calc", "calc.exe"},
	{"notepad", "", "блокнот", "notepad.exe"},
	{"paint", "Paint", "пейнт|паинт", "mspaint.exe"},
	{"word", "Word", "ворд|microsoft word", "Microsoft Office/root/Office16/WINWORD.EXE"},
	{"excel", "Excel", "эксель|microsoft excel", "Microsoft Office/root/Office16/EXCEL.EXE"},
	{"libreoffice", "LibreOffice", "либрeофис|либреофис|libre office", "LibreOffice/program/soffice.exe"},
	{"telegram", "Telegram", "телеграм|телеграмм", "Telegram Desktop/Telegram.exe"},
	{"whatsapp", "WhatsApp", "ватсап|вотсап", "WhatsApp/WhatsApp.exe"},
	{"viber", "Viber", "вайбер", "Viber/Viber.exe"},
	{"zoom", "Zoom", "зум", "Zoom/bin/Zoom.exe"},
	{"skype", "Skype", "скайп", "Microsoft/Skype for Desktop/Skype.exe"},
}

func appByID(id string) *catalogApp {
	for i := range appCatalog {
		if appCatalog[i].id == id {
			return &appCatalog[i]
		}
	}
	return nil
}
func (a catalogApp) label() string {
	if a.name != "" {
		return a.name
	}
	return T("app." + a.id)
}
func requestedApp(text string) string {
	text = strings.Trim(strings.ToLower(strings.TrimSpace(text)), ".!?")
	for _, verb := range []string{"открой ", "откройте ", "запусти ", "запустите ", "open ", "launch ", "öffne ", "abre ", "ouvre ", "abrir ", "打开", "開く ", "열기 "} {
		if !strings.HasPrefix(text, verb) {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(text, verb))
		for _, a := range appCatalog {
			for _, alias := range strings.Split(a.id+"|"+a.label()+"|"+a.aliases, "|") {
				if strings.EqualFold(name, alias) {
					return a.id
				}
			}
		}
	}
	return ""
}
func appToolDef() toolDef {
	var ids []string
	for _, a := range appCatalog {
		ids = append(ids, a.id)
	}
	schema, _ := json.Marshal(objectSchema(toolSchema{"app": toolSchema{"type": "string", "enum": ids}}, "app"))
	return toolDef{Type: "function", Function: toolFunction{Name: "open_app", Description: "Catalog only", Parameters: schema}}
}
func userAppPath(id string) string {
	var env string
	switch id {
	case "telegram", "zoom":
		env = "AppData"
	case "yandex", "viber", "whatsapp":
		env = "LocalAppData"
	default:
		return ""
	}
	if base := os.Getenv(env); validLocalPath(base) {
		return filepath.Join(base, appByID(id).relative)
	}
	return ""
}
func appRoots(ids ...string) []string {
	var roots []string
	for _, item := range [][2]string{{"SystemRoot", "System32"}, {"ProgramFiles", ""}, {"ProgramFiles(x86)", ""}, {"LocalAppData", "Programs"}} {
		if base := os.Getenv(item[0]); validLocalPath(base) {
			roots = append(roots, filepath.Join(base, item[1]))
		}
	}
	if len(ids) == 0 {
		for _, app := range appCatalog {
			ids = append(ids, app.id)
		}
	}
	for _, id := range ids {
		if path := userAppPath(id); path != "" {
			roots = append(roots, filepath.Dir(path))
		}
	}
	return roots
}
func trustedApp(path, exe string, roots []string) bool {
	if !validLocalPath(path) || !strings.EqualFold(filepath.Base(path), exe) || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return false
	}
	for _, root := range roots {
		if !validLocalPath(root) || !insidePath(path, root) {
			continue
		}
		pin, err := pinPath(filepath.Dir(path), false, false)
		if err != nil {
			return false
		}
		defer pin.close()
		attr, err := syscall.GetFileAttributes(u16ptr(path))
		return err == nil && attr&(syscall.FILE_ATTRIBUTE_DIRECTORY|syscall.FILE_ATTRIBUTE_REPARSE_POINT) == 0
	}
	return false
}
func appPath(hive syscall.Handle, exe string) string {
	var k syscall.Handle
	if syscall.RegOpenKeyEx(hive, u16ptr("Software\\Microsoft\\Windows\\CurrentVersion\\App Paths\\"+exe), 0, syscall.KEY_READ, &k) != nil {
		return ""
	}
	defer syscall.RegCloseKey(k)
	var buf [32768]uint16
	size := uint32(unsafe.Sizeof(buf))
	var typ uint32
	if syscall.RegQueryValueEx(k, nil, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size) != nil || typ != syscall.REG_SZ {
		return ""
	}
	return strings.Trim(syscall.UTF16ToString(buf[:]), "\"")
}

var startLinks = sync.OnceValue(func() []string {
	var targets []string
	for _, env := range []string{"ProgramData", "APPDATA"} {
		base := os.Getenv(env)
		if !validLocalPath(base) {
			continue
		}
		queue := []string{filepath.Join(base, "Microsoft", "Windows", "Start Menu", "Programs")}
		for n := 0; n < 128 && len(queue) > 0; n++ {
			dir := queue[0]
			queue = queue[1:]
			pin, err := pinPath(dir, false, false)
			if err != nil {
				continue
			}
			entries, _ := os.ReadDir(dir)
			for _, ent := range entries {
				path := filepath.Join(dir, ent.Name())
				if ent.IsDir() {
					queue = append(queue, path)
				} else if strings.EqualFold(filepath.Ext(path), ".lnk") {
					if target := recentLink(path); target != "" {
						targets = append(targets, target)
					}
				}
			}
			pin.close()
		}
	}
	return targets
})

func resolveApp(a catalogApp) string {
	roots := appRoots(a.id)
	if a.id == "browser" {
		var buf [32768]uint16
		n := uint32(len(buf))
		r, _, _ := syscall.NewLazyDLL("shlwapi.dll").NewProc("AssocQueryStringW").Call(0x1000, 2, uintptr(unsafe.Pointer(u16ptr("https"))), uintptr(unsafe.Pointer(u16ptr("open"))), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
		if r == 0 {
			path := syscall.UTF16ToString(buf[:])
			for _, id := range []string{"chrome", "edge", "yandex", "firefox"} {
				if trustedApp(path, filepath.Base(appByID(id).relative), appRoots(id)) {
					return path
				}
			}
		}
		return ""
	}
	exe := filepath.Base(a.relative)
	if path := userAppPath(a.id); path != "" && trustedApp(path, exe, roots) {
		return path
	}
	for _, root := range roots {
		path := filepath.Join(root, a.relative)
		if trustedApp(path, exe, roots) {
			return path
		}
	}
	for _, hive := range []syscall.Handle{syscall.HKEY_LOCAL_MACHINE, syscall.HKEY_CURRENT_USER} {
		path := appPath(hive, exe)
		if trustedApp(path, exe, roots) {
			return path
		}
	}
	for _, path := range startLinks() {
		if trustedApp(path, exe, roots) {
			return path
		}
	}
	return ""
}
func appOffer(id string) (string, []localAction) {
	a := appByID(id)
	if a == nil || resolveApp(*a) == "" {
		return T("app.missing"), nil
	}
	label := T("app.open", a.label())
	return label + "?", []localAction{{label: label, kind: "launch_app", text: id}}
}

// System launchers may hand off to their signed Windows package.
func catalogWindowMatches(path string, h uintptr) bool {
	image := windowProcessName(h)
	if strings.EqualFold(image, path) {
		return true
	}
	if !strings.EqualFold(filepath.Dir(path), filepath.Join(os.Getenv("SystemRoot"), "System32")) {
		return false
	}
	var family, exe string
	switch strings.ToLower(filepath.Base(path)) {
	case "calc.exe":
		family, exe = "Microsoft.WindowsCalculator_", "CalculatorApp.exe"
	case "notepad.exe":
		family, exe = "Microsoft.WindowsNotepad_", "Notepad.exe"
	case "mspaint.exe":
		family, exe = "Microsoft.Paint_", "mspaint.exe"
	default:
		return false
	}
	if child := windowAnchor(h).ContentHWND; child != 0 {
		image = windowProcessName(child)
	}
	root := filepath.Join(os.Getenv("ProgramFiles"), "WindowsApps")
	if !validLocalPath(root) || !insidePath(image, root) || !strings.EqualFold(filepath.Base(image), exe) {
		return false
	}
	rel, err := filepath.Rel(root, image)
	pkg, _, ok := strings.Cut(rel, "\\")
	return err == nil && ok && strings.HasPrefix(pkg, family) && strings.HasSuffix(pkg, "__8wekyb3d8bbwe")
}
func appWindow(path string) (uintptr, uint32) {
	for _, h := range enumOpenWindows() {
		if !isWindowVisible(h) {
			continue
		}
		pid := windowPID(h)
		if pid != 0 && catalogWindowMatches(path, h) {
			if _, err := screenWorkers.safeWindow(h, pid); err == nil {
				return h, pid
			}
		}
	}
	return 0, 0
}
func runCatalogApp(id string, confirmed bool) (string, []localAction) {
	a := appByID(id)
	if a == nil {
		return T("app.missing"), nil
	}
	path := resolveApp(*a)
	if path == "" {
		return T("app.missing"), nil
	}
	if h, pid := appWindow(path); h != 0 {
		if err := screenWorkers.bringSafeWindowToFront(h, pid); err == nil {
			return T("app.ready", a.label()), nil
		}
		return T("app.unverified"), nil
	}
	if !confirmed {
		return appOffer(id)
	}
	if !startCatalogApp(path) {
		return T("app.unverified"), nil
	}
	for until := time.Now().Add(6 * time.Second); time.Now().Before(until); {
		if h, _ := appWindow(path); h != 0 {
			return T("app.ready", a.label()), nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return T("app.unverified"), nil
}
func startCatalogApp(path string) bool {
	parent, err := pinPath(filepath.Dir(path), false, false)
	if err != nil {
		return false
	}
	defer parent.close()
	h, err := syscall.CreateFile(u16ptr(path), syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	info, err := handleIdentity(h)
	if err != nil || info.Attributes&(syscall.FILE_ATTRIBUTE_DIRECTORY|syscall.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
		return false
	}
	cmd := exec.Command(path)
	cmd.Dir = filepath.Dir(path)
	if cmd.Start() != nil {
		return false
	}
	cmd.Process.Release()
	return true
}
func (c *chatWindow) offerApp(id string, confirmed bool) {
	c.backgroundLocal("status.window", func() func() {
		msg, actions := runCatalogApp(id, confirmed)
		return func() { c.localReply(msg, actions) }
	})
}
