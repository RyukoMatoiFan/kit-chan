//go:build windows

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

const (
	autostartRunSubKey = `Software\Microsoft\Windows\CurrentVersion\Run`
	autostartValueName = "Kit-chan"

	hkeyCurrentUser   = uintptr(0x80000001)
	regKeyQueryValue  = 0x0001
	regKeySetValue    = 0x0002
	regKeyRead        = 0x20019
	regKeyWrite       = 0x20006
	regSZ             = 1
	errorFileNotFound = 2

	clsctxInprocServer = 0x1
)

var (
	advapi32           = syscall.NewLazyDLL("advapi32.dll")
	procRegCreateKeyEx = advapi32.NewProc("RegCreateKeyExW")
	procRegOpenKeyEx   = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValEx  = advapi32.NewProc("RegQueryValueExW")
	procRegSetValEx    = advapi32.NewProc("RegSetValueExW")
	procRegDeleteVal   = advapi32.NewProc("RegDeleteValueW")
	procRegDeleteKey   = advapi32.NewProc("RegDeleteKeyW")
	procRegCloseKey    = advapi32.NewProc("RegCloseKey")

	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
)

// FOLDERID_Desktop = {B4BFCC3A-DB2C-424C-B029-7FE99A87C641}
var folderIDDesktop = winGUID{
	Data1: 0xB4BFCC3A,
	Data2: 0xDB2C,
	Data3: 0x424C,
	Data4: [8]byte{0xB0, 0x29, 0x7F, 0xE9, 0x9A, 0x87, 0xC6, 0x41},
}

// CLSID_ShellLink = {00021401-0000-0000-C000-000000000046}
var clsidShellLink = winGUID{
	Data1: 0x00021401,
	Data2: 0x0000,
	Data3: 0x0000,
	Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
}

// IID_IShellLinkW = {000214F9-0000-0000-C000-000000000046}
var iidIShellLinkW = winGUID{
	Data1: 0x000214F9,
	Data2: 0x0000,
	Data3: 0x0000,
	Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
}

// IID_IPersistFile = {0000010B-0000-0000-C000-000000000046}
var iidIPersistFile = winGUID{
	Data1: 0x0000010B,
	Data2: 0x0000,
	Data3: 0x0000,
	Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
}

func isAutostartEnabled() bool {
	exe, err := os.Executable()
	return err == nil && isAutostartEnabledAt(autostartRunSubKey, autostartValueName, exe)
}

