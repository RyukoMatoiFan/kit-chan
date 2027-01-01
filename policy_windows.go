//go:build windows

package main

import (
	"errors"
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
	errPolicyDenied    = errors.New("path denied by policy")
	errSyncRootBlocked = errors.New("autonomous mutation blocked inside cloud sync root")
	errHardLinkBlocked = errors.New("hard-linked file blocked for autonomous mutation")
	errReparseBlocked  = errors.New("reparse point blocked")
	errCrossVolume     = errors.New("source, destination, and undo store must be on the same NTFS volume")
)

type fileIdentity struct {
	VolumeSerial uint32 `json:"volume_serial"`
	FileIndexHi  uint32 `json:"file_index_hi"`
	FileIndexLo  uint32 `json:"file_index_lo"`
	NumLinks     uint32 `json:"num_links"`
	Attributes   uint32 `json:"attributes"`
}

type policyOptions struct {
	SyncRoots, KnownFolders, AllowedFolders, SessionFolders []string
	DisableRegistrySyncScan                                 bool
	UndoRoot                                                string
	primaryRoot                                             string
	// Tests may partition a single physical disk. NTFS identity checks still apply.
	volumeRoot func(string) string
}

const opRead undoOpKind = "read"

var (
	finalPathProc      = kernel32.NewProc("GetFinalPathNameByHandleW")
	volumeProc         = kernel32.NewProc("GetVolumeInformationByHandleW")
	privateRussianName = regexp.MustCompile("(?i)выписка|полис|договор|пароль|пароли|кодовое|снилс|паспорт|(?:^|[^\\pL])(?:инн|пин|код|карт(?:а|ы|у|е|ой)?|сид|ключ(?:и|а)?)(?:$|[^\\pL])")
	shortAlias         = regexp.MustCompile("~[0-9]+")
	reservedDevice     = regexp.MustCompile("^(con|prn|aux|nul|conin\\$|conout\\$|com[1-9¹²³]|lpt[1-9¹²³])$")
)

func validateVolumes(src, dst, undo uint32, fs string) error {
	if src != undo || dst != undo || fs != "NTFS" {
		return errCrossVolume
	}
	return nil
}

type folderBinding struct {
	Alias string
	Root  string
}

var knownFolderSpecs = []struct {
	alias string
	guid  winGUID
}{
	{"Desktop", winGUID{0xb4bfcc3a, 0xdb2c, 0x424c, [8]byte{0xb0, 0x29, 0x7f, 0xe9, 0x9a, 0x87, 0xc6, 0x41}}},
	{"Documents", winGUID{0xfdd39ad0, 0x238f, 0x46af, [8]byte{0xad, 0xb4, 0x6c, 0x85, 0x48, 0x03, 0x69, 0xc7}}},
	{"Downloads", folderIDDownloads},
	{"Pictures", winGUID{0x33e28130, 0x4e1e, 0x4676, [8]byte{0x83, 0x5a, 0x98, 0x39, 0x5c, 0x3b, 0xc3, 0xbb}}},
}

func knownUserFolderBindings() []folderBinding {
	var out []folderBinding
	for i := range knownFolderSpecs {
		var ptr *uint16
		hr, _, _ := procSHGetKnownFolderPath.Call(uintptr(unsafe.Pointer(&knownFolderSpecs[i].guid)), 0, 0, uintptr(unsafe.Pointer(&ptr)))
		if ptr != nil {
			if hr == 0 {
				if root := filepath.Clean(utf16PtrToString(ptr)); root != "" {
					out = append(out, folderBinding{Alias: knownFolderSpecs[i].alias, Root: root})
				}
			}
			procCoTaskMemFree.Call(uintptr(unsafe.Pointer(ptr)))
		}
	}
	return out
}

func knownUserFolders() []string {
	bindings := knownUserFolderBindings()
	roots := make([]string, 0, len(bindings))
	for _, b := range bindings {
		roots = append(roots, b.Root)
	}
	return roots
}

func canonicalFolderAlias(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "desktop", "рабочий стол":
		return "Desktop"
	case "documents", "my documents", "документы", "мои документы":
		return "Documents"
	case "downloads", "загрузки":
		return "Downloads"
	case "pictures", "my pictures", "photos", "изображения", "картинки", "фото", "мои рисунки":
		return "Pictures"
	default:
		return ""
	}
}

