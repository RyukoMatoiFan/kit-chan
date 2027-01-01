//go:build windows

// Black-box QA runner for the built Kit-chan.exe binary.
// Zero external dependencies, zero SendInput on the user desktop, and a strict
// Host Integrity Guard ensuring zero side effects on registry, AppData,
// Desktop/StartMenu shortcuts, or leftover processes.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	procEnumWindows              = user32.NewProc("EnumWindows")
	procEnumChildWindows         = user32.NewProc("EnumChildWindows")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetClassNameW            = user32.NewProc("GetClassNameW")
	procGetWindowTextW           = user32.NewProc("GetWindowTextW")
	procGetWindowRect            = user32.NewProc("GetWindowRect")
	procGetWindowLongW           = user32.NewProc("GetWindowLongW")
	procPostMessageW             = user32.NewProc("PostMessageW")
	procGetWindowDC              = user32.NewProc("GetWindowDC")
	procReleaseDC                = user32.NewProc("ReleaseDC")
	procPrintWindow              = user32.NewProc("PrintWindow")
	procGetGuiResources          = user32.NewProc("GetGuiResources")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procGetDIBits              = gdi32.NewProc("GetDIBits")

	procCreateToolhelp32Snapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = kernel32.NewProc("Process32FirstW")
	procProcess32NextW           = kernel32.NewProc("Process32NextW")
	procOpenProcess              = kernel32.NewProc("OpenProcess")

	procRegOpenKeyExW  = advapi32.NewProc("RegOpenKeyExW")
	procRegEnumValueW  = advapi32.NewProc("RegEnumValueW")
	procRegCloseKey    = advapi32.NewProc("RegCloseKey")
)

const (
	wmLButtonDown       = 0x0201
	wmLButtonUp         = 0x0202
	wmClose             = 0x0010
	gwlExStyle          = ^uintptr(19) // -20
	wsExLayered         = 0x00080000
	pwRenderFullContent = 2
	th32csSnapProcess   = 0x00000002
	hkeyCurrentUser     = uintptr(0x80000001)
	keyRead             = 0x20019
	processQueryLimited = 0x1000
)

type rect struct {
	Left, Top, Right, Bottom int32
}

func (r rect) w() int32 { return r.Right - r.Left }
func (r rect) h() int32 { return r.Bottom - r.Top }

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type processEntry32W struct {
	Size              uint32
	Usage             uint32
	ProcessID         uint32
	DefaultHeapID     uintptr
	ModuleID          uint32
	Threads           uint32
	ParentProcessID   uint32
	PriClassBase      int32
	Flags             uint32
	ExeFile           [260]uint16
}

type winInfo struct {
	HWND    uintptr
	Class   string
	Title   string
	Rect    rect
	ExStyle uintptr
	Visible bool
}

type checkResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type qaReport struct {
	ExePath       string        `json:"exe_path"`
	Version       string        `json:"version"`
	Timestamp     string        `json:"timestamp"`
	HostIntegrity string        `json:"host_integrity"`
	Checks        []checkResult `json:"checks"`
	AllPassed     bool          `json:"all_passed"`
}

// ---------------------------------------------------------------------------
// Host Integrity Guard
// ---------------------------------------------------------------------------

type hostSnapshot struct {
	RunValues     []string
	AppDataFiles  []string
	LocalFiles    []string
	Shortcuts     []string
	KitChanPIDs   []uint32
}

func captureHostSnapshot() hostSnapshot {
	snap := hostSnapshot{
		RunValues:   listHKCURunValues(),
		KitChanPIDs: listProcessesByName("Kit-chan.exe"),
	}
	if ad := os.Getenv("APPDATA"); ad != "" {
		snap.AppDataFiles = listDirRecursive(filepath.Join(ad, "Kit-chan"))
	}
	if lad := os.Getenv("LOCALAPPDATA"); lad != "" {
		snap.LocalFiles = listDirRecursive(filepath.Join(lad, "Kit-chan"))
	}
	home := os.Getenv("USERPROFILE")
	for _, dir := range []string{
		filepath.Join(home, "Desktop"),
		filepath.Join(os.Getenv("APPDATA"), "Microsoft", "Windows", "Start Menu", "Programs"),
	} {
		for _, p := range listDirFlat(dir) {
			if strings.HasSuffix(strings.ToLower(p), ".lnk") {
				snap.Shortcuts = append(snap.Shortcuts, p)
			}
		}
	}
	sort.Strings(snap.Shortcuts)
	return snap
}

