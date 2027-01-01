//go:build windows

package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	uiaWatchdog        = 5000 * time.Millisecond
	maxStuckUIAWorkers = 2
	uiaSnapshotTTL     = 2 * time.Minute
	maxUIElements      = 60
	maxUIACandidates   = 2 * maxUIElements
	maxUIANodesWalked  = 1000
)

type uiaWorkerPool struct {
	Hooks          uiaHooks
	Timeout        time.Duration
	mu             sync.Mutex
	running, stuck int
	generation     uint64
	last           *uiSnapshot
}

func validateSnapshot(s *uiSnapshot, now time.Time, fgHWND uintptr, fgPID uint32) error {
	if s == nil || now.Before(s.CreatedAt) || now.Sub(s.CreatedAt) >= uiaSnapshotTTL || s.TargetHWND != fgHWND || !s.matchesPID(fgPID) {
		return errUIAUnavailable
	}
	return nil
}

func (p *uiaWorkerPool) cached(id string) *uiSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.last
	if s == nil || s.ID != id || validateSnapshot(s, time.Now(), s.TargetHWND, s.TargetPID) != nil {
		return nil
	}
	return s
}

func (p *uiaWorkerPool) Snapshot(ctx context.Context, target uintptr) (*uiSnapshot, error) {
	return p.snapshot(ctx, target, true, false)
}

func (p *uiaWorkerPool) SnapshotForScreen(ctx context.Context, target uintptr) (*uiSnapshot, error) {
	return p.snapshot(ctx, target, false, false)
}

func (p *uiaWorkerPool) snapshot(ctx context.Context, target uintptr, collectElements, selected bool) (*uiSnapshot, error) {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = uiaWatchdog
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	p.mu.Lock()
	// Reserve against the worst case before launch, even for simultaneous callers.
	if ctx.Err() != nil || p.running+p.stuck >= maxStuckUIAWorkers {
		p.mu.Unlock()
		return nil, errUIAUnavailable
	}
	p.running++
	p.generation++
	gen := p.generation
	p.last = nil
	p.mu.Unlock()

	done := make(chan struct{})
	var s *uiSnapshot
	var err error
	abandoned := false
	go func() {
		query := p.Hooks.Query
		if query == nil {
			query = func(qctx context.Context, h uintptr) (*uiSnapshot, error) {
				return queryUIAMode(qctx, h, collectElements, selected)
			}
		}
		s, err = query(ctx, target)
		if collectElements && p.Hooks.Query == nil && err == nil && s != nil && len(s.Elements) == 0 {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(375 * time.Millisecond):
				s, err = query(ctx, target)
			}
		}
		p.mu.Lock()
		if abandoned {
			p.stuck--
		} else {
			p.running--
		}
		close(done)
		p.mu.Unlock()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		p.mu.Lock()
		select {
		case <-done:
		default:
			abandoned = true
			p.running--
			p.stuck++
		}
		p.mu.Unlock()
		return nil, errUIAUnavailable
	}
	deadline, _ := ctx.Deadline()
	if ctx.Err() != nil || !time.Now().Before(deadline) {
		return nil, errUIAUnavailable
	}
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, errUIAUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen == p.generation {
		p.last = s
	}
	return s, nil
}