func folderBindings(p policyOptions) []folderBinding {
	p = p.resolved()
	osBindings := knownUserFolderBindings()
	osAliasByRoot := make(map[string]string, len(osBindings))
	for _, b := range osBindings {
		osAliasByRoot[strings.ToLower(filepath.Clean(b.Root))] = b.Alias
	}
	var out []folderBinding
	seenAlias := map[string]bool{}
	add := func(alias, root string) {
		root = filepath.Clean(strings.TrimSpace(root))
		if alias == "" || root == "" || !filepath.IsAbs(root) {
			return
		}
		if deniedPath(root) || insidePath(root, p.primary()) || insidePath(root, p.UndoRoot) {
			return
		}
		key := strings.ToLower(alias)
		if seenAlias[key] {
			return
		}
		seenAlias[key] = true
		out = append(out, folderBinding{Alias: alias, Root: root})
	}
	for _, roots := range [][]string{p.KnownFolders, p.AllowedFolders, p.SessionFolders} {
		for _, root := range roots {
			clean := filepath.Clean(strings.TrimSpace(root))
			if clean == "" || !filepath.IsAbs(clean) {
				continue
			}
			if alias, ok := osAliasByRoot[strings.ToLower(clean)]; ok {
				add(alias, clean)
				continue
			}
			if len(clean) == 3 && validLocalPath(clean) {
				add(T("folder.drive", strings.ToUpper(clean[:1])), clean)
				continue
			}
			if strings.EqualFold(clean, os.Getenv("USERPROFILE")) {
				add(T("folder.home"), clean)
				continue
			}
			base := filepath.Base(clean)
			if alias := canonicalFolderAlias(base); alias != "" {
				add(alias, clean)
				continue
			}
			if base != "" && base != "." && base != "\\" {
				add(base, clean)
			}
		}
	}
	return out
}

func allowedFolderAliases(p policyOptions) []string {
	bindings := folderBindings(p)
	out := make([]string, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, b.Alias)
	}
	return out
}

func safeRelativeSubpath(rest string) bool {
	if rest == "" {
		return true
	}
	if strings.ContainsAny(rest, ":*?\"<>|\x00") {
		return false
	}
	for _, part := range strings.Split(rest, "\\") {
		if part == "" || part == "." || part == ".." {
			return false
		}
		for _, r := range part {
			if r < 32 {
				return false
			}
		}
	}
	return true
}

// resolveUserPath maps logical user folder roots (Downloads, Загрузки,
// Desktop, Рабочий стол, Documents, Документы, Pictures, Изображения, or
// explicit allowed folder names) to real absolute paths while keeping full
// policy validation intact and rejecting any traversal segments.
func resolveUserPath(p policyOptions, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return strings.ReplaceAll(s, "/", "\\")
	}
	norm := strings.ReplaceAll(s, "/", "\\")
	lower := strings.ToLower(norm)
	switch {
	case strings.HasPrefix(lower, "~\\"):
		norm = norm[2:]
	case strings.HasPrefix(lower, "%userprofile%\\"):
		norm = norm[len("%userprofile%\\"):]
	}
	norm = strings.TrimRight(norm, "\\")
	head, rest, hasRest := strings.Cut(norm, "\\")
	if head == "" {
		return raw
	}
	// Removing a trailing separator can expose whitespace that would be
	// stripped on the next parse, silently selecting a different folder.
	if hasRest && (!safeRelativeSubpath(rest) || strings.TrimSpace(norm) != norm) {
		return raw
	}
	want := canonicalFolderAlias(head)
	for _, b := range folderBindings(p) {
		if (want != "" && strings.EqualFold(b.Alias, want)) || strings.EqualFold(b.Alias, head) {
			if !hasRest || rest == "" {
				return b.Root
			}
			return filepath.Join(b.Root, rest)
		}
	}
	return raw
}

// displayLogicalPath hides Windows account usernames when returning paths
// inside standard Known Folders (Desktop, Documents, Downloads, Pictures).
func displayLogicalPath(p policyOptions, absPath string) string {
	clean := filepath.Clean(absPath)
	for _, b := range folderBindings(p) {
		if canonicalFolderAlias(b.Alias) == "" {
			continue
		}
		if insidePath(clean, b.Root) {
			if strings.EqualFold(clean, b.Root) {
				return b.Alias
			}
			rel := strings.TrimPrefix(clean[len(filepath.Clean(b.Root)):], "\\")
			if rel != "" {
				return b.Alias + "\\" + rel
			}
			return b.Alias
		}
	}
	return absPath
}