func isAutostartEnabledAt(subKey, valueName string, expected ...string) bool {
	cmd, err := readRun(subKey, valueName)
	if err != nil {
		return false
	}
	path := strings.TrimSpace(cmd)
	if len(path) >= 2 && path[0] == '"' && path[len(path)-1] == '"' {
		path = path[1 : len(path)-1]
	}
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".exe") || len(expected) > 0 && !sameWindowsPath(path, expected[0]) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func readRun(subKey, valueName string) (string, error) {
	var key uintptr
	r, _, _ := procRegOpenKeyEx.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16ptr(subKey))), 0, regKeyQueryValue, uintptr(unsafe.Pointer(&key)))
	if r == errorFileNotFound {
		return "", nil
	}
	if r != 0 {
		return "", syscall.Errno(r)
	}
	defer procRegCloseKey.Call(key)
	buf := make([]uint16, 32768)
	size := uint32(len(buf) * 2)
	var kind uint32
	r, _, _ = procRegQueryValEx.Call(key, uintptr(unsafe.Pointer(u16ptr(valueName))), 0, uintptr(unsafe.Pointer(&kind)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == errorFileNotFound {
		return "", nil
	}
	if r != 0 {
		return "", syscall.Errno(r)
	}
	if kind != regSZ || size < 2 || size%2 != 0 || buf[size/2-1] != 0 {
		return "", os.ErrInvalid
	}
	val := buf[:size/2-1]
	for _, ch := range val {
		if ch == 0 {
			return "", os.ErrInvalid
		}
	}
	return syscall.UTF16ToString(val), nil
}

func setAutostartEnabled(on bool, exePath string) error {
	return setAutostartAt(autostartRunSubKey, autostartValueName, on, exePath)
}

func setAutostartAt(subKey, valueName string, on bool, exePath string) error {
	if !on {
		var hKey uintptr
		r, _, _ := procRegOpenKeyEx.Call(
			hkeyCurrentUser,
			uintptr(unsafe.Pointer(u16ptr(subKey))),
			0,
			uintptr(regKeySetValue),
			uintptr(unsafe.Pointer(&hKey)),
		)
		if r == errorFileNotFound {
			return nil
		}
		if r != 0 {
			return syscall.Errno(r)
		}
		defer procRegCloseKey.Call(hKey)
		r, _, _ = procRegDeleteVal.Call(hKey, uintptr(unsafe.Pointer(u16ptr(valueName))))
		if r != 0 && r != errorFileNotFound {
			return syscall.Errno(r)
		}
		return nil
	}

	if strings.TrimSpace(exePath) == "" {
		var err error
		exePath, err = os.Executable()
		if err != nil {
			return err
		}
	}
	absExe, err := filepath.Abs(exePath)
	if err == nil {
		exePath = absExe
	}

	return writeRun(subKey, valueName, fmt.Sprintf(`"%s"`, exePath))
}
func writeRun(subKey, valueName, cmd string) error {
	var hKey uintptr
	r, _, _ := procRegCreateKeyEx.Call(
		hkeyCurrentUser,
		uintptr(unsafe.Pointer(u16ptr(subKey))),
		0, 0, 0,
		uintptr(regKeyWrite),
		0,
		uintptr(unsafe.Pointer(&hKey)),
		0,
	)
	if r != 0 {
		return syscall.Errno(r)
	}
	defer procRegCloseKey.Call(hKey)

	u := utf16.Encode([]rune(cmd))
	u = append(u, 0)
	byteLen := uint32(len(u) * 2)
	r, _, _ = procRegSetValEx.Call(
		hKey,
		uintptr(unsafe.Pointer(u16ptr(valueName))),
		0,
		uintptr(regSZ),
		uintptr(unsafe.Pointer(&u[0])),
		uintptr(byteLen),
	)
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

func installedExePath() string {
	return filepath.Join(appDataDir(), "Kit-chan.exe")
}

func sameWindowsPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA == nil {
		a = aa
	}
	if errB == nil {
		b = bb
	}
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func canInstallLocal(currentExe, targetExe string) bool {
	if strings.TrimSpace(currentExe) == "" || strings.TrimSpace(targetExe) == "" {
		return false
	}
	return !sameWindowsPath(currentExe, targetExe)
}

func desktopDir() string {
	if procSHGetKnownFolderPath.Find() == nil {
		var pPath *uint16
		hr, _, _ := procSHGetKnownFolderPath.Call(
			uintptr(unsafe.Pointer(&folderIDDesktop)),
			0, 0,
			uintptr(unsafe.Pointer(&pPath)),
		)
		if pPath != nil {
			defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pPath)))
		}
		if hr == 0 && pPath != nil {
			if s := utf16PtrToString(pPath); s != "" {
				return s
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "Desktop")
	}
	return ""
}

var errDowngrade = errors.New("newer version already installed")

// Read VS_FIXEDFILEINFO without running an unknown executable.
func installedVersion(path string) (string, error) {
	dll := syscall.NewLazyDLL("version.dll")
	name := u16ptr(path)
	n, _, _ := dll.NewProc("GetFileVersionInfoSizeW").Call(uintptr(unsafe.Pointer(name)), 0)
	if n == 0 || n > 4<<20 {
		return "", os.ErrInvalid
	}
	buf := make([]byte, n)
	ok, _, _ := dll.NewProc("GetFileVersionInfoW").Call(uintptr(unsafe.Pointer(name)), 0, n, uintptr(unsafe.Pointer(&buf[0])))
	if ok == 0 {
		return "", os.ErrInvalid
	}
	var data *[4]uint32
	var size uint32
	ok, _, _ = dll.NewProc("VerQueryValueW").Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(u16ptr("\\"))), uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 || size < 16 || data[0] != 0xfeef04bd {
		return "", os.ErrInvalid
	}
	version := fmt.Sprintf("v%d.%d.%d", data[2]>>16, data[2]&65535, data[3]>>16)
	runtime.KeepAlive(buf)
	return version, nil
}

type autoInstallOptions struct {
	Args                                               []string
	IsolatedTest, AutostartOptOut                      bool
	CurrentExe, TargetExe, DesktopDir, SubKey, Version string
	ReadVersion                                        func(string) (string, error)
	Release, Reacquire                                 func()
	Relaunch                                           func(string, ...string) error
	Store                                              *settingsStore
}