var (
	clsidCUIAutomation = winGUID{0xff48dba4, 0x60ef, 0x4201, [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	iidIUIAutomation   = winGUID{0x30cbe57d, 0xd9d0, 0x452a, [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee}}
	uiaOLEAut          = syscall.NewLazyDLL("oleaut32.dll")
	uiaFreeString      = uiaOLEAut.NewProc("SysFreeString")
	uiaStringLen       = uiaOLEAut.NewProc("SysStringLen")
	uiaTypes           = map[int32]string{50000: "Button", 50002: "CheckBox", 50003: "ComboBox", 50004: "Edit", 50005: "Hyperlink", 50007: "ListItem", 50011: "MenuItem", 50019: "TabItem", 50015: "Slider", 50013: "RadioButton", 50024: "TreeItem", 50031: "SplitButton", 50035: "HeaderItem"}
)

// UIAutomationClient.h: IUnknown, IUIAutomation, IUIAutomationTreeWalker
// and IUIAutomationElement share the same first three slots.
type uiaObject struct{ vt *[44]uintptr }

func (o *uiaObject) release() { syscall.SyscallN(o.vt[2], uintptr(unsafe.Pointer(o))) }
func (o *uiaObject) get(slot int, out unsafe.Pointer) bool {
	hr, _, _ := syscall.SyscallN(o.vt[slot], uintptr(unsafe.Pointer(o)), uintptr(out))
	return int32(hr) == 0
}
func (o *uiaObject) navigate(slot int, node *uiaObject) (*uiaObject, error) {
	var next *uiaObject
	hr, _, _ := syscall.SyscallN(o.vt[slot], uintptr(unsafe.Pointer(o)), uintptr(unsafe.Pointer(node)), uintptr(unsafe.Pointer(&next)))
	if int32(hr) != 0 {
		return nil, errUIAUnavailable
	}
	return next, nil
}

type comVariant struct {
	vt  uint16
	r1  uint16
	r2  uint16
	r3  uint16
	val uintptr
	pad uintptr
}

const (
	uiaPropIsPassword   = 30019
	uiaTreeScopeSubtree = 7
	vtBool              = 11
	variantTrue         = 0xFFFF
)

// collectPasswordRects uses native UIA FindAll(Subtree, IsPassword=TRUE) so
// password fields are never missed on large DOMs/windows with >1000 nodes.
func collectPasswordRects(api, root *uiaObject, s *uiSnapshot) error {
	var cond, arr *uiaObject
	v := comVariant{vt: vtBool, val: variantTrue}
	hr, _, _ := syscall.SyscallN(api.vt[23], uintptr(unsafe.Pointer(api)), uiaPropIsPassword, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&cond)))
	if int32(hr) != 0 || cond == nil {
		return errUIAUnavailable
	}
	defer cond.release()

	hr, _, _ = syscall.SyscallN(root.vt[6], uintptr(unsafe.Pointer(root)), uiaTreeScopeSubtree, uintptr(unsafe.Pointer(cond)), uintptr(unsafe.Pointer(&arr)))
	if int32(hr) != 0 || arr == nil {
		return errUIAUnavailable
	}
	defer arr.release()

	var n int32
	hr, _, _ = syscall.SyscallN(arr.vt[3], uintptr(unsafe.Pointer(arr)), uintptr(unsafe.Pointer(&n)))
	if int32(hr) != 0 || n < 0 {
		return errUIAUnavailable
	}
	for i := int32(0); i < n; i++ {
		var el *uiaObject
		hr, _, _ = syscall.SyscallN(arr.vt[4], uintptr(unsafe.Pointer(arr)), uintptr(i), uintptr(unsafe.Pointer(&el)))
		if int32(hr) != 0 || el == nil {
			return errUIAUnavailable
		}
		var off int32
		var r rect
		okRect := el.get(43, unsafe.Pointer(&r))
		okOff := el.get(38, unsafe.Pointer(&off))
		el.release()
		if !okRect {
			return errUIAUnavailable
		}
		if okOff && off != 0 {
			continue
		}
		if r.w() > 0 && r.h() > 0 {
			s.PasswordRects = append(s.PasswordRects, r)
		}
	}
	return nil
}

// IUIAutomationElement::GetRuntimeId returns a caller-owned SAFEARRAY of LONGs.
func (o *uiaObject) runtimeID() string {
	var a uintptr
	if !o.get(4, unsafe.Pointer(&a)) || a == 0 {
		return ""
	}
	defer uiaOLEAut.NewProc("SafeArrayDestroy").Call(a)
	dim, _, _ := uiaOLEAut.NewProc("SafeArrayGetDim").Call(a)
	size, _, _ := uiaOLEAut.NewProc("SafeArrayGetElemsize").Call(a)
	var lo, hi int32
	l, _, _ := uiaOLEAut.NewProc("SafeArrayGetLBound").Call(a, 1, uintptr(unsafe.Pointer(&lo)))
	h, _, _ := uiaOLEAut.NewProc("SafeArrayGetUBound").Call(a, 1, uintptr(unsafe.Pointer(&hi)))
	n := int64(hi) - int64(lo) + 1
	if dim != 1 || size != 4 || l != 0 || h != 0 || n <= 0 || n > 256 {
		return ""
	}
	var data *byte
	hr, _, _ := uiaOLEAut.NewProc("SafeArrayAccessData").Call(a, uintptr(unsafe.Pointer(&data)))
	if hr != 0 {
		return ""
	}
	defer uiaOLEAut.NewProc("SafeArrayUnaccessData").Call(a)
	if data == nil {
		return ""
	}
	return hex.EncodeToString(unsafe.Slice(data, 4*n))
}