func insidePath(path, root string) bool {
	if root == "" || !filepath.IsAbs(root) {
		return false
	}
	root = filepath.Clean(root)
	return strings.EqualFold(path, root) || strings.HasPrefix(strings.ToLower(path), strings.ToLower(strings.TrimSuffix(root, "\\")+"\\"))
}

func validLocalPath(path string) bool {
	if len(path) < 3 || !utf8.ValidString(path) || path[1:3] != ":\\" || !strings.Contains("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", path[:1]) || strings.ContainsAny(path[3:], ":/*?\"<>|\x00") {
		return false
	}
	if len(path) == 3 {
		return true
	}
	for _, part := range strings.Split(path[3:], "\\") {
		stem, _, _ := strings.Cut(strings.ToLower(part), ".")
		if part == "" || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") || shortAlias.MatchString(part) || reservedDevice.MatchString(strings.TrimRight(stem, " ")) {
			return false
		}
		for _, r := range part {
			if r < 32 {
				return false
			}
		}
	}
	return true
}

func deniedPath(path string) bool {
	if home := os.Getenv("USERPROFILE"); home != "" && insidePath(path, filepath.Join(home, "AppData")) {
		return true
	}
	for _, key := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)", "ProgramData", "AppData", "LocalAppData"} {
		if insidePath(path, os.Getenv(key)) {
			return true
		}
	}
	for _, part := range strings.Split(strings.ToLower(path), "\\") {
		if strings.HasPrefix(part, ".kitchan-undo-") {
			return true
		}
		switch part {
		case ".ssh", ".aws", ".gnupg", "chrome", "edge", "firefox", "yandex", "yandexbrowser", "brave", "bravesoftware", "opera", "opera stable", "opera gx stable", ".env":
			return true
		}
		switch filepath.Ext(part) {
		case ".pem", ".key", ".pfx", ".p12", ".kdbx":
			return true
		}
		if privateRussianName.MatchString(part) || strings.HasPrefix(part, ".env.") || strings.HasPrefix(part, "id_rsa") || strings.HasPrefix(part, "id_ed25519") || strings.Contains(part, "seed") || strings.Contains(part, "password") || strings.Contains(part, "recovery") {
			return true
		}
	}
	return false
}

func oneDriveAccounts() []string {
	var accounts syscall.Handle
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, u16ptr("Software\\Microsoft\\OneDrive\\Accounts"), 0, syscall.KEY_READ, &accounts) != nil {
		return nil
	}
	defer syscall.RegCloseKey(accounts)
	var roots []string
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for i := uint32(0); ; i++ {
		var name [256]uint16
		n := uint32(len(name))
		if syscall.RegEnumKeyEx(accounts, i, &name[0], &n, nil, nil, nil, nil) != nil {
			break
		}
		var key syscall.Handle
		if syscall.RegOpenKeyEx(accounts, &name[0], 0, syscall.KEY_READ, &key) != nil {
			continue
		}
		var data [32768]uint16
		size := uint32(unsafe.Sizeof(data))
		var typ uint32
		err := syscall.RegQueryValueEx(key, u16ptr("UserFolder"), nil, &typ, (*byte)(unsafe.Pointer(&data[0])), &size)
		syscall.RegCloseKey(key)
		if err == nil && typ == syscall.REG_SZ {
			roots = append(roots, syscall.UTF16ToString(data[:size/2]))
		}
	}
	return roots
}

func (p policyOptions) resolved() policyOptions {
	if p.KnownFolders == nil {
		p.KnownFolders = knownUserFolders()
	}
	if !p.DisableRegistrySyncScan {
		p.SyncRoots = append(append([]string(nil), p.SyncRoots...), oneDriveAccounts()...)
		p.DisableRegistrySyncScan = true
	}
	return p
}

func isInsideSyncRoot(p policyOptions, path string, attrs uint32) bool {
	if attrs&(0x00400000|0x00040000) != 0 {
		return true
	}
	for _, root := range p.SyncRoots {
		if insidePath(path, root) {
			return true
		}
	}
	for _, kv := range os.Environ() {
		key, v, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(strings.ToLower(key), "onedrive") && insidePath(path, v) {
			return true
		}
	}
	for _, name := range []string{"Dropbox", "YandexDisk", "Yandex.Disk"} {
		if insidePath(path, filepath.Join(os.Getenv("USERPROFILE"), name)) {
			return true
		}
	}
	return false
}

