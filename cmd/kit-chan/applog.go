package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const logLimit = 256 << 10

var logMu sync.Mutex

// Only fixed codes cross the logging boundary, including on clipboard export.
func validEvent(code string) bool {
	if _, ok := friendComponents[code]; ok {
		return true
	}
	switch code {
	case "AUTO_INSTALL_OK", "AUTO_INSTALL_LAUNCH_EXISTING", "AUTO_INSTALL_FAILED", "UPDATE_BOOT_APPLY":
		return true
	case "APP_START", "UPDATE_PUBKEY_MISSING", "UPDATE_CHECK_OK", "UPDATE_CHECK_FAILED", "UPDATE_STAGED", "UPDATE_APPLIED", "UPDATE_ROLLBACK", "UPDATE_BLOCKED_VERSION", "UPDATE_APPLY_FAILED", "SETTINGS_CORRUPT_BACKUP", "INSTALL_LOCAL_OK", "INSTALL_FAILED", "UNINSTALL_OK", "UNINSTALL_FAILED":
		return true
	}
	return false
}
func (st *settingsStore) logPath() string {
	if st == nil || st.path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(st.path), "logs", "kit-chan.log")
}
func (st *settingsStore) event(code string) {
	path := st.logPath()
	if path == "" || !validEvent(code) {
		return
	}
	logMu.Lock()
	defer logMu.Unlock()
	line := time.Now().UTC().Format(time.RFC3339) + " " + code + "\n"
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size()+int64(len(line)) > logLimit {
		if err := os.Rename(path+".1", path+".2"); err != nil && !os.IsNotExist(err) {
			return
		}
		if os.Rename(path, path+".1") != nil {
			return
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err == nil {
		defer f.Close()
		_, _ = f.WriteString(line)
	}
}
func (st *settingsStore) recentEvents() string {
	logMu.Lock()
	defer logMu.Unlock()
	var codes []string
	for _, suffix := range []string{"", ".1", ".2"} {
		raw, _ := os.ReadFile(st.logPath() + suffix)
		lines := strings.Split(string(raw), "\n")
		for i := len(lines) - 1; i >= 0 && len(codes) < 8; i-- {
			_, code, _ := strings.Cut(lines[i], " ")
			if validEvent(code) {
				codes = append(codes, code)
			}
		}
		if len(codes) == 8 {
			break
		}
	}
	return strings.Join(codes, ", ")
}