func shouldAutoInstall(args []string, isolatedTest bool, currentExe, targetExe string) bool {
	if isolatedTest || !canInstallLocal(currentExe, targetExe) {
		return false
	}
	for _, arg := range args {
		switch arg {
		case "--portable", "--apply-update", "--version", "--list-undo", "--restore", "--updated", "--rollback", "--installed":
			return false
		}
	}
	return true
}

func autoInstallIfNeeded(opts autoInstallOptions) (bool, error) {
	if !shouldAutoInstall(opts.Args, opts.IsolatedTest, opts.CurrentExe, opts.TargetExe) {
		return false, nil
	}
	released := false
	plan := localInstall{
		src: opts.CurrentExe, dst: opts.TargetExe, version: opts.Version, readVersion: opts.ReadVersion,
		skipShortcut: opts.DesktopDir == "",
		launch: func(path string) error {
			released = true
			opts.Release()
			return opts.Relaunch(path, "--installed")
		},
	}
	if !plan.skipShortcut {
		plan.link = filepath.Join(opts.DesktopDir, "Kit-chan.lnk")
	}
	if !opts.AutostartOptOut {
		plan.subKey = opts.SubKey
	}
	err := plan.run()
	event := "AUTO_INSTALL_OK"
	if errors.Is(err, errDowngrade) {
		event = "AUTO_INSTALL_LAUNCH_EXISTING"
		released = true
		opts.Release()
		err = opts.Relaunch(opts.TargetExe)
	}
	if err != nil {
		if released && opts.Reacquire != nil {
			opts.Reacquire()
		}
		opts.Store.event("AUTO_INSTALL_FAILED")
		return false, err
	}
	opts.Store.event(event)
	return true, nil
}

type localInstall struct {
	skipShortcut                    bool
	src, dst, link, version, subKey string
	readVersion                     func(string) (string, error)
	launch                          func(string) error
}

func installLocalFiles(srcExe, dstExe, shortcutPath string) error {
	return (localInstall{src: srcExe, dst: dstExe, link: shortcutPath, version: appVersion, readVersion: installedVersion}).run()
}

