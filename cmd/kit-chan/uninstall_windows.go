package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

type uninstallPlan struct {
	root, desktop, subKey          string
	engine                         *undoEngine
	eraseKey, eraseData, toDesktop bool
	removeExe                      func(string) error
}

func undoPresent(root string) (bool, error) {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return false, nil
	}
	for _, d := range entries {
		if d.Name() != "undo.lock" {
			return true, nil
		}
	}
	return false, err
}

// Never recursively erase a transaction. An unrecognized file blocks removal.
func transactionFiles(dir string, tx *undoManifest) ([]string, error) {
	if _, err := packageBytes(dir); err != nil {
		return nil, err
	}
	allowed := map[string]bool{}
	allowedDirs := map[string]bool{}
	for i, op := range tx.Ops {
		if op.Index != i {
			return nil, errManifestTampered
		}
		var prefixes []string
		switch op.Kind {
		case opQuarantine:
			prefixes = []string{""}
		case opEditFile:
			prefixes = []string{"", "old_", "new_", "replaced_", "restore_"}
		case opCreateFile:
			prefixes = []string{"new_", "reverted_"}
		case opMoveRename:
			prefixes = []string{"restore_"}
		case opCreateDir:
			allowedDirs[slot(dir, "new_", op.Index)] = true
		default:
			return nil, errManifestTampered
		}
		for _, prefix := range prefixes {
			allowed[slot(dir, prefix, op.Index)] = true
		}
	}
	payload := filepath.Join(dir, "payload")
	manifest := filepath.Join(dir, "manifest.json")
	var files []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (path == dir || path == payload) || path == manifest && !d.IsDir() {
			return nil
		}
		if (d.IsDir() && !allowedDirs[path]) || (!d.IsDir() && !allowed[path]) {
			return errManifestTampered
		}
		files = append(files, path)
		return nil
	})
	return append(files, manifest, payload, dir), err
}

// Once the manifest is gone only an empty payload directory may remain.
func finishDrop(dir, id string) error {
	if _, err := packageBytes(dir); err != nil {
		return err
	}
	var tx undoManifest
	if _, err := os.Lstat(filepath.Join(dir, "manifest.json")); !os.IsNotExist(err) {
		tx, err = readUndoManifest(dir, id)
		if err != nil || (tx.State != txCommitted && tx.State != txRolledBack) {
			return errManifestTampered
		}
	}
	files, err := transactionFiles(dir, &tx)
	if err != nil {
		return err
	}
	for _, path := range files {
		if err := removeIfPresent(path); err != nil {
			return err
		}
	}
	return nil
}