func (o *uiaObject) label(slot int) string {
	var p *uint16
	if !o.get(slot, unsafe.Pointer(&p)) || p == nil {
		return ""
	}
	defer uiaFreeString.Call(uintptr(unsafe.Pointer(p)))
	n, _, _ := uiaStringLen.Call(uintptr(unsafe.Pointer(p)))
	if n > 1024 {
		return ""
	}
	return RedactOutgoingText(syscall.UTF16ToString(unsafe.Slice(p, n)))
}
func (o *uiaObject) readElement(s *uiSnapshot, anc []string) error {
	var password, off, enabled, kind int32
	if !o.get(35, unsafe.Pointer(&password)) {
		return nil
	}
	if password != 0 {
		var r rect
		if !o.get(43, unsafe.Pointer(&r)) {
			return errUIAUnavailable
		}
		if r.w() > 0 && r.h() > 0 {
			s.PasswordRects = append(s.PasswordRects, r)
		}
		return nil // Never request Name or Value for password controls.
	}
	if len(s.Elements) >= maxUIACandidates {
		return nil
	}
	if !o.get(21, unsafe.Pointer(&kind)) {
		return nil
	}
	control := uiaTypes[kind]
	if s.textFirst && kind == 50020 {
		control = "Text"
	}
	if control == "" {
		return nil
	}
	if !o.get(38, unsafe.Pointer(&off)) || !o.get(28, unsafe.Pointer(&enabled)) {
		return nil
	}
	if off != 0 || enabled == 0 {
		return nil
	}
	var r rect
	if !o.get(43, unsafe.Pointer(&r)) {
		return nil
	}
	if r.w() <= 0 || r.h() <= 0 {
		return nil
	}
	var name *uint16
	if !o.get(23, unsafe.Pointer(&name)) {
		return nil
	}
	el := uiElement{AutomationId: o.label(29), Ancestors: append([]string(nil), anc...), RuntimeID: o.runtimeID(), ID: len(s.Elements) + 1, ControlType: control, IsEnabled: true, Rect: r}
	if name != nil {
		defer uiaFreeString.Call(uintptr(unsafe.Pointer(name)))
		n, _, _ := uiaStringLen.Call(uintptr(unsafe.Pointer(name)))
		if n > 32768 {
			return nil
		}
		raw := syscall.UTF16ToString(unsafe.Slice(name, n))
		if s.entities != nil {
			s.entities.collect(raw)
		}
		el.nameHash = sha256.Sum256([]byte(normalizeControlName(raw)))
		el.Name = RedactOutgoingText(raw)
	}
	s.Elements = append(s.Elements, el)
	return nil
}

// Each non-root invocation owns one reference. Obtain the sibling before
// releasing the current node. The root is released by queryUIAMode.
func walkUIA(ctx context.Context, walker, node *uiaObject, s *uiSnapshot, remaining *int, root bool, anc []string) (*uiaObject, error) {
	if !root {
		defer node.release()
	}
	if ctx.Err() != nil {
		return nil, errUIAUnavailable
	}
	if *remaining == 0 || len(s.Elements) >= maxUIACandidates {
		return nil, nil
	}
	*remaining--
	if err := node.readElement(s, anc); err != nil {
		return nil, err
	}
	if *remaining == 0 || len(s.Elements) >= maxUIACandidates {
		return nil, nil
	}
	var pwd int32
	if node.get(35, unsafe.Pointer(&pwd)) && pwd == 0 {
		if name := node.label(23); name != "" {
			anc = append(anc, name)
			if len(anc) > 6 {
				anc = anc[1:]
			}
		}
	}
	child, err := walker.navigate(4, node)
	if err != nil {
		child = nil
	}
	for child != nil {
		next, werr := walkUIA(ctx, walker, child, s, remaining, false, anc)
		if werr != nil {
			if next != nil {
				next.release()
			}
			return nil, werr
		}
		child = next
		if *remaining == 0 || len(s.Elements) >= maxUIACandidates {
			if child != nil {
				child.release()
			}
			return nil, nil
		}
	}
	if root {
		return nil, nil
	}
	next, err := walker.navigate(6, node)
	if err != nil {
		return nil, nil
	}
	return next, nil
}

