package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var storeSID = sync.OnceValue(func() string {
	var token syscall.Token
	proc, err := syscall.GetCurrentProcess()
	if err != nil || syscall.OpenProcessToken(proc, syscall.TOKEN_QUERY, &token) != nil {
		return ""
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return ""
	}
	sid, _ := user.User.Sid.String()
	return sid
})

func (p policyOptions) primary() string {
	if p.primaryRoot != "" {
		return p.primaryRoot
	}
	return p.UndoRoot
}
func (p *policyOptions) selectRoot(root string) { p.primaryRoot = p.primary(); p.UndoRoot = root }
func (p policyOptions) secondary() bool         { return !strings.EqualFold(p.primary(), p.UndoRoot) }
func (p policyOptions) storeFor(path string) string {
	if p.volumeRoot != nil {
		return p.volumeRoot(path)
	}
	if strings.EqualFold(filepath.VolumeName(p.primary()), filepath.VolumeName(path)) {
		return p.primary()
	}
	if !validLocalPath(path) || storeSID() == "" {
		return ""
	}
	return filepath.Join(strings.ToUpper(path[:3]), ".kitchan-undo-"+storeSID())
}
func (p policyOptions) batchRoot(ops []undoOpSpec) (string, error) {
	var root string
	for _, op := range ops {
		for _, path := range []string{op.SrcPath, op.DstPath} {
			if path == "" {
				continue
			}
			if !validLocalPath(path) || !p.allowed(path) {
				return "", errPolicyDenied
			}
			if isInsideSyncRoot(p, path, 0) {
				return "", errSyncRootBlocked
			}
			next := p.storeFor(path)
			if next == "" || root != "" && !strings.EqualFold(next, root) {
				return "", errCrossVolume
			}
			root = next
		}
	}
	if root == "" {
		return "", errPolicyDenied
	}
	return root, nil
}

// Route using only configured folders. Never enumerate drives or trust a manifest path.
func (e *undoEngine) eachStore(fn func(*undoEngine, uint32) error) error {
	v := e.view()
	p := v.Policy.resolved()
	roots := []string{p.primary()}
	for _, folders := range [][]string{p.KnownFolders, p.AllowedFolders, p.SessionFolders} {
		for _, dir := range folders {
			if validLocalPath(dir) && p.allowed(dir) {
				roots = append(roots, p.storeFor(dir))
			}
		}
	}
	seen := map[string]bool{}
	for _, root := range roots {
		k := strings.ToLower(root)
		if root == "" || seen[k] {
			continue
		}
		seen[k] = true
		v.Policy = p
		v.Policy.selectRoot(root)
		if err := v.locked(false, fn); err != nil && err != errNoUndoStore {
			return err
		}
	}
	return nil
}
func (e *undoEngine) withStore(id string, fn func(*undoEngine, uint32) error) error {
	var selected *undoEngine
	err := e.eachStore(func(local *undoEngine, serial uint32) error {
		all, err := local.loadAll(serial)
		if err != nil {
			return err
		}
		for _, tx := range all {
			if tx.TxID == id {
				if selected != nil {
					return errManifestTampered
				}
				selected = local
				break
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if selected == nil {
		return errManifestTampered
	}
	return selected.locked(false, fn)
}

var storeSecurity = syscall.NewLazyDLL("advapi32.dll")

func privateDescriptor() (uintptr, error) {
	if storeSID() == "" {
		return 0, errPolicyDenied
	}
	sddl := "O:" + storeSID() + "D:P(A;OICI;FA;;;" + storeSID() + ")"
	var sd uintptr
	ok, _, err := storeSecurity.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW").Call(uintptr(unsafe.Pointer(u16ptr(sddl))), 1, uintptr(unsafe.Pointer(&sd)), 0)
	if ok == 0 {
		return 0, err
	}
	return sd, nil
}
func (p policyOptions) mkdirStore(path string) error {
	if !p.secondary() {
		return os.Mkdir(path, 0700)
	}
	if path != p.UndoRoot {
		return errPolicyDenied
	}
	sd, err := privateDescriptor()
	if err != nil {
		return err
	}
	defer kernel32.NewProc("LocalFree").Call(sd)
	sa := syscall.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err = syscall.CreateDirectory(u16ptr(path), &sa); err != nil {
		return err
	}
	return syscall.SetFileAttributes(u16ptr(path), syscall.FILE_ATTRIBUTE_HIDDEN)
}

// Compare the owner and protected, inheritable single-user DACL before opening any payload.
func verifyStoreACL(path string) error {
	expected, err := privateDescriptor()
	if err != nil {
		return err
	}
	defer kernel32.NewProc("LocalFree").Call(expected)
	var actual uintptr
	r, _, _ := storeSecurity.NewProc("GetNamedSecurityInfoW").Call(uintptr(unsafe.Pointer(u16ptr(path))), 1, 5, 0, 0, 0, 0, uintptr(unsafe.Pointer(&actual)))
	if r != 0 {
		return errPolicyDenied
	}
	defer kernel32.NewProc("LocalFree").Call(actual)
	describe := func(sd uintptr) []byte {
		var s *uint16
		var n uint32
		ok, _, _ := storeSecurity.NewProc("ConvertSecurityDescriptorToStringSecurityDescriptorW").Call(sd, 1, 5, uintptr(unsafe.Pointer(&s)), uintptr(unsafe.Pointer(&n)))
		if ok == 0 {
			return nil
		}
		defer kernel32.NewProc("LocalFree").Call(uintptr(unsafe.Pointer(s)))
		return []byte(syscall.UTF16ToString(unsafe.Slice(s, n)))
	}
	want := describe(expected)
	if len(want) == 0 || !bytes.Equal(want, describe(actual)) {
		return errPolicyDenied
	}
	return nil
}
