//go:build windows

package main

import (
	"os"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const singleInstanceMutexName = "Local\\KitChanSingleInstance"

var (
	wmTaskbarCreated uint32
	wmRescueActivate uint32
)

func initWindowMessages() {
	if wmTaskbarCreated == 0 {
		wmTaskbarCreated = registerWindowMessage("TaskbarCreated")
	}
	if wmRescueActivate == 0 {
		wmRescueActivate = registerWindowMessage("KitChanRescueActivate")
	}
}

// acquireSingleInstance creates the named single-instance mutex. If another
// instance is already running, it signals that instance to rescue/open Kit-chan
// and returns (0, true). During an update/rollback relaunch, it briefly waits
// for the outgoing process to release the mutex.
func acquireSingleInstance() (uintptr, bool) {
	initWindowMessages()
	relaunch := hasArg(os.Args[1:], "--installed") || hasArg(os.Args[1:], "--updated") || hasArg(os.Args[1:], "--rollback")
	deadline := time.Now()
	if relaunch {
		deadline = deadline.Add(4 * time.Second)
	}
	for {
		h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(u16ptr(singleInstanceMutexName))))
		if h != 0 && err == syscall.Errno(errorAlreadyExists) {
			procCloseHandle.Call(h)
			if relaunch && time.Now().Before(deadline) {
				time.Sleep(100 * time.Millisecond)
				continue
			}
			if !relaunch {
				notifyExistingInstance()
			}
			return 0, true
		}
		return h, false
	}
}

func notifyExistingInstance() {
	hwnd, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(u16ptr(mascotClass))), 0)
	if hwnd == 0 {
		return
	}
	var res uintptr
	procSendMessageTimeoutW.Call(hwnd, uintptr(wmRescueActivate), 0, 0,
		uintptr(smtoAbortIfHung), 2000, uintptr(unsafe.Pointer(&res)))
}

type trayIcon struct {
	hwnd  uintptr
	hIcon uintptr
	added bool
}

func newTrayIcon(hwnd uintptr) *trayIcon {
	icon := loadAppIcon(16, 16)
	t := &trayIcon{hwnd: hwnd, hIcon: icon}
	t.add()
	return t
}

func (t *trayIcon) makeData() notifyIconDataW {
	var d notifyIconDataW
	d.CbSize = uint32(unsafe.Sizeof(d))
	d.HWnd = t.hwnd
	d.UID = 1
	d.UFlags = nifMsg | nifTip
	d.UCallbackMessage = wmAppTrayIcon
	if t.hIcon != 0 {
		d.UFlags |= nifIcon
		d.HIcon = t.hIcon
	}
	tip := utf16.Encode([]rune(T("app.name")))
	if len(tip) >= len(d.SzTip) {
		tip = tip[:len(d.SzTip)-1]
	}
	copy(d.SzTip[:], tip)
	return d
}

func (t *trayIcon) add() {
	if t.hwnd == 0 {
		return
	}
	d := t.makeData()
	if ok, _, _ := procShellNotifyIconW.Call(uintptr(nimAdd), uintptr(unsafe.Pointer(&d))); ok != 0 {
		t.added = true
	}
}

func (t *trayIcon) readd() {
	t.added = false
	t.add()
}

func (t *trayIcon) updateTip() {
	if !t.added || t.hwnd == 0 {
		return
	}
	d := t.makeData()
	procShellNotifyIconW.Call(uintptr(nimModify), uintptr(unsafe.Pointer(&d)))
}

func (t *trayIcon) remove() {
	if t.added && t.hwnd != 0 {
		d := t.makeData()
		procShellNotifyIconW.Call(uintptr(nimDelete), uintptr(unsafe.Pointer(&d)))
		t.added = false
	}
	if t.hIcon != 0 {
		procDestroyIcon.Call(t.hIcon)
		t.hIcon = 0
	}
}

const (
	idMenuAbout     = 2503
	idMenuUninstall = 2504
	idMenuUndo      = 2501
	idMenuAllowed   = 2502
)

type browseInfoW struct {
	Owner, Root     uintptr
	Display, Title  *uint16
	Flags           uint32
	Callback, Param uintptr
	Image           int32
}

func validateAllowedFolder(p policyOptions, path string) error {
	if classifyFolder(p, path) != folderPersistent {
		return errPolicyDenied
	}
	p.AllowedFolders = []string{path}
	t, err := p.resolved().pinUser(path, opRead, false)
	if err != nil {
		return err
	}
	defer t.close()
	if t.id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return errPolicyDenied
	}
	return nil
}

func (m *mascot) chooseAllowedFolder() {
	if m.settings == nil || m.chat == nil || m.chat.runner == nil {
		return
	}
	hr, _, _ := procCoInitializeEx.Call(0, 2)
	if hr > 1 {
		return
	}
	defer procCoUninitialize.Call()
	var display, path [260]uint16
	bi := browseInfoW{Owner: m.hwnd, Display: &display[0], Title: u16ptr(T("menu.allowed")), Flags: 0x01 | 0x40 | 0x200}
	pidl, _, _ := shell32.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return
	}
	defer procCoTaskMemFree.Call(pidl)
	ok, _, _ := shell32.NewProc("SHGetPathFromIDListW").Call(pidl, uintptr(unsafe.Pointer(&path[0])))
	folder := syscall.UTF16ToString(path[:])
	r := m.chat.runner
	if ok == 0 || validateAllowedFolder(r.engine.view().Policy, folder) != nil {
		messageBox(m.hwnd, T("folder.denied"), T("app.name"), mbOK|mbIconError)
		return
	}
	if err := m.chat.changeFolder(folderRow{path: folder, always: true}, true); err != nil {
		messageBox(m.hwnd, T("chat.store_error"), T("app.name"), mbOK|mbIconError)
	}
}