func activeHWND() uintptr      { h, _, _ := procGetForegroundWindow.Call(); return h }
func coachTargetHWND() uintptr { h, _ := coachTarget(); return h }
func coachTarget() (uintptr, bool) {
	fg := activeHWND()
	if isTrackableExternalWindow(fg) {
		root := rootWindow(fg)
		lastExternalHwnd.Store(root)
		return root, false
	}
	return lastExternalForegroundWindow()
}

func coachForeground(fg uintptr, pid func(uintptr) uint32, last func() uintptr) uintptr {
	if fg != 0 && int(pid(fg)) != os.Getpid() {
		return fg
	}
	return last()
}

func windowPID(h uintptr) uint32 {
	var pid uint32
	procGetWindowThreadProcId.Call(h, uintptr(unsafe.Pointer(&pid)))
	return pid
}

func guardSnapshot(s *uiSnapshot, mr rect) error {
	return guardUIATarget(s, mr, false)
}

// Only an explicitly selected UIA tree may be read in the background.
// Screen capture and overlay validation always require the foreground guard.
func guardUIATarget(s *uiSnapshot, mr rect, selected bool) error {
	if s == nil || s.TargetHWND == 0 || s.TargetPID == 0 || s.WindowRect.w() <= 0 || s.WindowRect.h() <= 0 {
		return errUIAUnavailable
	}
	desktop := inputDesktopName()
	if !strings.EqualFold(desktop, "Default") {
		return wrapPrivacyError("agent.private_secure")
	}
	if safety, reason := classifyWindowReason(inspectWindow(s.TargetHWND, desktop)); safety != WindowSafe {
		return wrapPrivacyError(reason)
	}
	if s.Anchor.FrameHWND != 0 {
		if windowAnchor(s.TargetHWND) != s.Anchor {
			return errUIAUnavailable
		}
		if child := s.Anchor.ContentHWND; child != 0 {
			if safety, reason := classifyWindowReason(inspectWindow(child, desktop)); safety != WindowSafe {
				return wrapPrivacyError(reason)
			}
		}
	}
	if inputDesktopName() != desktop {
		return wrapPrivacyError("agent.private_secure")
	}
	h := s.TargetHWND
	if selected {
		if !isTrackableExternalWindow(h) {
			return errNoTargetWindow
		}
	} else {
		h = coachTargetHWND()
	}
	if validateSnapshot(s, time.Now(), h, windowPID(h)) != nil || getWindowRect(h) != s.WindowRect || s.dpi != 0 && s.dpi != windowDPI(h) || targetMonitorRect(h) != mr {
		return errUIAUnavailable
	}
	return nil
}

func queryUIA(ctx context.Context, h uintptr) (*uiSnapshot, error) {
	return queryUIAMode(ctx, h, true, false)
}

func prioritizeContent(s *uiSnapshot) {
	s.matchedElements = len(s.Elements)
	r := s.WindowRect
	navigation := func(el uiElement) bool {
		return el.ControlType == "TabItem" || el.Rect.Right <= r.Left+r.w()/4 || el.Rect.Bottom <= r.Top+r.h()/10
	}
	sort.SliceStable(s.Elements, func(i, j int) bool { return !navigation(s.Elements[i]) && navigation(s.Elements[j]) })
	if len(s.Elements) > maxUIElements {
		s.Elements = s.Elements[:maxUIElements]
	}
	for i := range s.Elements {
		s.Elements[i].ID = i + 1
	}
}

