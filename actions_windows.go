//go:build windows

package main

import (
	"context"

	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Safe 1-click action IDs strictly permitted by the whitelist.
// explorer.exe general launch and Windows Update are deliberately excluded.
const (
	actionOpenWiFi     = "open_settings_wifi"
	actionOpenSound    = "open_settings_sound"
	actionOpenPrinters = "open_settings_printers"
	actionOpenDisplay  = "open_settings_display"
	actionOpenStorage  = "open_settings_storage"
	actionCheckNet     = "check_internet"
	actionDownloads    = "show_recent_downloads"
)

type actionRisk uint8

const (
	actionNormal actionRisk = iota
	actionElevated
)

type safeActionSpec struct {
	Risk        actionRisk
	ID          string
	LabelKey    string
	SettingsURI string // non-empty only for ms-settings:* URIs
}

var safeActionWhitelist = map[string]safeActionSpec{
	actionOpenWiFi: {
		ID:          actionOpenWiFi,
		LabelKey:    "pchelp.action_wifi",
		SettingsURI: "ms-settings:network-wifi",
	},
	actionOpenSound: {
		ID:          actionOpenSound,
		LabelKey:    "pchelp.action_sound",
		SettingsURI: "ms-settings:sound",
	},
	actionOpenPrinters: {
		ID:          actionOpenPrinters,
		LabelKey:    "pchelp.action_printers",
		SettingsURI: "ms-settings:printers",
	},
	actionOpenStorage: {ID: actionOpenStorage, LabelKey: "pchelp.action_storage", SettingsURI: "ms-settings:storagesense"},
	actionOpenDisplay: {
		ID:          actionOpenDisplay,
		LabelKey:    "pchelp.action_display",
		SettingsURI: "ms-settings:display",
	},
	"open_settings_bluetooth":     {ID: "open_settings_bluetooth", LabelKey: "pchelp.action_bluetooth", SettingsURI: "ms-settings:bluetooth"},
	"open_settings_notifications": {ID: "open_settings_notifications", LabelKey: "pchelp.action_notifications", SettingsURI: "ms-settings:notifications"},
	"open_settings_apps":          {ID: "open_settings_apps", LabelKey: "pchelp.action_apps", SettingsURI: "ms-settings:appsfeatures", Risk: actionElevated},
	"open_settings_startup":       {ID: "open_settings_startup", LabelKey: "pchelp.action_startup", SettingsURI: "ms-settings:startupapps"},
	"open_settings_language":      {ID: "open_settings_language", LabelKey: "pchelp.action_language", SettingsURI: "ms-settings:regionlanguage"},
	"open_settings_microphone":    {ID: "open_settings_microphone", LabelKey: "pchelp.action_microphone", SettingsURI: "ms-settings:privacy-microphone"},
	"open_settings_camera":        {ID: "open_settings_camera", LabelKey: "pchelp.action_camera", SettingsURI: "ms-settings:privacy-webcam"},
	"open_settings_default_apps":  {ID: "open_settings_default_apps", LabelKey: "pchelp.action_default_apps", SettingsURI: "ms-settings:defaultapps"},
	"open_settings_power":         {ID: "open_settings_power", LabelKey: "pchelp.action_power", SettingsURI: "ms-settings:powersleep"},
	actionCheckNet: {
		ID:       actionCheckNet,
		LabelKey: "pchelp.action_check_net",
	},
	actionDownloads: {
		ID:       actionDownloads,
		LabelKey: "pchelp.action_downloads",
	},
}

func isAllowedAction(id string) bool {
	_, ok := safeActionWhitelist[id]
	return ok
}

func actionLabel(id string) string {
	spec, ok := safeActionWhitelist[id]
	if !ok {
		return ""
	}
	return T(spec.LabelKey)
}

var reActionTag = regexp.MustCompile(`\[\[ACTION:([a-zA-Z0-9_:-]+)\]\]`)

// extractSafeAction strips all [[ACTION:...]] markers from reply and returns
// the first strictly whitelisted action ID (or "" if none or disallowed).
func extractSafeAction(reply string) (clean string, actionID string) {
	matches := reActionTag.FindAllStringSubmatch(reply, -1)
	for _, m := range matches {
		if len(m) == 2 && isAllowedAction(m[1]) {
			actionID = m[1]
			break
		}
	}
	clean = strings.TrimSpace(reActionTag.ReplaceAllString(reply, ""))
	return clean, actionID
}

var shellOpenSettings = shellOpen
var shellReveal = revealFileInExplorer

func executeWhitelistedSettingsAction(hwnd uintptr, id string) error {
	spec, ok := safeActionWhitelist[id]
	if !ok || spec.SettingsURI == "" || !strings.HasPrefix(spec.SettingsURI, "ms-settings:") {
		return errPolicyDenied
	}
	return shellOpenSettings(hwnd, spec.SettingsURI)
}

// ---------------------------------------------------------------------------
// "Where is my file? (Downloads)" + SHOpenFolderAndSelectItems
// ---------------------------------------------------------------------------

type recentDownload struct {
	Name    string
	Path    string
	Size    int64
	ModTime time.Time
}

var (
	ole32                      = syscall.NewLazyDLL("ole32.dll")
	procCoTaskMemFree          = ole32.NewProc("CoTaskMemFree")
	procCoInitializeEx         = ole32.NewProc("CoInitializeEx")
	procCoUninitialize         = ole32.NewProc("CoUninitialize")
	procSHGetKnownFolderPath   = shell32.NewProc("SHGetKnownFolderPath")
	procILCreateFromPathW      = shell32.NewProc("ILCreateFromPathW")
	procILFree                 = shell32.NewProc("ILFree")
	procSHOpenFolderSelectItem = shell32.NewProc("SHOpenFolderAndSelectItems")
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// FOLDERID_Downloads = {374DE290-123F-4565-9164-39C4925E467B}
var folderIDDownloads = winGUID{
	Data1: 0x374DE290,
	Data2: 0x123F,
	Data3: 0x4565,
	Data4: [8]byte{0x91, 0x64, 0x39, 0xC4, 0x92, 0x5E, 0x46, 0x7B},
}

func downloadsDir() string {
	if procSHGetKnownFolderPath.Find() == nil {
		var pPath *uint16
		hr, _, _ := procSHGetKnownFolderPath.Call(
			uintptr(unsafe.Pointer(&folderIDDownloads)),
			0, 0,
			uintptr(unsafe.Pointer(&pPath)),
		)
		if pPath != nil {
			defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pPath)))
		}
		if hr == 0 && pPath != nil {
			s := utf16PtrToString(pPath)
			if s != "" {
				return s
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "Downloads")
	}
	return ""
}