func (p localInstall) run() (err error) {
	if (!p.skipShortcut && p.link == "") || !canInstallLocal(p.src, p.dst) {
		return os.ErrInvalid
	}
	if _, stat := os.Lstat(p.dst); stat == nil {
		v, e := p.readVersion(p.dst)
		if e != nil {
			return e
		}
		if !validRelease(v) || !validRelease(p.version) {
			return os.ErrInvalid
		}
		if compareSemver(v, p.version) > 0 {
			return errDowngrade
		}
	} else if !os.IsNotExist(stat) {
		return stat
	}
	if err = os.MkdirAll(filepath.Dir(p.dst), 0700); err != nil {
		return err
	}
	var previous string
	if p.subKey != "" {
		previous, err = readRun(p.subKey, autostartValueName)
		if err != nil {
			return err
		}
	}
	// Preserve each destination until the last fallible step, including launch.
	destinations := []string{p.dst}
	if !p.skipShortcut {
		destinations = append(destinations, p.link)
	}
	for _, name := range destinations {
		info, stat := os.Lstat(name)
		if stat == nil {
			if !info.Mode().IsRegular() {
				return os.ErrInvalid
			}
			backup, e := os.CreateTemp(filepath.Dir(name), ".install-backup-*")
			if e != nil {
				return e
			}
			if e = backup.Close(); e != nil {
				_ = os.Remove(backup.Name())
				return e
			}
			if e = os.Rename(name, backup.Name()); e != nil {
				_ = os.Remove(backup.Name())
				return e
			}
			defer func() {
				if err != nil {
					err = errors.Join(err, os.Rename(backup.Name(), name))
				} else {
					_ = os.Remove(backup.Name())
				}
			}()
		} else if os.IsNotExist(stat) {
			defer func() {
				if err != nil {
					err = errors.Join(err, removeIfPresent(name))
				}
			}()
		} else {
			return stat
		}
	}
	if err = copyFileAtomic(p.src, p.dst); err != nil {
		return err
	}
	if !p.skipShortcut {
		if err = createShortcutCOM(p.link, p.dst, filepath.Dir(p.dst), T("app.name")); err != nil {
			return err
		}
	}
	if p.subKey != "" {
		if err = setAutostartAt(p.subKey, autostartValueName, true, p.dst); err != nil {
			return err
		}
		defer func() {
			if err == nil {
				return
			}
			if previous == "" {
				err = errors.Join(err, setAutostartAt(p.subKey, autostartValueName, false, ""))
			} else {
				err = errors.Join(err, writeRun(p.subKey, autostartValueName, previous))
			}
		}()
	}
	if p.launch != nil {
		return p.launch(p.dst)
	}
	return nil
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func copyFileAtomic(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.CreateTemp(filepath.Dir(dst), ".install-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

type comObject struct {
	vtbl *uintptr
}

func (o *comObject) vtblMethod(index uintptr) uintptr {
	table := unsafe.Slice(o.vtbl, index+1)
	return table[index]
}

// createShortcutCOM creates a Windows .lnk shortcut using COM IShellLinkW + IPersistFile.
func createShortcutCOM(lnkPath, targetExe, workDir, desc string) error {
	if procCoInitializeEx.Find() != nil || procCoCreateInstance.Find() != nil {
		return fmt.Errorf("COM API unavailable")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hrInit, _, _ := procCoInitializeEx.Call(0, 0x2) // COINIT_APARTMENTTHREADED
	if hrInit == 0 || hrInit == 1 {
		if procCoUninitialize.Find() == nil {
			defer procCoUninitialize.Call()
		}
	} else if uint32(hrInit) != 0x80010106 { // RPC_E_CHANGED_MODE is acceptable
		return fmt.Errorf("CoInitializeEx failed (0x%x)", uint32(hrInit))
	}

	var pShellLink *comObject
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidShellLink)),
		0,
		uintptr(clsctxInprocServer),
		uintptr(unsafe.Pointer(&iidIShellLinkW)),
		uintptr(unsafe.Pointer(&pShellLink)),
	)
	if hr != 0 || pShellLink == nil {
		return fmt.Errorf("CoCreateInstance(ShellLink) failed (0x%x)", uint32(hr))
	}
	defer syscall.SyscallN(pShellLink.vtblMethod(2), uintptr(unsafe.Pointer(pShellLink))) // Release

	// IShellLinkW::SetPath (vtable index 20)
	hr, _, _ = syscall.SyscallN(
		pShellLink.vtblMethod(20),
		uintptr(unsafe.Pointer(pShellLink)),
		uintptr(unsafe.Pointer(u16ptr(targetExe))),
	)
	if hr != 0 {
		return fmt.Errorf("IShellLinkW::SetPath failed (0x%x)", uint32(hr))
	}

	// IShellLinkW::SetWorkingDirectory (vtable index 9)
	if workDir != "" {
		_, _, _ = syscall.SyscallN(
			pShellLink.vtblMethod(9),
			uintptr(unsafe.Pointer(pShellLink)),
			uintptr(unsafe.Pointer(u16ptr(workDir))),
		)
	}

	// IShellLinkW::SetDescription (vtable index 7)
	if desc != "" {
		_, _, _ = syscall.SyscallN(
			pShellLink.vtblMethod(7),
			uintptr(unsafe.Pointer(pShellLink)),
			uintptr(unsafe.Pointer(u16ptr(desc))),
		)
	}

	// IShellLinkW::SetIconLocation (vtable index 17)
	_, _, _ = syscall.SyscallN(
		pShellLink.vtblMethod(17),
		uintptr(unsafe.Pointer(pShellLink)),
		uintptr(unsafe.Pointer(u16ptr(targetExe))),
		0,
	)

	// IUnknown::QueryInterface(IID_IPersistFile) (vtable index 0)
	var pPersist *comObject
	hr, _, _ = syscall.SyscallN(
		pShellLink.vtblMethod(0),
		uintptr(unsafe.Pointer(pShellLink)),
		uintptr(unsafe.Pointer(&iidIPersistFile)),
		uintptr(unsafe.Pointer(&pPersist)),
	)
	if hr != 0 || pPersist == nil {
		return fmt.Errorf("QueryInterface(IPersistFile) failed (0x%x)", uint32(hr))
	}
	defer syscall.SyscallN(pPersist.vtblMethod(2), uintptr(unsafe.Pointer(pPersist))) // Release

	if err := os.MkdirAll(filepath.Dir(lnkPath), 0o755); err != nil {
		return err
	}

	// IPersistFile::Save (vtable index 6)
	hr, _, _ = syscall.SyscallN(
		pPersist.vtblMethod(6),
		uintptr(unsafe.Pointer(pPersist)),
		uintptr(unsafe.Pointer(u16ptr(lnkPath))),
		1, // fRemember = TRUE
	)
	if hr != 0 {
		return fmt.Errorf("IPersistFile::Save failed (0x%x)", uint32(hr))
	}
	return nil
}
