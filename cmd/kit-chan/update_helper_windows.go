package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const helperSuffix = ".apply.exe"

func waitParent(pid int) error {
	if pid <= 0 || pid == os.Getpid() {
		return os.ErrInvalid
	}
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, syscall.Errno(87)) {
		return nil
	} // already exited
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	result, err := syscall.WaitForSingleObject(h, 30000)
	if err != nil {
		return err
	}
	if result != syscall.WAIT_OBJECT_0 {
		return os.ErrDeadlineExceeded
	}
	return nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return string(h.Sum(nil)), err
}

func applyUpdateHelper(args []string) error {
	if len(args) != 2 {
		return os.ErrInvalid
	}
	self, err := os.Executable()
	exe := args[0]
	if err != nil || !filepath.IsAbs(exe) || !sameWindowsPath(self, exe+helperSuffix) {
		return os.ErrInvalid
	}
	pid, err := strconv.Atoi(args[1])
	if err != nil {
		return err
	}
	if err = waitParent(pid); err != nil {
		return err
	}
	// A stale helper must never replace a different installation.
	a, err := fileDigest(self)
	if err != nil {
		return err
	}
	b, err := fileDigest(exe)
	if err != nil || a != b {
		return os.ErrInvalid
	}
	u := newAppUpdater(updaterConfig{ExePath: exe, CurrentVersion: appVersion, PubKey: updatePubKey, Store: defaultSettingsStore()})
	return u.swapAndWatch()
}

func healthInterval() time.Duration {
	ms, err := strconv.Atoi(os.Getenv("KITCHAN_HEALTH_CONFIRM_MS"))
	if err == nil && ms > 0 && ms <= 300000 {
		return time.Duration(ms) * time.Millisecond
	}
	return updateHealthConfirm
}

const readyEnv = "KITCHAN_UI_READY"
const readyPrefix = `Local\KitChan-ready-`

func createReadyEvent() (syscall.Handle, string, error) {
	id, err := newTurnID()
	if err != nil {
		return 0, "", err
	}
	name := readyPrefix + id
	h, _, err := kernel32.NewProc("CreateEventW").Call(0, 1, 0, uintptr(unsafe.Pointer(u16ptr(name))))
	if h == 0 {
		return 0, "", err
	}
	if err == syscall.ERROR_ALREADY_EXISTS {
		syscall.CloseHandle(syscall.Handle(h))
		return 0, "", err
	}
	return syscall.Handle(h), name, nil
}
func signalUpdateReady() {
	name := os.Getenv(readyEnv)
	os.Unsetenv(readyEnv)
	if !strings.HasPrefix(name, readyPrefix) {
		return
	}
	h, _, _ := kernel32.NewProc("OpenEventW").Call(2, 0, uintptr(unsafe.Pointer(u16ptr(name))))
	if h != 0 {
		defer syscall.CloseHandle(syscall.Handle(h))
		kernel32.NewProc("SetEvent").Call(h)
	}
}
func uiReady(h syscall.Handle) bool {
	state, err := syscall.WaitForSingleObject(h, 0)
	return err == nil && state == syscall.WAIT_OBJECT_0
}

func watchLaunch(exe string) error {
	cmd := exec.Command(exe, "--updated")
	cmd.Dir = filepath.Dir(exe)
	return watchProcess(cmd, healthInterval())
}
func watchProcess(cmd *exec.Cmd, timeout time.Duration) error {
	ready, name, err := createReadyEvent()
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(ready)

	cmd.Env = append(os.Environ(), readyEnv+"="+name)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil && !uiReady(ready) {
			return os.ErrInvalid
		}
		return err
	case <-timer.C:
		if uiReady(ready) {
			return nil
		}
		if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		<-done
		return os.ErrDeadlineExceeded
	}
}

func replaceUpdateExe(exe, staged, old string) error {
	const ignoreMergeErrors = 0x2
	ok, _, err := replaceProc.Call(uintptr(unsafe.Pointer(u16ptr(exe))), uintptr(unsafe.Pointer(u16ptr(staged))), uintptr(unsafe.Pointer(u16ptr(old))), ignoreMergeErrors, 0, 0)
	if ok != 0 {
		return nil
	}
	// ReplaceFileW can leave the original only at the backup path.
	if _, statErr := os.Lstat(exe); os.IsNotExist(statErr) {
		return errors.Join(err, os.Rename(old, exe))
	}
	return err
}

func (u *appUpdater) swapAndWatch() error {
	exe, old := u.cfg.ExePath, u.oldExePath()
	resume := func(cause error) error {
		u.clearStagedLocked()
		u.persistCheckState("", "")
		return errors.Join(cause, u.cfg.Relaunch(exe, "--rollback"))
	}
	meta, err := u.verifyStagedLocked()
	if err != nil {
		return resume(err)
	}
	if err = replaceUpdateExe(exe, u.newExePath(), old); err != nil {
		return resume(err)
	}
	u.clearStagedLocked()
	// Check the activated file too, including a replacement racing the rename.
	digest, err := fileDigest(exe)
	if err == nil && !strings.EqualFold(hex.EncodeToString([]byte(digest)), meta.SHA256) {
		err = os.ErrInvalid
	}
	if err == nil {
		err = watchLaunch(exe)
	}
	if err == nil {
		u.cfg.Store.event("UPDATE_APPLIED")
		return nil
	}
	if moveErr := os.Rename(exe, u.badExePath()); moveErr != nil {
		// A locked .bad should not prevent restoring the last known good copy.
		if restore := os.Rename(old, exe); restore != nil {
			return errors.Join(err, moveErr, restore)
		}
	} else if restore := os.Rename(old, exe); restore != nil {
		return errors.Join(err, restore, os.Rename(u.badExePath(), exe))
	}
	_, saveErr := u.cfg.Store.update(func(s *appSettings) {
		s.RolledBackVersions = append(s.RolledBackVersions, meta.Version)
		delete(s.UpdateChecks, checkPath(exe))
	})
	u.cfg.Store.event("UPDATE_ROLLBACK")
	return errors.Join(saveErr, u.cfg.Relaunch(exe, "--rollback"))
}