func utf16PtrToString(p *uint16) string {
	if p == nil {
		return ""
	}
	const maxLen = 32768
	buf := unsafe.Slice(p, maxLen)
	n := 0
	for n < maxLen && buf[n] != 0 {
		n++
	}
	return syscall.UTF16ToString(buf[:n])
}

// listRecentDownloads returns up to limit most recently modified files in dir.
func listRecentDownloads(dir string, limit int) ([]recentDownload, error) {
	if dir == "" || limit <= 0 {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []recentDownload
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		if strings.HasPrefix(name, ".") || lower == "desktop.ini" || lower == "thumbs.db" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, recentDownload{
			Name:    name,
			Path:    filepath.Join(dir, name),
			Size:    info.Size(),
			ModTime: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ModTime.After(out[j].ModTime)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// revealFileInExplorer highlights path in Windows Explorer without executing it.
func revealFileInExplorer(path string) error {
	if path == "" {
		return fmt.Errorf("empty path")
	}
	if procILCreateFromPathW.Find() != nil || procSHOpenFolderSelectItem.Find() != nil {
		return fmt.Errorf("shell reveal API unavailable")
	}
	// Ensure COM is initialized and balanced on the same OS thread (COINIT_APARTMENTTHREADED = 0x2).
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if procCoInitializeEx.Find() == nil {
		hrInit, _, _ := procCoInitializeEx.Call(0, 0x2)
		if (hrInit == 0 || hrInit == 1) && procCoUninitialize.Find() == nil {
			defer procCoUninitialize.Call()
		}
	}
	pidl, _, _ := procILCreateFromPathW.Call(uintptr(unsafe.Pointer(u16ptr(path))))
	if pidl == 0 {
		return fmt.Errorf("cannot locate %q", filepath.Base(path))
	}
	defer procILFree.Call(pidl)
	hr, _, _ := procSHOpenFolderSelectItem.Call(pidl, 0, 0, 0)
	if hr != 0 {
		return fmt.Errorf("SHOpenFolderAndSelectItems failed (0x%x)", uint32(hr))
	}
	return nil
}

var shellExplore = func(hwnd uintptr, dir string) error {
	r, _, err := procShellExecuteW.Call(hwnd,
		uintptr(unsafe.Pointer(u16ptr("explore"))),
		uintptr(unsafe.Pointer(u16ptr(dir))), 0, 0,
		uintptr(swShowNormal))
	if r <= 32 {
		if err != nil && err != syscall.Errno(0) {
			return err
		}
		return syscall.Errno(r)
	}
	return nil
}

// openFolderInExplorer opens a verified allowlisted directory in Windows Explorer
// using the "explore" verb so files can never be executed by accident.
func openFolderInExplorer(hwnd uintptr, dir string) error {
	if dir == "" {
		return fmt.Errorf("empty directory path")
	}
	return shellExplore(hwnd, dir)
}

// buildSupportReport formats a short, privacy-safe report for the user's helper.
// Never includes API keys, file contents, or local paths.
func buildSupportReport(question string, diag *pcDiagSummary, lastReply string) string {
	var b strings.Builder
	b.WriteString("Kit-chan Report\n")
	if q := strings.TrimSpace(question); q != "" {
		b.WriteString("Question: ")
		b.WriteString(q)
		b.WriteByte('\n')
	}
	if diag != nil {
		b.WriteString("PC status: ")
		b.WriteString(diag.Format())
		b.WriteByte('\n')
	}
	if r := strings.TrimSpace(lastReply); r != "" {
		b.WriteString("Last advice: ")
		b.WriteString(r)
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// ---------------------------------------------------------------------------
// chatWindow integration for PC help, offline netdiag, and whitelist UI
// ---------------------------------------------------------------------------

func (c *chatWindow) startPCHelp() {
	c.pcHelpMode = true
	c.extraSystemMode = T("prompt.pchelp_system")
	c.backgroundLocal("status.think", func() func() {
		d := collectPCDiag()
		return func() {
			c.pendingDiag = &d
			c.lastDiag = &d
			c.startCapture()
			setFocus(c.hInput)
		}
	})
}

func (c *chatWindow) lastUserQuestion() string {
	for i := len(c.entries) - 1; i >= 0; i-- {
		if c.entries[i].kind == eYou && strings.TrimSpace(c.entries[i].text) != "" {
			return c.entries[i].text
		}
	}
	return ""
}

func (c *chatWindow) copySupportReport() {
	report := buildSupportReport(c.lastUserQuestion(), c.lastDiag, c.lastKitReply())
	if report == "" {
		return
	}
	if copyTextToClipboard(c.hwnd, RedactOutgoingText(report)) {
		c.reportCopyFlash = true
		setWindowText(c.hCopyReportBtn, T("pchelp.report_copied"))
		invalidate(c.hCopyReportBtn)
		procSetTimer.Call(c.hwnd, uintptr(timerReportCopyReset), 1500, 0)
	}
}

func (c *chatWindow) runSuggestedAction() {
	c.runSafeAction(c.suggestedAction)
}

func (c *chatWindow) runSafeAction(act string) {
	if !isAllowedAction(act) {
		return
	}
	switch act {
	case actionCheckNet:
		c.runOfflineNetDiag()
	case actionDownloads:
		c.showRecentDownloadsAction()
	default:
		if err := executeWhitelistedSettingsAction(c.hwnd, act); err != nil {
			c.appendError(err.Error())
		}
	}
}

func (c *chatWindow) runOfflineNetDiag() {
	if c.netDiagBusy {
		return
	}
	c.netDiagBusy = true
	enableWindow(c.hActionBtn, false)
	ep := defaultAPIURL
	if c.client != nil && c.client.endpoint != "" {
		ep = c.client.endpoint
	}
	go func() {
		res := runNetDiag(context.Background(), ep)
		if !isWindow(c.hwnd) {
			return
		}
		runOnUI(c.hwnd, func() {
			c.netDiagBusy = false
			enableWindow(c.hActionBtn, true)
			c.appendMeta(res.Message)
			if res.SuggestWiFi {
				c.suggestedAction = actionOpenWiFi
			} else {
				c.suggestedAction = ""
			}
			c.fitWindow()
		})
	}()
}