// Keep mixed batches intact until every held file has a verified second
// copy. Rolling back the entire batch could also undo unrelated edits.
func (e *undoEngine) rescueHeldFiles(desktop string) error {
	if err := e.RecoverIncomplete(); err != nil {
		return err
	}
	var saved string
	err := e.locked(false, func(local *undoEngine, volume uint32) error {
		all, err := local.loadAll(volume)
		if err != nil {
			return err
		}
		for _, tx := range all {
			if _, err := transactionFiles(local.dir(tx.TxID), tx); err != nil {
				return err
			}
			if tx.State != txCommitted && tx.State != txRolledBack {
				return errUndoInProgress
			}
			pure := true
			for _, op := range tx.Ops {
				if op.Kind != opQuarantine {
					pure = false
				}
			}
			if pure && tx.State == txCommitted && desktop == "" {
				result, err := local.rollback(tx)
				if err != nil {
					return err
				}
				if len(result.Skipped) != 0 {
					return errChanged
				}
			}
			for _, op := range tx.Ops {
				if op.Kind != opQuarantine {
					continue
				}
				src := slot(local.dir(tx.TxID), "", op.Index)
				if _, err := os.Lstat(src); os.IsNotExist(err) {
					if tx.State != txRolledBack {
						return errChanged
					}
					continue
				}
				if err := verifyFile(src, op.Before); err != nil {
					return err
				}
				dst := op.SrcPath
				if desktop != "" {
					if saved == "" {
						saved, err = os.MkdirTemp(desktop, "Kit-chan-saved-files-*")
						if err != nil {
							return err
						}
					}
					dst = filepath.Join(saved, filepath.Base(dst))
				}
				for n := 0; n <= 1000; n++ {
					path := dst
					if n > 0 {
						if desktop == "" {
							path = op.conflictName(n)
						} else {
							path = filepath.Join(saved, fmt.Sprintf("%d-%s", n, filepath.Base(dst)))
						}
					}
					if desktop == "" {
						pin, err := local.Policy.pinUser(path, op.Kind, true)
						if err != nil {
							return err
						}
						defer pin.close()
					}
					err = durableCopy(src, path, op.Before)
					if !os.IsExist(err) {
						break
					}
				}
				if err != nil {
					return err
				}
			}
		}
		// The lock excludes writers. Remove only validated transaction directories.
		for _, tx := range all {
			dir := local.dir(tx.TxID)
			if _, err := transactionFiles(dir, tx); err != nil {
				return err
			}
			drop := local.dir(".drop-" + tx.TxID)
			if err := os.Rename(dir, drop); err != nil {
				return err
			}
			if err := finishDrop(drop, tx.TxID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoUndoStore) {
		return err
	}
	root := e.Policy.UndoRoot
	if err := removeIfPresent(filepath.Join(root, "undo.lock")); err != nil {
		return err
	}
	return removeIfPresent(root)
}

func (p uninstallPlan) run() error {
	if p.desktop == "" || p.root == "" || p.subKey == "" || p.engine == nil || p.removeExe == nil {
		return os.ErrInvalid
	}
	dest := ""
	if p.toDesktop {
		dest = p.desktop
	}
	if err := p.engine.rescueHeldFiles(dest); err != nil {
		return err
	}
	if err := setAutostartAt(p.subKey, autostartValueName, false, ""); err != nil {
		return err
	}
	if err := removeIfPresent(filepath.Join(p.desktop, "Kit-chan.lnk")); err != nil {
		return err
	}
	exe := filepath.Join(p.root, "Kit-chan.exe")
	for _, suffix := range []string{".old", ".bad", ".new", ".new.meta", ".new.manifest.json", ".new.manifest.sig", helperSuffix} {
		if err := removeIfPresent(exe + suffix); err != nil {
			return err
		}
	}
	if p.eraseKey {
		for _, file := range []string{"key.dat", "key.dpapi", "key.dat.tmp"} {
			if err := removeIfPresent(filepath.Join(p.root, file)); err != nil {
				return err
			}
		}
	}
	if p.eraseData {
		for _, file := range []string{"history.json", "history.json.tmp", "settings.json", "settings.json.tmp", "settings.json.corrupt"} {
			if err := removeIfPresent(filepath.Join(p.root, file)); err != nil {
				return err
			}
		}
		logs := filepath.Join(p.root, "logs")
		if _, err := packageBytes(logs); err == nil {
			if err = os.RemoveAll(logs); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if err := p.removeExe(exe); err != nil {
		return err
	}
	if !p.eraseData {
		(&settingsStore{path: filepath.Join(p.root, "settings.json")}).event("UNINSTALL_OK")
	}
	_ = os.Remove(p.root) // empty only
	return nil
}

const (
	removedExePrefix         = "Kit-chan-removed-"
	removedExeSuffix         = ".exe"
	movefileDelayUntilReboot = 0x4
)

func isSafeStageDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return false
	}
	attrs, err := syscall.GetFileAttributes(u16ptr(dir))
	if err != nil {
		return false
	}
	return attrs&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 && attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

func sameWindowsVolume(a, b string) bool {
	va := filepath.VolumeName(a)
	vb := filepath.VolumeName(b)
	return va != "" && strings.EqualFold(va, vb)
}

// stageRunningExeRemoval moves a currently running executable out of its
// installation folder onto the same volume (typically %TEMP%) using pure Win32
// rename semantics — no hidden PowerShell/cmd child processes or shell scripts.
func stageRunningExeRemoval(path, preferredTempDir string) (string, error) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	parent := filepath.Dir(path)
	candidates := []string{
		preferredTempDir,
		filepath.Join(filepath.Dir(parent), "Temp"),
		parent,
	}
	stageDir := ""
	for _, cand := range candidates {
		if strings.TrimSpace(cand) == "" {
			continue
		}
		if abs, err := filepath.Abs(cand); err == nil {
			cand = abs
		}
		if sameWindowsVolume(path, cand) && isSafeStageDir(cand) {
			stageDir = cand
			break
		}
	}
	if stageDir == "" {
		return "", os.ErrInvalid
	}
	tmp, err := os.CreateTemp(stageDir, removedExePrefix+"*"+removedExeSuffix)
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	if err = tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err = os.Rename(path, tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	// Best-effort cleanup on reboot (succeeds when elevated; ignored otherwise).
	_, _, _ = moveProc.Call(uintptr(unsafe.Pointer(u16ptr(tmpPath))), 0, movefileDelayUntilReboot)
	return tmpPath, nil
}

func cleanupRemovedExeTemps(tempDir string) {
	if !isSafeStageDir(tempDir) {
		return
	}
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		lower := strings.ToLower(name)
		if !strings.HasPrefix(lower, strings.ToLower(removedExePrefix)) || !strings.HasSuffix(lower, removedExeSuffix) {
			continue
		}
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		full := filepath.Join(tempDir, name)
		attrs, err := syscall.GetFileAttributes(u16ptr(full))
		if err != nil || attrs&(syscall.FILE_ATTRIBUTE_DIRECTORY|syscall.FILE_ATTRIBUTE_REPARSE_POINT) != 0 {
			continue
		}
		_ = os.Remove(full)
	}
}

func removeInstalledExe(path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if !sameWindowsPath(self, path) {
		return removeIfPresent(path)
	}
	_, err = stageRunningExeRemoval(path, os.TempDir())
	return err
}

func (m *mascot) uninstall(e *undoEngine) bool {
	present, err := undoPresent(e.Policy.UndoRoot)
	if err == nil {
		items := []panelItem{{0, panelText, 26, T("remove.intro")}, {10, panelCheck, 20, T("remove.key")}, {11, panelCheck, 22, T("remove.data")}}
		if present {
			items = append(items, panelItem{0, panelText, 24, T("remove.held")}, panelItem{12, panelRadio, 24, T("remove.restore")}, panelItem{13, panelRadio, 24, T("remove.desktop")})
		}
		items = append(items, panelItem{2, 1, 20, T("chat.cancel")}, panelItem{3, 0, 20, T("menu.uninstall")})
		id, flags := m.panel(T("menu.uninstall"), items...)
		if id != 3 {
			return false
		}
		if present && flags&12 == 0 {
			return false
		}
		plan := uninstallPlan{appDataDir(), desktopDir(), autostartRunSubKey, e, flags&1 != 0, flags&2 != 0, flags&8 != 0, removeInstalledExe}
		if now, checkErr := undoPresent(e.Policy.UndoRoot); checkErr != nil || now && !present {
			err = errChanged
		} else {
			err = plan.run()
		}
	}
	if err != nil {
		m.settings.event("UNINSTALL_FAILED")
		messageBox(m.hwnd, T("remove.failed"), T("app.name"), mbOK|mbIconError)
		return false
	}
	procDestroyWindow.Call(m.hwnd)
	return true
}
