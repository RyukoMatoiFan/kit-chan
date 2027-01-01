package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

type StoreHealth uint8

const (
	StoreHealthReady StoreHealth = iota
	StoreHealthRecovering
	StoreHealthReadOnly
	StoreHealthUnavailable
)

// Engines are copied for individual steps. Serialize publication and snapshots
// without embedding a non-copyable mutex in those copies.
var engineMu sync.RWMutex

func (e *undoEngine) view() undoEngine {
	engineMu.RLock()
	defer engineMu.RUnlock()
	v := *e
	v.Policy.SessionFolders = append([]string(nil), e.Policy.SessionFolders...)
	v.Policy.AllowedFolders = append([]string(nil), e.Policy.AllowedFolders...)
	return v
}
func (e *undoEngine) setSessionFolders(folders []string) {
	engineMu.Lock()
	defer engineMu.Unlock()
	e.Policy.SessionFolders = append([]string(nil), folders...)
}
func (e *undoEngine) setAllowedFolders(folders []string) {
	engineMu.Lock()
	defer engineMu.Unlock()
	e.Policy.AllowedFolders = append([]string(nil), folders...)
}
func (e *undoEngine) setHealth(h StoreHealth, reason error) {
	engineMu.Lock()
	defer engineMu.Unlock()
	e.health, e.healthReason = h, reason
}
func (e *undoEngine) maintain(work func() error) error {
	if remoteActive() {
		e.setHealth(StoreHealthReadOnly, errRemote)
		return errRemote
	}
	e.setHealth(StoreHealthRecovering, nil)
	err := work()
	if err != nil {
		e.setHealth(StoreHealthReadOnly, err)
	} else {
		e.setHealth(StoreHealthReady, nil)
	}
	return err
}

var errRemote = errors.New("remote control active")
var errStoreReadOnly = errors.New("undo store not ready")

type lockedFileError struct{ apps string }

func (l lockedFileError) Error() string { return T("guard.locked", l.apps) }
func humanError(err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.FriendlyMessage("")
	}
	for _, item := range []struct {
		err error
		key string
	}{
		{errCrossVolume, "guard.volume"}, {errSyncRootBlocked, "guard.sync"}, {errHardLinkBlocked, "guard.link"},
		{errReparseBlocked, "guard.link"}, {errWindowGone, "coach.window_gone"}, {errHighlightUnverified, "coach.unverified"},
		{errDangerousControl, "guard.control"}, {errPolicyDenied, "agent.file_denied"}, {errUIAUnavailable, "guard.ui"},
	} {
		if errors.Is(err, item.err) {
			return T(item.key)
		}
	}
	return guardMessage(err)
}
func guardMessage(err error) string {
	var locked lockedFileError
	switch {
	case errors.Is(err, errRemote):
		return T("guard.remote")
	case errors.Is(err, errStoreReadOnly):
		return T("guard.store")
	case errors.Is(err, errChanged):
		return T("guard.changed")
	case errors.As(err, &locked):
		return locked.Error()
	}
	return ""
}
func (e *undoEngine) allowMutation() error {
	if remoteActive() {
		return errRemote
	}
	if e == nil {
		return errStoreReadOnly
	}
	v := e.view()
	if v.health == StoreHealthReadOnly && errors.Is(v.healthReason, errRemote) {
		return e.RecoverIncomplete()
	}
	if v.health != StoreHealthReady {
		return errStoreReadOnly
	}
	return nil
}

var remoteActive = remoteSession
var checkLockingAppsFunc = CheckLockingApps

func remoteProcess(name string) bool {
	name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	switch name {
	case "assistant", "ассистент", "safib", "safibassistant", "rms", "client32", "remoting_host":
		return true
	}
	for _, p := range []string{"rudesktop", "rutserv", "rfusclient", "remote utilities", "litemanager", "romserver", "romviewer", "anyviewer", "getscreen", "hoptodesk", "splashtop", "screenconnect", "netsupport", "chrome remote desktop", "supremo", "ultraviewer", "anydesk", "rustdesk", "teamviewer", "aeroadmin", "ammyy", "quickassist", "quick assist", "aa_v3"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
func remoteSession() bool {
	// Never alarm users or disable local helpers based on background remote-access
	// services (e.g. Chrome Remote Desktop remoting_host.exe) or family RDP help.
	// Anti-scam warnings remain active for suspicious chat text, screenshots, and windows.
	return false
}
func protectedName(path string) bool {
	path = strings.ToLower(path)
	switch filepath.Ext(path) {
	case ".lnk", ".url":
		return true
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		switch part {
		case "desktop.ini", "1c", "1cv8", "1cv7", "outlook files", "файлы outlook", ".git", ".svn", ".hg", "my games", "saved games", "appdata", "node_modules":
			return true
		}
	}
	return false
}
func checkUnlocked(path string) error {
	apps, err := checkLockingAppsFunc(path)
	if err != nil {
		return fmt.Errorf("Restart Manager: %w", err)
	}
	if len(apps) > 0 {
		return lockedFileError{displayLiteral(strings.Join(apps, ", "))}
	}
	return nil
}