func processElevated(pid uint32) (bool, bool) {
	h, err := syscall.OpenProcess(0x1000, false, pid) // PROCESS_QUERY_LIMITED_INFORMATION
	if err != nil {
		return false, false
	}
	defer syscall.CloseHandle(h)
	var token syscall.Token
	if syscall.OpenProcessToken(h, syscall.TOKEN_QUERY, &token) != nil {
		return false, false
	}
	defer token.Close()
	var elevated, size uint32
	err = syscall.GetTokenInformation(token, syscall.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &size)
	return elevated != 0, err == nil
}

func queryUIAMode(ctx context.Context, h uintptr, collectElements, selected bool) (*uiSnapshot, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restore, err := physicalPixels()
	if err != nil {
		return nil, err
	}
	defer restore()
	hr, _, _ := procCoInitializeEx.Call(0, 0) // COINIT_MULTITHREADED
	if int32(hr) < 0 {
		return nil, errUIAUnavailable
	}
	defer procCoUninitialize.Call()
	s := &uiSnapshot{textFirst: ctx.Value(textFirstKey{}) != nil, entities: scamEntities{}, TargetHWND: h, dpi: windowDPI(h), TargetPID: windowPID(h), WindowRect: getWindowRect(h), CreatedAt: time.Now()}
	if info := inspectWindow(h, inputDesktopName()); info.Process != "" || info.Title != "" {
		s.ProcessName = filepath.Base(info.Process)
		s.entities.collect(info.Title)
		s.WindowTitle = RedactOutgoingText(info.Title)
	}
	s.Anchor = windowAnchor(h)
	for retry := 0; s.Anchor.ContentPID == 0 && s.Anchor.FramePID != 0 && retry < 8; retry++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		s.Anchor = windowAnchor(h)
	}
	if s.Anchor.ContentHWND != 0 {
		s.ProcessName = filepath.Base(inspectWindow(s.Anchor.ContentHWND, inputDesktopName()).Process)
	}
	mr := targetMonitorRect(h)
	if err := guardUIATarget(s, mr, selected); err != nil {
		return nil, err
	}
	if elevated, ok := processElevated(s.Anchor.ContentPID); ok && elevated {
		if own, known := processElevated(uint32(os.Getpid())); known && !own {
			return nil, errUIPI
		}
	}
	var api, root *uiaObject
	hr, _, _ = procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, 1, uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&api)))
	if int32(hr) != 0 || api == nil {
		return nil, errUIAUnavailable
	}
	defer api.release()
	hr, _, _ = syscall.SyscallN(api.vt[6], uintptr(unsafe.Pointer(api)), h, uintptr(unsafe.Pointer(&root))) // ElementFromHandle
	if int32(hr) != 0 || root == nil {
		return nil, errUIAUnavailable
	}
	defer root.release()
	if err := collectPasswordRects(api, root, s); err != nil {
		return nil, err
	}
	// The frame provider does not always expose the UWP subtree. Mask both
	// roots even on the screen-only path, and walk the real content provider.
	if child := s.Anchor.ContentHWND; child != 0 {
		var content *uiaObject
		hr, _, _ = syscall.SyscallN(api.vt[6], uintptr(unsafe.Pointer(api)), child, uintptr(unsafe.Pointer(&content)))
		if int32(hr) != 0 || content == nil {
			return nil, errUIAUnavailable
		}
		defer content.release()
		if err := collectPasswordRects(api, content, s); err != nil {
			return nil, err
		}
		root = content
	}
	if collectElements {
		// Control view first, then raw view for nested framework controls.
		for _, slot := range []int{14, 16} {
			var walker *uiaObject
			if !api.get(slot, unsafe.Pointer(&walker)) || walker == nil {
				if slot == 14 {
					return nil, errUIAUnavailable
				}
				break
			}
			pass := *s
			pass.Elements = nil
			pass.PasswordRects = nil
			remaining := maxUIANodesWalked
			_, err := walkUIA(ctx, walker, root, &pass, &remaining, true, nil)
			walker.release()
			if err != nil {
				return nil, err
			}
			s.PasswordRects = append(s.PasswordRects, pass.PasswordRects...)
			for _, el := range pass.Elements {
				duplicate := false
				if slot == 16 {
					for _, old := range s.Elements {
						if el.RuntimeID != "" && el.RuntimeID == old.RuntimeID || el.RuntimeID == "" && el.Rect == old.Rect && el.Name == old.Name && el.ControlType == old.ControlType {
							duplicate = true
							break
						}
					}
				}
				if !duplicate && len(s.Elements) < maxUIACandidates {
					el.ID = len(s.Elements) + 1
					s.Elements = append(s.Elements, el)
				}
			}
			if len(s.Elements) >= maxUIACandidates {
				break
			}
		}
		prioritizeContent(s)
	}
	if err := guardUIATarget(s, mr, selected); err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, errUIAUnavailable
	}
	s.ID = hex.EncodeToString(id[:])
	return s, nil
}