// Ancestors deny delete sharing. A mutable leaf must allow a same-volume
// rename while its identity handle is still open.
type pinnedTarget struct {
	handles []syscall.Handle
	path    string
	id      fileIdentity
	attrs   uint32
}

func (t *pinnedTarget) close() {
	for _, h := range t.handles {
		syscall.CloseHandle(h)
	}
	t.handles = nil
}

func handleIdentity(h syscall.Handle) (fileIdentity, error) {
	var info syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &info); err != nil {
		return fileIdentity{}, err
	}
	return fileIdentity{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow, info.NumberOfLinks, info.FileAttributes}, nil
}

func pinPath(path string, missing, mutable bool) (t *pinnedTarget, err error) {
	if !validLocalPath(path) {
		return nil, errPolicyDenied
	}
	pin := &pinnedTarget{}
	defer func() {
		if err != nil {
			pin.close()
		}
	}()
	drive, _, _ := kernel32.NewProc("GetDriveTypeW").Call(uintptr(unsafe.Pointer(u16ptr(path[:3]))))
	if drive != 2 && drive != 3 {
		return nil, errPolicyDenied
	}
	var buf [32768]uint16
	for next := path[:3]; ; {
		share := uint32(syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE)
		if mutable && next == path {
			share |= syscall.FILE_SHARE_DELETE
		}
		h, e := syscall.CreateFile(u16ptr(next), 0x80, share, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if e != nil {
			if missing && os.IsNotExist(e) && pin.path != "" {
				break
			}
			return nil, e
		}
		pin.handles = append(pin.handles, h)
		id, e := handleIdentity(h)
		if e != nil {
			return nil, e
		}
		if id.Attributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return nil, errReparseBlocked
		}
		if id.Attributes&0x4000 != 0 {
			return nil, errPolicyDenied
		}
		if id.NumLinks != 1 {
			return nil, errHardLinkBlocked
		}
		n, _, _ := finalPathProc.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
		if n == 0 || n >= uintptr(len(buf)) || !strings.EqualFold(syscall.UTF16ToString(buf[:n]), "\\\\?\\"+next) {
			return nil, errPolicyDenied
		}
		pin.id = id
		pin.path = next
		pin.attrs |= id.Attributes
		if next == path {
			break
		}
		if id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return nil, errPolicyDenied
		}
		rest := strings.TrimPrefix(path[len(next):], "\\")
		component, _, _ := strings.Cut(rest, "\\")
		next = filepath.Join(next, component)
	}
	return pin, nil
}

func (t *pinnedTarget) ntfs(volume uint32) error {
	var fs [32]uint16
	ok, _, _ := volumeProc.Call(uintptr(t.handles[len(t.handles)-1]), 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&fs[0])), uintptr(len(fs)))
	if ok == 0 {
		return errCrossVolume
	}
	return validateVolumes(t.id.VolumeSerial, t.id.VolumeSerial, volume, syscall.UTF16ToString(fs[:]))
}

func (p policyOptions) allowed(path string) bool {
	if deniedPath(path) || insidePath(path, p.primary()) || insidePath(path, p.UndoRoot) {
		return false
	}
	for _, roots := range [][]string{p.KnownFolders, p.AllowedFolders, p.SessionFolders} {
		for _, root := range roots {
			if insidePath(path, root) {
				return true
			}
		}
	}
	return false
}

func (p policyOptions) pinUser(path string, kind undoOpKind, missing bool) (*pinnedTarget, error) {
	return p.pinUserOpts(path, kind, missing, true)
}

// Legacy creates may be reverted inside sync folders. All other checks still apply.
func (p policyOptions) pinUserOpts(path string, kind undoOpKind, missing, blockSyncRoot bool) (*pinnedTarget, error) {
	if !validLocalPath(path) || !p.allowed(path) {
		return nil, errPolicyDenied
	}
	t, err := pinPath(path, missing, kind != opRead)
	if err != nil {
		return nil, err
	}
	if !p.allowed(t.path) {
		t.close()
		return nil, errPolicyDenied
	}
	if blockSyncRoot && kind != opRead && isInsideSyncRoot(p, path, t.attrs) {
		t.close()
		return nil, errSyncRootBlocked
	}
	return t, nil
}

func validOpPaths(kind undoOpKind, src, dst string) bool {
	switch kind {
	case opRead, opQuarantine, opEditFile:
		return src != "" && dst == ""
	case opMoveRename:
		return src != "" && dst != "" && !strings.EqualFold(src, dst)
	case opCreateFile, opCreateDir:
		return src == "" && dst != ""
	}
	return false
}