func diffHostSnapshots(before, after hostSnapshot) []string {
	var diffs []string
	checkStrings := func(label string, a, b []string) {
		if strings.Join(a, "\n") != strings.Join(b, "\n") {
			diffs = append(diffs, fmt.Sprintf("%s changed (before=%d after=%d)", label, len(a), len(b)))
		}
	}
	checkStrings("HKCU\\Run", before.RunValues, after.RunValues)
	checkStrings("%APPDATA%\\Kit-chan", before.AppDataFiles, after.AppDataFiles)
	checkStrings("%LOCALAPPDATA%\\Kit-chan", before.LocalFiles, after.LocalFiles)
	checkStrings("Desktop/StartMenu shortcuts", before.Shortcuts, after.Shortcuts)

	beforeSet := map[uint32]bool{}
	for _, pid := range before.KitChanPIDs {
		beforeSet[pid] = true
	}
	for _, pid := range after.KitChanPIDs {
		if !beforeSet[pid] {
			diffs = append(diffs, fmt.Sprintf("leaked Kit-chan.exe process PID=%d", pid))
		}
	}
	return diffs
}

func listHKCURunValues() []string {
	sub, _ := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Run`)
	var hKey uintptr
	r, _, _ := procRegOpenKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(sub)), 0, keyRead, uintptr(unsafe.Pointer(&hKey)))
	if r != 0 {
		return nil
	}
	defer procRegCloseKey.Call(hKey)
	var out []string
	nameBuf := make([]uint16, 512)
	for i := uint32(0); ; i++ {
		n := uint32(len(nameBuf))
		res, _, _ := procRegEnumValueW.Call(hKey, uintptr(i), uintptr(unsafe.Pointer(&nameBuf[0])), uintptr(unsafe.Pointer(&n)), 0, 0, 0, 0)
		if res != 0 {
			break
		}
		out = append(out, syscall.UTF16ToString(nameBuf[:n]))
	}
	sort.Strings(out)
	return out
}

func listDirRecursive(root string) []string {
	var out []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out
}

func listDirFlat(root string) []string {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		out = append(out, filepath.Join(root, e.Name()))
	}
	return out
}

func listProcessesByName(name string) []uint32 {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return nil
	}
	defer syscall.CloseHandle(syscall.Handle(snap))
	var pe processEntry32W
	pe.Size = uint32(unsafe.Sizeof(pe))
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	var pids []uint32
	for r != 0 {
		exe := syscall.UTF16ToString(pe.ExeFile[:])
		if strings.EqualFold(exe, name) {
			pids = append(pids, pe.ProcessID)
		}
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	}
	return pids
}

// ---------------------------------------------------------------------------
// Win32 window inspection & PrintWindow pixel oracle
// ---------------------------------------------------------------------------

func enumProcessWindows(pid uint32) []winInfo {
	var res []winInfo
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		var wpid uint32
		procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&wpid)))
		if wpid == pid {
			vis, _, _ := procIsWindowVisible.Call(hwnd)
			if vis != 0 {
				res = append(res, readWinInfo(hwnd, true))
			}
		}
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return res
}

func enumVisibleChildren(parent uintptr) []winInfo {
	var res []winInfo
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis != 0 {
			res = append(res, readWinInfo(hwnd, true))
		}
		return 1
	})
	procEnumChildWindows.Call(parent, cb, 0)
	return res
}

func readWinInfo(hwnd uintptr, vis bool) winInfo {
	cls := make([]uint16, 256)
	nCls, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&cls[0])), uintptr(len(cls)))
	txt := make([]uint16, 256)
	nTxt, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&txt[0])), uintptr(len(txt)))
	var r rect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	ex, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
	return winInfo{
		HWND:    hwnd,
		Class:   syscall.UTF16ToString(cls[:nCls]),
		Title:   syscall.UTF16ToString(txt[:nTxt]),
		Rect:    r,
		ExStyle: ex,
		Visible: vis,
	}
}

func findWindowByClass(pid uint32, className string, timeout time.Duration) (winInfo, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, w := range enumProcessWindows(pid) {
			if w.Class == className {
				return w, true
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return winInfo{}, false
}

func clickWindowCenter(w winInfo) {
	cx := w.Rect.w() / 2
	cy := w.Rect.h() / 2
	lp := uintptr((cy << 16) | (cx & 0xFFFF))
	procPostMessageW.Call(w.HWND, wmLButtonDown, 1, lp)
	procPostMessageW.Call(w.HWND, wmLButtonUp, 0, lp)
}

func captureWindowRGBA(hwnd uintptr) (*image.RGBA, rect, error) {
	var r rect
	procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	w, h := int(r.w()), int(r.h())
	if w <= 0 || h <= 0 {
		return nil, r, fmt.Errorf("empty window rect %+v", r)
	}
	hdcWin, _, _ := procGetWindowDC.Call(hwnd)
	if hdcWin == 0 {
		return nil, r, fmt.Errorf("GetWindowDC failed")
	}
	defer procReleaseDC.Call(hwnd, hdcWin)
	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcWin)
	defer procDeleteDC.Call(hdcMem)
	hbmp, _, _ := procCreateCompatibleBitmap.Call(hdcWin, uintptr(w), uintptr(h))
	defer procDeleteObject.Call(hbmp)
	old, _, _ := procSelectObject.Call(hdcMem, hbmp)
	defer procSelectObject.Call(hdcMem, old)

	ok, _, _ := procPrintWindow.Call(hwnd, hdcMem, pwRenderFullContent)
	if ok == 0 {
		return nil, r, fmt.Errorf("PrintWindow returned 0")
	}
	bmi := bitmapInfoHeader{
		BiSize:     uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		BiWidth:    int32(w),
		BiHeight:   -int32(h),
		BiPlanes:   1,
		BiBitCount: 32,
	}
	buf := make([]byte, w*h*4)
	procGetDIBits.Call(hdcMem, hbmp, 0, uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bmi)), 0)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 4
			img.SetRGBA(x, y, color.RGBA{R: buf[off+2], G: buf[off+1], B: buf[off], A: 255})
		}
	}
	return img, r, nil
}

func savePNG(path string, img image.Image) error {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0644)
}

func auditVisualFrame(chat winInfo, img *image.RGBA, label string) (bool, string) {
	children := enumVisibleChildren(chat.HWND)
	if len(children) == 0 {
		return false, fmt.Sprintf("%s: zero visible child controls", label)
	}
	cw, ch := chat.Rect.w(), chat.Rect.h()
	var issues []string
	var boxes []winInfo

	for _, c := range children {
		rel := rect{
			Left:   c.Rect.Left - chat.Rect.Left,
			Top:    c.Rect.Top - chat.Rect.Top,
			Right:  c.Rect.Right - chat.Rect.Left,
			Bottom: c.Rect.Bottom - chat.Rect.Top,
		}
		if rel.w() <= 0 || rel.h() <= 0 {
			issues = append(issues, fmt.Sprintf("zero-sized %s(%q)", c.Class, c.Title))
			continue
		}
		if rel.Left < -1 || rel.Top < -1 || rel.Right > cw+1 || rel.Bottom > ch+1 {
			issues = append(issues, fmt.Sprintf("clipped %s(%q) rel=%+v win=%dx%d", c.Class, c.Title, rel, cw, ch))
		}
		// Pixel oracle on visible labeled buttons wide enough to show text
		if c.Class == "Button" && strings.TrimSpace(c.Title) != "" && rel.w() >= 56 && rel.h() >= 24 {
			// For icon+label tool buttons (width >= 68, near bottom), verify text area x>=28 has dark pixels
			xStart := int(rel.Left) + 4
			if rel.Top > ch-80 && rel.w() >= 68 {
				xStart = int(rel.Left) + 28
			}
			xEnd := min(int(rel.Right)-4, img.Bounds().Dx())
			yStart := max(int(rel.Top)+4, 0)
			yEnd := min(int(rel.Bottom)-4, img.Bounds().Dy())
			dark := 0
			for y := yStart; y < yEnd; y++ {
				for x := xStart; x < xEnd; x++ {
					px := img.RGBAAt(x, y)
					if int(px.R)+int(px.G)+int(px.B) < 420 {
						dark++
					}
				}
			}
			if dark < 12 {
				issues = append(issues, fmt.Sprintf("missing rendered text in Button(%q) darkPx=%d", c.Title, dark))
			}
		}
		boxes = append(boxes, winInfo{Class: c.Class, Title: c.Title, Rect: rel})
	}

	// Check pairwise overlaps among visible children
	for i := 0; i < len(boxes); i++ {
		for j := i + 1; j < len(boxes); j++ {
			a, b := boxes[i].Rect, boxes[j].Rect
			ix := min(a.Right, b.Right) - max(a.Left, b.Left)
			iy := min(a.Bottom, b.Bottom) - max(a.Top, b.Top)
			if ix > 2 && iy > 2 {
				issues = append(issues, fmt.Sprintf("overlap %s(%q) & %s(%q) %dx%d", boxes[i].Class, boxes[i].Title, boxes[j].Class, boxes[j].Title, ix, iy))
			}
		}
	}

	if len(issues) > 0 {
		return false, fmt.Sprintf("%s: %s", label, strings.Join(issues, "; "))
	}
	return true, fmt.Sprintf("%s: %d visible controls OK, 0 overlaps, all button labels rendered", label, len(children))
}

// Exercise the embedded editor through WM_COMMAND and verify its child controls.
func profilePanelQA(chat winInfo, pid uint32, cycles int, out string) (bool, string) {
	const (
		wmCommand = 0x111
		open      = 740
		save      = 743
		back      = 413
	)
	send := user32.NewProc("SendMessageTimeoutW")
	child := user32.NewProc("GetDlgItem")
	command := func(id uintptr) bool {
		var result uintptr
		ok, _, _ := send.Call(chat.HWND, wmCommand, id, 0, 2, 2000, uintptr(unsafe.Pointer(&result)))
		h, _, _ := child.Call(chat.HWND, save)
		visible, _, _ := procIsWindowVisible.Call(h)
		return ok != 0 && h != 0 && (visible != 0) == (id == open)
	}
	if !command(open) {
		return false, "profile did not open"
	}
	time.Sleep(150 * time.Millisecond)
	img, _, err := captureWindowRGBA(chat.HWND)
	if err != nil {
		return false, err.Error()
	}
	if err = savePNG(filepath.Join(out, "profile.png"), img); err != nil {
		return false, err.Error()
	}
	visual, detail := auditVisualFrame(readWinInfo(chat.HWND, true), img, "profile")
	if !command(back) || !command(open) || !command(back) {
		return false, "profile warmup failed"
	}
	time.Sleep(150 * time.Millisecond)
	g, u, ok := guiHandles(pid)
	for i := 0; i < cycles; i++ {
		if !command(open) || !command(back) {
			return false, fmt.Sprintf("profile cycle %d failed", i)
		}
	}
	time.Sleep(150 * time.Millisecond)
	g2, u2, ok2 := guiHandles(pid)
	return visual && ok && ok2 && g2 <= g && u2 <= u, fmt.Sprintf("%s cycles=%d GDI %d->%d USER %d->%d", detail, cycles, g, g2, u, u2)
}

func guiHandles(pid uint32) (gdi, user uint32, ok bool) {
	h, _, _ := procOpenProcess.Call(processQueryLimited, 0, uintptr(pid))
	if h == 0 {
		return 0, 0, false
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	g, _, _ := procGetGuiResources.Call(h, 0)
	u, _, _ := procGetGuiResources.Call(h, 1)
	return uint32(g), uint32(u), g > 0 && u > 0
}

func seedTopics(dir string, active bool) error {
	at := time.Now().Add(-24 * time.Hour)
	sessions := []map[string]any{{"id": "empty", "updated_at": time.Now(), "messages": []any{}}}
	for i, title := range []string{"Сад", "Поездка", "Книги"} {
		sessions = append(sessions, map[string]any{
			"id": title, "title": title, "icon": []string{"🌱", "✈️", "📚"}[i],
			"is_topic": true, "pinned": true, "updated_at": at,
		})
	}
	id := "empty"
	if active {
		id = "Сад"
		sessions[1]["messages"] = []map[string]string{
			{"role": "user", "content": "Что посадить на балконе?"},
			{"role": "assistant", "content": "🎄 **жирный** текст и `код`\n- Базилик\n- Мята\n```cmd\nchkdsk C:\n```\n> Совет на зиму"},
		}
		sessions[1]["dates"] = []time.Time{at, at}
	}
	raw, err := json.Marshal(map[string]any{"version": 3, "active_id": id, "sessions": sessions})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "history.json"), raw, 0600)
}

// Count connected blushFill regions, so text cannot split a chip and
// two side-by-side chips cannot be mistaken for one wide control.
func topicRegions(img *image.RGBA) int {
	bounds := img.Bounds()
	seen := make([]bool, bounds.Dx()*bounds.Dy())
	var stack []image.Point
	visit := func(p image.Point) {
		if !p.In(bounds) || img.RGBAAt(p.X, p.Y) != (color.RGBA{253, 238, 232, 255}) {
			return
		}
		i := img.PixOffset(p.X, p.Y) / 4
		if !seen[i] {
			seen[i] = true
			stack = append(stack, p)
		}
	}
	count := 0
	for y := 0; y < bounds.Dy(); y++ {
		for x := 0; x < bounds.Dx(); x++ {
			visit(image.Pt(x, y))
			area := 0
			for len(stack) > 0 {
				p := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				area++
				visit(image.Pt(p.X+1, p.Y))
				visit(image.Pt(p.X-1, p.Y))
				visit(image.Pt(p.X, p.Y+1))
				visit(image.Pt(p.X, p.Y-1))
			}
			if area > 500 {
				count++
			}
		}
	}
	return count
}

func auditTopicFrame(exe, out, name string, env []string, active, keep bool) (bool, string) {
	root, err := os.MkdirTemp(filepath.Join(".private", "tmp"), "qa-"+name+"-")
	if err != nil {
		return false, err.Error()
	}
	if !keep {
		defer os.RemoveAll(root)
	}
	dir, err := filepath.Abs(root)
	if err != nil {
		return false, err.Error()
	}
	if err := seedTopics(dir, active); err != nil {
		return false, err.Error()
	}
	cmd := exec.Command(exe, "--portable")
	cmd.Dir = dir
	cmd.Env = append(env, "KITCHAN_DATA_DIR="+dir, "KITCHAN_STORE="+filepath.Join(dir, "key.dat"))
	if err := cmd.Start(); err != nil {
		return false, err.Error()
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	pid := uint32(cmd.Process.Pid)
	mascot, ok := findWindowByClass(pid, "KitChanMascot", 6*time.Second)
	if !ok {
		return false, "missing mascot"
	}
	clickWindowCenter(mascot)
	chat, ok := findWindowByClass(pid, "KitChanChat", 4*time.Second)
	if !ok {
		return false, "missing chat"
	}
	time.Sleep(900 * time.Millisecond)
	chat = readWinInfo(chat.HWND, true)
	img, _, err := captureWindowRGBA(chat.HWND)
	if err != nil {
		return false, err.Error()
	}
	if err := savePNG(filepath.Join(out, "live_"+name+".png"), img); err != nil {
		return false, err.Error()
	}
	ok, detail := auditVisualFrame(chat, img, name)
	layered := chat.ExStyle&wsExLayered != 0
	want := 4 // create chip and three pinned topics
	if active {
		want = 1 // return banner
		// Exclude the header icon and composer. The seeded transcript must
		// contain both the tree and a full code card, not just inline code.
		cream, green := 0, 0
		w, h := img.Bounds().Dx(), img.Bounds().Dy()
		for y := h / 6; y < h*4/5; y++ {
			for x := 0; x < w; x++ {
				c := img.RGBAAt(x, y)
				if c == (color.RGBA{245, 241, 234, 255}) {
					cream++
				}
				if int(c.G) > int(c.R)+25 && int(c.G) > int(c.B)+25 {
					green++
				}
			}
		}
		detail += fmt.Sprintf("; code_fill=%d tree_green=%d", cream, green)
		ok = ok && cream > 2000 && green > 0
		buttons := map[string]rect{}
		for _, child := range enumVisibleChildren(chat.HWND) {
			if child.Class == "Button" {
				buttons[child.Title] = child.Rect
			}
		}
		notes, menu, closeBtn := buttons["Конспект"], buttons["Меню"], buttons["Свернуть чат"]
		if notes.w() <= 0 || menu.w() <= 0 || closeBtn.w() <= 0 || notes.Right > menu.Left || menu.Right > closeBtn.Left {
			return false, fmt.Sprintf("%s; invalid header notes=%+v menu=%+v close=%+v", detail, notes, menu, closeBtn)
		}
	}
	regions := topicRegions(img)
	return ok && !layered && regions == want, fmt.Sprintf("%s; layered=%t blush_regions=%d want=%d", detail, layered, regions, want)
}

func main() {
	if !run() {
		os.Exit(1)
	}
}

func run() bool {
	exeFlag := flag.String("exe", "dist/Kit-chan.exe", "path to built Kit-chan.exe")
	outFlag := flag.String("out", ".private/tmp/qa-artifacts", "output directory for screenshots and JSON report")
	soakCycles := flag.Int("soak", 10, "number of open/close cycles for GDI/USER handle soak")
	keepSandbox := flag.Bool("keep", false, "keep temporary sandbox folder after run")
	flag.BoolVar(keepSandbox, "keep-sandbox", false, "keep temporary sandbox folders after run")
	flag.Parse()

	exePath, err := filepath.Abs(*exeFlag)
	if err != nil || !fileExists(exePath) {
		fmt.Fprintf(os.Stderr, "FAIL: exe not found: %s\n", *exeFlag)
		return false
	}
	outDir, _ := filepath.Abs(*outFlag)
	_ = os.MkdirAll(outDir, 0755)

	// Host Integrity Guard snapshot BEFORE any test runs
	beforeHost := captureHostSnapshot()

	// Isolated sandbox outside AppData/LocalAppData
	sandboxRoot, _ := filepath.Abs(filepath.Join(".private", "tmp", fmt.Sprintf("qa-blackbox-%d", time.Now().UnixNano())))
	storeDir := filepath.Join(sandboxRoot, "store")
	_ = os.MkdirAll(storeDir, 0700)
	if !*keepSandbox {
		defer os.RemoveAll(sandboxRoot)
	}

	// Local-only mock SSE server (0 external internet calls)
	var apiHits atomic.Int32
	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"QA mock reply\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer mockSrv.Close()

	baseEnv := append(os.Environ(),
		"KITCHAN_STORE="+storeDir,
		"KITCHAN_API_URL="+mockSrv.URL+"/v1/chat/completions",
		"KITCHAN_NO_UPDATE=1",
		"KITCHAN_LOCALE=ru",
	)

	var spawned []*exec.Cmd
	killAllSpawned := func() {
		for _, c := range spawned {
			if c != nil && c.Process != nil {
				_ = c.Process.Kill()
				_, _ = c.Process.Wait()
			}
		}
		spawned = nil
	}
	defer killAllSpawned()

	launch := func() (*exec.Cmd, error) {
		cmd := exec.Command(exePath, "--portable")
		cmd.Dir = sandboxRoot
		cmd.Env = baseEnv
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		spawned = append(spawned, cmd)
		return cmd, nil
	}

	report := qaReport{
		ExePath:   exePath,
		Timestamp: time.Now().Format(time.RFC3339),
		AllPassed: true,
	}
	add := func(name string, pass bool, detail string) {
		report.Checks = append(report.Checks, checkResult{Name: name, Passed: pass, Detail: detail})
		if !pass {
			report.AllPassed = false
		}
		status := "PASS"
		if !pass {
			status = "FAIL"
		}
		fmt.Printf("[%s] %-32s %s\n", status, name, detail)
	}

	// 1. Version check
	versionCmd := exec.Command(exePath, "--version")
	versionCmd.Env = baseEnv
	verOut, err := versionCmd.CombinedOutput()
	ver := strings.TrimSpace(string(verOut))
	report.Version = ver
	add("version_flag", err == nil && strings.HasPrefix(ver, "v"), fmt.Sprintf("version=%q err=%v", ver, err))

	// 2. Launch + Mascot + Chat open + DWM invariant
	mainCmd, err := launch()
	if err != nil {
		add("launch_portable", false, err.Error())
	} else {
		pid := uint32(mainCmd.Process.Pid)
		mascot, okM := findWindowByClass(pid, "KitChanMascot", 6*time.Second)
		if !okM {
			add("launch_portable", false, "KitChanMascot window did not appear")
		} else {
			clickWindowCenter(mascot)
			chat, okC := findWindowByClass(pid, "KitChanChat", 4*time.Second)
			if !okC {
				add("launch_portable", false, "KitChanChat did not open on mascot click")
			} else {
				layered := chat.ExStyle&wsExLayered != 0
				okGeo := !layered && chat.Rect.w() >= 380 && chat.Rect.h() >= 360
				add("launch_and_dwm_invariant", okGeo, fmt.Sprintf("pid=%d chat=%dx%d layered=%t", pid, chat.Rect.w(), chat.Rect.h(), layered))

				// 3. First-frame (t+250ms) and steady-state (t+900ms) PrintWindow Visual Pixel Oracle
				time.Sleep(250 * time.Millisecond)
				img1, _, err1 := captureWindowRGBA(chat.HWND)
				if err1 != nil {
					add("visual_first_frame_oracle", false, err1.Error())
				} else {
					_ = savePNG(filepath.Join(outDir, "live_first_frame.png"), img1)
					ok1, d1 := auditVisualFrame(chat, img1, "t+250ms")
					add("visual_first_frame_oracle", ok1, d1)
				}

				time.Sleep(700 * time.Millisecond)
				img2, _, err2 := captureWindowRGBA(chat.HWND)
				if err2 != nil {
					add("visual_steady_oracle", false, err2.Error())
				} else {
					_ = savePNG(filepath.Join(outDir, "live_steady.png"), img2)
					ok2, d2 := auditVisualFrame(chat, img2, "t+950ms")
					add("visual_steady_oracle", ok2, d2)
				}

				profileOK, profileDetail := profilePanelQA(chat, pid, *soakCycles, outDir)
				add("profile_panel", profileOK, profileDetail)

				// 4. Real Open/Close Resource Soak (WM_CLOSE to hide, mascot click to reopen; 2 warmup cycles for Windows TSF/IME)
				cycleOpenClose := func() bool {
					procPostMessageW.Call(chat.HWND, wmClose, 0, 0)
					deadline := time.Now().Add(2 * time.Second)
					hidden := false
					for time.Now().Before(deadline) {
						vis, _, _ := procIsWindowVisible.Call(chat.HWND)
						if vis == 0 {
							hidden = true
							break
						}
						time.Sleep(40 * time.Millisecond)
					}
					if !hidden {
						return false
					}
					clickWindowCenter(mascot)
					deadline = time.Now().Add(2 * time.Second)
					for time.Now().Before(deadline) {
						vis, _, _ := procIsWindowVisible.Call(chat.HWND)
						if vis != 0 {
							return true
						}
						time.Sleep(40 * time.Millisecond)
					}
					return false
				}
				warmupOK := cycleOpenClose() && cycleOpenClose()
				time.Sleep(200 * time.Millisecond)
				g0, u0, okG0 := guiHandles(pid)
				cyclesOK := warmupOK
				for i := 0; i < *soakCycles && cyclesOK; i++ {
					cyclesOK = cycleOpenClose()
				}
				time.Sleep(150 * time.Millisecond)
				g1, u1, okG1 := guiHandles(pid)
				if okG0 && okG1 && cyclesOK {
					dg := int(g1) - int(g0)
					du := int(u1) - int(u0)
					add("resource_soak_gdi_user", dg <= 2 && du <= 2, fmt.Sprintf("real_close_open=%d GDI %d->%d (d=%+d) USER %d->%d (d=%+d)", *soakCycles, g0, g1, dg, u0, u1, du))
				} else {
					add("resource_soak_gdi_user", false, fmt.Sprintf("cyclesOK=%t GetGuiResources=(%t,%t)", cyclesOK, okG0, okG1))
				}

				// 5. Single-instance race (2 extra concurrent launches against same store)
				dup1, _ := launch()
				dup2, _ := launch()
				time.Sleep(1600 * time.Millisecond)
				alive := 0
				for _, c := range []*exec.Cmd{mainCmd, dup1, dup2} {
					if c != nil && c.Process != nil && isPIDAlive(uint32(c.Process.Pid)) {
						alive++
					}
				}
				add("single_instance_race", alive == 1, fmt.Sprintf("alive_after_3_launches=%d (want 1)", alive))

				// 6. Crash recovery (hard kill -> validate store JSON -> clean relaunch)
				killAllSpawned()
				time.Sleep(350 * time.Millisecond)
				jsonOK := true
				jsonDetail := "all store JSON files valid"
				_ = filepath.Walk(storeDir, func(p string, info os.FileInfo, err error) error {
					if err == nil && !info.IsDir() && strings.HasSuffix(strings.ToLower(p), ".json") {
						raw, rerr := os.ReadFile(p)
						if rerr != nil || !json.Valid(raw) {
							jsonOK = false
							jsonDetail = fmt.Sprintf("corrupt JSON after kill: %s", filepath.Base(p))
						}
					}
					return nil
				})
				relaunch, rerr := launch()
				relaunchOK := false
				if rerr == nil {
					_, relaunchOK = findWindowByClass(uint32(relaunch.Process.Pid), "KitChanMascot", 5*time.Second)
				}
				add("crash_recovery_after_kill", jsonOK && relaunchOK, fmt.Sprintf("%s; relaunch_mascot=%t", jsonDetail, relaunchOK))
			}
		}
	}

	// Ensure all test processes are terminated cleanly before Host Integrity Guard
	killAllSpawned()
	for _, name := range []string{"topics_welcome", "topic_active"} {
		ok, detail := auditTopicFrame(exePath, outDir, name, baseEnv, name == "topic_active", *keepSandbox)
		add(name, ok, detail)
	}
	time.Sleep(400 * time.Millisecond)

	// Host Integrity Guard verification AFTER run
	afterHost := captureHostSnapshot()
	diffs := diffHostSnapshots(beforeHost, afterHost)
	if len(diffs) == 0 {
		report.HostIntegrity = "CLEAN"
		add("host_integrity_guard", true, fmt.Sprintf("0 registry/AppData/shortcut/process leaks (mock_api_hits=%d)", apiHits.Load()))
	} else {
		report.HostIntegrity = "VIOLATION: " + strings.Join(diffs, "; ")
		add("host_integrity_guard", false, report.HostIntegrity)
	}

	repBytes, _ := json.MarshalIndent(report, "", "  ")
	repPath := filepath.Join(outDir, "blackbox_qa_report.json")
	_ = os.WriteFile(repPath, repBytes, 0644)
	fmt.Printf("Report written: %s\n", repPath)

	return report.AllPassed
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func isPIDAlive(pid uint32) bool {
	for _, p := range listProcessesByName("Kit-chan.exe") {
		if p == pid {
			return true
		}
	}
	return false
}