type openWindowCandidate struct {
	info              windowInfo
	pid               uint32
	minimized, active bool
}

var windowLists sync.Map
var listWindowCallback = syscall.NewCallback(func(hwnd, key uintptr) uintptr {
	v, ok := windowLists.Load(key)
	if !ok {
		return 0
	}
	list := v.(*[]uintptr)
	*list = append(*list, hwnd)
	return 1
})

func enumOpenWindows() []uintptr {
	var list []uintptr
	key := uintptr(unsafe.Pointer(&list))
	windowLists.Store(key, &list)
	defer windowLists.Delete(key)
	if ok, _, _ := fgEnumWindows.Call(listWindowCallback, key); ok == 0 {
		return nil
	}
	return list
}

func (p *uiaWorkerPool) window(h uintptr) (openWindowCandidate, bool) {
	if p.Hooks.Window != nil {
		return p.Hooks.Window(h)
	}
	pid := windowPID(h)
	if h == 0 || !isWindow(h) || !isWindowVisible(h) || pid == 0 || int(pid) == os.Getpid() || isWindowCloaked(h) || isIgnoredShellClass(windowClassName(h)) {
		return openWindowCandidate{}, false
	}
	desktop := inputDesktopName()
	info := inspectWindow(h, desktop)
	if child := windowAnchor(h).ContentHWND; child != 0 && classifyWindowSafety(inspectWindow(child, desktop)) != WindowSafe {
		return openWindowCandidate{}, false
	}
	if inputDesktopName() != desktop {
		info.Desktop = ""
	}
	iconic, _, _ := fgIsIconic.Call(h)
	return openWindowCandidate{info: info, pid: pid, minimized: iconic != 0, active: activeHWND() == h}, windowPID(h) == pid
}

func (p *uiaWorkerPool) safeWindow(h uintptr, pid uint32) (openWindowCandidate, error) {
	w, ok := p.window(h)
	if !ok || pid == 0 || w.pid != pid {
		return openWindowCandidate{}, errNoTargetWindow
	}
	if safety, reason := classifyWindowReason(w.info); safety != WindowSafe {
		return openWindowCandidate{}, wrapPrivacyError(reason)
	}
	if strings.TrimSpace(w.info.Title) == "" {
		return openWindowCandidate{}, errNoTargetWindow
	}
	return w, nil
}

func (p *uiaWorkerPool) bringSafeWindowToFront(h uintptr, pid uint32) error {
	w, err := p.safeWindow(h, pid)
	if err != nil {
		return err
	}
	if p.Hooks.BringToFront != nil {
		return p.Hooks.BringToFront(h, w.minimized)
	}
	if w.minimized {
		procShowWindow.Call(h, 9) // SW_RESTORE
		if _, err = p.safeWindow(h, pid); err != nil {
			return err
		}
	}
	procSetForegroundWindow.Call(h)
	user32.NewProc("BringWindowToTop").Call(h)
	if activeHWND() != h {
		return errNoTargetWindow
	}
	return nil
}

type textFirstKey struct{}

var textWorkers uiaWorkerPool

func visibleText(ctx context.Context, h uintptr) string {
	snapshot, err := textWorkers.Snapshot(context.WithValue(ctx, textFirstKey{}, true), h)
	if err != nil || snapshot == nil {
		return ""
	}
	var out strings.Builder
	for _, el := range snapshot.Elements {
		if el.IsPassword || el.IsOffscreen || el.Name == "" || el.Name == snapshot.WindowTitle {
			continue
		}
		out.WriteString(el.ControlType + " " + boundedText(el.Name, 256) + "\n")
		if out.Len() >= 3072 {
			break
		}
	}
	return boundedText(out.String(), 3072)
}