func checkPathPolicy(p policyOptions, op undoOpSpec) error {
	if op.Kind != opRead && (protectedName(op.SrcPath) || protectedName(op.DstPath) || op.Kind == opMoveRename && !strings.EqualFold(filepath.Ext(op.SrcPath), filepath.Ext(op.DstPath))) {
		return errPolicyDenied
	}
	if !validOpPaths(op.Kind, op.SrcPath, op.DstPath) {
		return errPolicyDenied
	}
	p = p.resolved()
	var volume uint32
	if op.Kind != opRead {
		root, err := p.batchRoot([]undoOpSpec{op})
		if err != nil {
			return err
		}
		u, err := pinPath(root, true, false)
		if err != nil {
			return err
		}
		defer u.close()
		volume = u.id.VolumeSerial
		if err = u.ntfs(volume); err != nil {
			return err
		}
	}
	for _, path := range []string{op.SrcPath, op.DstPath} {
		if path == "" {
			continue
		}
		t, err := p.pinUser(path, op.Kind, path == op.DstPath)
		if err != nil {
			return err
		}
		defer t.close()
		if op.Kind != opRead {
			if err = t.ntfs(volume); err != nil {
				return err
			}
			if path == op.SrcPath && t.id.Attributes&(syscall.FILE_ATTRIBUTE_HIDDEN|syscall.FILE_ATTRIBUTE_SYSTEM) != 0 {
				return errPolicyDenied
			}
			if path == op.SrcPath && t.id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
				return errPolicyDenied
			}
			if path == op.DstPath && path == t.path {
				return os.ErrExist
			}
		}
	}
	return nil
}

var restartManager struct {
	once                       sync.Once
	start, end, register, list *syscall.LazyProc
	err                        error
}

func initRestartManager() {
	var dir [32768]uint16
	n, _, err := kernel32.NewProc("GetSystemDirectoryW").Call(uintptr(unsafe.Pointer(&dir[0])), uintptr(len(dir)))
	if n == 0 {
		restartManager.err = err
		return
	}
	if n >= uintptr(len(dir)) {
		restartManager.err = syscall.ERROR_INSUFFICIENT_BUFFER
		return
	}
	dll := syscall.NewLazyDLL(filepath.Join(syscall.UTF16ToString(dir[:n]), "rstrtmgr.dll"))
	restartManager.start = dll.NewProc("RmStartSession")
	restartManager.end = dll.NewProc("RmEndSession")
	restartManager.register = dll.NewProc("RmRegisterResources")
	restartManager.list = dll.NewProc("RmGetList")
}

// CheckLockingApps only queries Restart Manager. It never requests app exit.
func CheckLockingApps(path string) ([]string, error) {
	if !validLocalPath(path) {
		return nil, errPolicyDenied
	}
	rm := &restartManager
	rm.once.Do(initRestartManager)
	if rm.err != nil {
		return nil, rm.err
	}
	var session uint32
	var key [33]uint16
	rc, _, _ := rm.start.Call(uintptr(unsafe.Pointer(&session)), 0, uintptr(unsafe.Pointer(&key[0])))
	if rc != 0 {
		return nil, syscall.Errno(rc)
	}
	defer rm.end.Call(uintptr(session))
	ptr := u16ptr(path)
	rc, _, _ = rm.register.Call(uintptr(session), 1, uintptr(unsafe.Pointer(&ptr)), 0, 0, 0, 0)
	if rc != 0 {
		return nil, syscall.Errno(rc)
	}
	type process struct {
		PID                                uint32
		Start                              syscall.Filetime
		App                                [256]uint16
		Service                            [64]uint16
		Kind, Status, Session, Restartable uint32
	}
	var count, needed, reasons uint32
	var apps []process
	for {
		var data *process
		if len(apps) > 0 {
			data = &apps[0]
		}
		rc, _, _ = rm.list.Call(uintptr(session), uintptr(unsafe.Pointer(&needed)), uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(data)), uintptr(unsafe.Pointer(&reasons)))
		if rc == 234 && needed > uint32(len(apps)) {
			count = needed
			apps = make([]process, count)
			continue
		}
		if rc != 0 {
			return nil, syscall.Errno(rc)
		}
		var names []string
		for _, app := range apps[:count] {
			names = append(names, syscall.UTF16ToString(app.App[:]))
		}
		return names, nil
	}
}
