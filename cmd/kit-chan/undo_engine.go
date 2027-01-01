//go:build windows

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
	"unsafe"
)

var (
	errManifestTampered = errors.New("undo manifest failed integrity or policy validation")
)

type fileSnapshot struct {
	CanonicalPath string       `json:"canonical_path"`
	Identity      fileIdentity `json:"identity"`
	Size          int64        `json:"size"`
	ModTimeUnixNs int64        `json:"mod_time_unix_ns"`
	SHA256        string       `json:"sha256"`
}

type txState string

const (
	txRecycling   txState = "recycling"
	txIntent      txState = "intent"
	txCaptured    txState = "captured"
	txCommitted   txState = "committed"
	txRollingBack txState = "rolling_back"
	txRolledBack  txState = "rolled_back"
)

type undoOpKind string

const (
	opQuarantine undoOpKind = "quarantine"
	opMoveRename undoOpKind = "move_rename"
	opEditFile   undoOpKind = "edit_file"
	opCreateFile undoOpKind = "create_file"
	opCreateDir  undoOpKind = "create_dir"
)

type opExecState string

const (
	opPending  opExecState = "pending"
	opCaptured opExecState = "captured"
	opApplied  opExecState = "applied"
	opReverted opExecState = "reverted"
	opConflict opExecState = "conflict"
)

type undoOpSpec struct {
	Kind       undoOpKind
	expected   *fileSnapshot
	SrcPath    string
	DstPath    string
	NewContent []byte // only for opEditFile / opCreateFile
	MaxBytes   int
	PreserveNL bool // preserve BOM and CRLF/LF on opEditFile
}

type undoOpRecord struct {
	RestorePath   string        `json:"restore_path,omitempty"`
	Restoring     *fileSnapshot `json:"restoring,omitempty"`
	Index         int           `json:"index"`
	Kind          undoOpKind    `json:"kind"`
	SrcPath       string        `json:"src_path"`
	DstPath       string        `json:"dst_path,omitempty"`
	PayloadRel    string        `json:"payload_rel,omitempty"`
	PayloadSHA256 string        `json:"payload_sha256,omitempty"`
	Before        *fileSnapshot `json:"before,omitempty"`
	ActualAfter   *fileSnapshot `json:"actual_after,omitempty"`
	OpState       opExecState   `json:"op_state"`
	Unapplied     bool          `json:"unapplied,omitempty"`
}

type undoManifest struct {
	quotaWarning  bool
	SessionID     string         `json:"session_id,omitempty"`
	TurnID        string         `json:"turn_id,omitempty"`
	StepIndex     int            `json:"step_index,omitempty"`
	SchemaVersion int            `json:"schema_version"`
	TxID          string         `json:"tx_id"`
	SessionEpoch  uint64         `json:"session_epoch"`
	CreatedAt     time.Time      `json:"created_at"`
	Summary       string         `json:"summary"`
	State         txState        `json:"state"`
	Ops           []undoOpRecord `json:"ops"`
}

type undoConflict struct {
	OpIndex int
	Path    string
	SavedAs string
	Reason  string
}

type restoreResult struct {
	TxID      string
	Restored  int
	Conflicts []undoConflict
	Skipped   []string
}

type undoEngineHooks struct {
	Clock      func() time.Time
	CrashAfter func(stage string, opIdx int) error
}

type undoEngine struct {
	health        StoreHealth
	healthReason  error
	sessionEpoch  uint64
	step          undoStep
	intents       map[string]undoTurnIntent
	Policy        policyOptions
	Hooks         undoEngineHooks
	RetentionDays int
}

const (
	maxUndoBytes     = 2 << 30
	maxBatchFiles    = 50
	maxBatchBytes    = 500 << 20
	maxManifestBytes = 4 << 20
)

var (
	txPattern      = regexp.MustCompile("^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$")
	digestPattern  = regexp.MustCompile("^[0-9a-f]{64}$")
	errNoUndoStore = errors.New("undo store absent")
	errBatchLimit  = errors.New("batch exceeds file count or size limit")
	errChanged     = errors.New("file changed during transaction")
	moveProc       = kernel32.NewProc("MoveFileExW")
	replaceProc    = kernel32.NewProc("ReplaceFileW")
	lockProc       = kernel32.NewProc("LockFileEx")
)

func (e *undoEngine) now() time.Time {
	if e.Hooks.Clock != nil {
		return e.Hooks.Clock().UTC()
	}
	return time.Now().UTC()
}

func (e *undoEngine) crash(stage string, i int) error {
	if e.Hooks.CrashAfter != nil {
		return e.Hooks.CrashAfter(stage, i)
	}
	return nil
}

func (e *undoEngine) dir(id string) string { return filepath.Join(e.Policy.UndoRoot, id) }
func slot(dir, name string, i int) string {
	return filepath.Join(dir, "payload", fmt.Sprintf("%s%d", name, i))
}

func (r undoOpRecord) target() string {
	if r.DstPath != "" {
		return r.DstPath
	}
	return r.SrcPath
}

func (r undoOpRecord) staging(id string) string {
	return filepath.Join(filepath.Dir(r.SrcPath), fmt.Sprintf(".kit-%s-%d.tmp", id, r.Index))
}

func (e *undoEngine) locked(create bool, fn func(*undoEngine, uint32) error) error {
	return e.lockedContext(context.Background(), create, fn)
}

func (e *undoEngine) lockedContext(ctx context.Context, create bool, fn func(*undoEngine, uint32) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	local := e.view()
	local.Policy = local.Policy.resolved()
	root := local.Policy.UndoRoot
	if !validLocalPath(root) || len(root) <= 3 {
		return errPolicyDenied
	}
	parent, err := pinPath(root, true, false)
	if err != nil {
		return errManifestTampered
	}
	defer parent.close()
	if isInsideSyncRoot(local.Policy, root, parent.attrs) {
		return errSyncRootBlocked
	}
	if parent.path != root {
		if !create {
			return errNoUndoStore
		}
		for parent.path != root {
			rest := strings.TrimPrefix(root[len(parent.path):], "\\")
			component, _, _ := strings.Cut(rest, "\\")
			next := filepath.Join(parent.path, component)
			if err = local.Policy.mkdirStore(next); err != nil && !os.IsExist(err) {
				return err
			}
			parent, err = pinPath(next, false, false)
			if err != nil {
				return err
			}
			defer parent.close()
		}
	}
	volume := parent.id.VolumeSerial
	if err = parent.ntfs(volume); err != nil {
		return err
	}
	if local.Policy.secondary() {
		if err := verifyStoreACL(root); err != nil {
			return err
		}
	}
	path := filepath.Join(root, "undo.lock")
	pin, err := pinPath(path, true, false)
	if err != nil {
		return errManifestTampered
	}
	defer pin.close()
	flags := os.O_RDWR
	if pin.path != path {
		if !create {
			if _, err = local.scanTransactions(volume, false); err != nil {
				return err
			}
		}
		flags |= os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, 0600)
	if os.IsExist(err) {
		return local.lockedContext(ctx, create, fn)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var ov syscall.Overlapped
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, _, lockErr := lockProc.Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
		if ok != 0 {
			break
		}
		if lockErr != syscall.Errno(33) || time.Now().After(deadline) {
			return lockErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn(&local, volume)
}

// A torn copy can only leave an unreferenced private temporary file.
func durableCopy(src, dst string, want *fileSnapshot) error {
	if _, err := os.Lstat(dst); err == nil {
		return os.ErrExist
	}
	pin, err := pinPath(src, false, false)
	if err != nil {
		return err
	}
	defer pin.close()
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), "copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	closed, moved := false, false
	defer func() {
		if !closed {
			_ = tmp.Close()
		}
		if !moved {
			_ = removeIfPresent(tmpName)
		}
	}()
	_, err = io.Copy(tmp, io.LimitReader(f, want.Size+1))
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	closed = true
	if err != nil {
		return err
	}
	saved, err := snapshot(tmpName)
	if err != nil {
		return err
	}
	if saved == nil || saved.Size != want.Size || saved.SHA256 != want.SHA256 {
		return errChanged
	}
	err = moveExclusive(tmpName, dst, saved)
	moved = err == nil
	return err
}

func (e *undoEngine) save(m *undoManifest) error {
	return saveManifest(e.dir(m.TxID), m)
}

func saveManifest(dir string, m *undoManifest) error {
	return saveJSON(dir, filepath.Join(dir, "manifest.json"), m)
}

func saveJSON(dir, dest string, m any) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data) > maxManifestBytes {
		return errBatchLimit
	}
	pin, err := pinPath(dir, false, false)
	if err != nil {
		return err
	}
	defer pin.close()
	f, err := os.CreateTemp(dir, "wal-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), dest)
	}
	if err != nil {
		_ = removeIfPresent(f.Name())
	}
	return err
}

func snapshot(path string) (*fileSnapshot, error) { return snapshotLimited(path, maxBatchBytes) }
func snapshotLimited(path string, limit int64) (*fileSnapshot, error) {
	return snapshotWithLimit(path, limit, false)
}

func snapshotForRevert(path string) (*fileSnapshot, error) {
	return snapshotWithLimit(path, maxBatchBytes, true)
}

func snapshotWithLimit(path string, limit int64, allowOversize bool) (*fileSnapshot, error) {
	pin, err := pinPath(path, true, false)
	if err != nil {
		return nil, err
	}
	defer pin.close()
	if pin.path != path {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	s := &fileSnapshot{CanonicalPath: path, Identity: pin.id, ModTimeUnixNs: st.ModTime().UnixNano(), Size: st.Size()}
	h := sha256.New()
	if !st.IsDir() {
		if s.Size > limit {
			if allowOversize {
				return s, nil
			}
			return nil, errBatchLimit
		}
		n, err := io.Copy(h, io.LimitReader(f, limit+1))
		if err != nil {
			return nil, err
		}
		after, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if n != s.Size || !after.ModTime().Equal(st.ModTime()) {
			return nil, errChanged
		}
	}
	s.SHA256 = fmt.Sprintf("%x", h.Sum(nil))
	return s, nil
}

func sameFile(a, b *fileSnapshot) bool {
	return a != nil && b != nil && a.SHA256 != "" && a.Identity == b.Identity && a.Size == b.Size && a.SHA256 == b.SHA256 && a.ModTimeUnixNs == b.ModTimeUnixNs
}

func verifyFile(path string, want *fileSnapshot) error {
	got, err := snapshot(path)
	if err != nil {
		return err
	}
	if !sameFile(got, want) {
		return errChanged
	}
	return nil
}

func moveExclusive(src, dst string, want *fileSnapshot) error {
	from, err := pinPath(src, false, true)
	if err != nil {
		return err
	}
	defer from.close()
	to, err := pinPath(filepath.Dir(dst), false, false)
	if err != nil {
		return err
	}
	defer to.close()
	if err = verifyFile(src, want); err != nil {
		return err
	}
	ok, _, err := moveProc.Call(uintptr(unsafe.Pointer(u16ptr(src))), uintptr(unsafe.Pointer(u16ptr(dst))), 8)
	if ok == 0 {
		return err
	}
	return verifyFile(dst, want)
}

func replaceChecked(target, stage, backup, payload string, before, after, original *fileSnapshot) error {
	for _, path := range []string{target, stage, backup, payload} {
		pin, err := pinPath(path, path == backup, true)
		if err != nil {
			return err
		}
		defer pin.close()
		if path == backup && pin.path == path {
			return os.ErrExist
		}
	}
	if err := verifyFile(stage, after); err != nil {
		return err
	}
	if err := verifyFile(target, before); err != nil {
		return err
	}
	ok, _, callErr := replaceProc.Call(uintptr(unsafe.Pointer(u16ptr(target))), uintptr(unsafe.Pointer(u16ptr(stage))), uintptr(unsafe.Pointer(u16ptr(backup))), 2, 0, 0)
	if ok != 0 {
		return verifyFile(target, after)
	}
	switch callErr {
	case syscall.Errno(1175), syscall.Errno(1176), syscall.Errno(1177):
		// Windows can already have renamed the old file, even on failure.
		current, a := snapshot(target)
		pending, b := snapshot(stage)
		old, c := snapshot(backup)
		saved, d := snapshot(payload)
		if err := errors.Join(a, b, c, d); err != nil {
			return errors.Join(callErr, err)
		}
		if saved == nil || saved.SHA256 != original.SHA256 || pending != nil && !sameFile(pending, after) || old != nil && !sameFile(old, before) {
			return errors.Join(callErr, errChanged)
		}
		if sameFile(current, after) && pending == nil {
			return nil
		}
		if current == nil && sameFile(old, before) {
			return errors.Join(callErr, moveExclusive(backup, target, before))
		}
	}
	return callErr
}

func editContent(path string, data []byte, preserve bool) ([]byte, error) {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errPolicyDenied
	}
	if !preserve {
		return data, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	old, err := io.ReadAll(io.LimitReader(f, maxBatchBytes+1))
	if err != nil {
		return nil, err
	}
	if len(old) > maxBatchBytes {
		return nil, errPolicyDenied
	}
	_, format, err := decodeText(old)
	if err != nil {
		return nil, err
	}
	return format.encode(string(data))
}

func (e *undoEngine) ExecuteBatch(ops []undoOpSpec) (*undoManifest, error) {
	return e.ExecuteBatchContext(context.Background(), ops)
}

func (e *undoEngine) ExecuteBatchContext(ctx context.Context, ops []undoOpSpec) (*undoManifest, error) {
	return e.executeAuthorized(ctx, ops, nil)
}

func (e *undoEngine) executeAuthorized(ctx context.Context, ops []undoOpSpec, authorize func() error) (*undoManifest, error) {
	if err := e.allowMutation(); err != nil {
		return nil, err
	}
	if len(ops) == 0 || len(ops) > maxBatchFiles {
		return nil, errBatchLimit
	}
	var unrecovered bool
	var result *undoManifest
	local := e.view()
	local.Policy = local.Policy.resolved()
	root, err := local.Policy.batchRoot(ops)
	if err != nil {
		return nil, err
	}
	local.Policy.selectRoot(root)
	err = local.lockedContext(ctx, true, func(engine *undoEngine, volume uint32) error {
		if authorize != nil {
			if err := authorize(); err != nil {
				return err
			}
		} else if ctx.Value(navigationKey{}) != nil {
			return errPolicyDenied
		}
		m, err := engine.execute(ctx, ops, volume, &unrecovered)
		if err == nil {
			result = m
		}
		return err
	})
	if unrecovered {
		e.setHealth(StoreHealthReadOnly, err)
	}
	return result, err
}

func (e *undoEngine) execute(ctx context.Context, ops []undoOpSpec, volume uint32, unrecovered *bool) (*undoManifest, error) {
	now := e.now()
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	if !e.step.valid() {
		return nil, errManifestTampered
	}
	m := &undoManifest{SessionID: e.step.SessionID, TurnID: e.step.TurnID, StepIndex: e.step.StepIndex, SchemaVersion: 1, SessionEpoch: e.sessionEpoch, TxID: fmt.Sprintf("%s-%x", now.Format("20060102T150405Z"), suffix), CreatedAt: now, State: txIntent, Summary: fmt.Sprintf("%s (%d)", ops[0].Kind, len(ops))}
	dir := e.dir(m.TxID)
	var total, reserve int64
	seen := map[string]bool{}
	for i, op := range ops {
		if op.Kind == opRead || op.Kind != opEditFile && op.Kind != opCreateFile && len(op.NewContent) > 0 {
			return nil, errPolicyDenied
		}
		if err := checkPathPolicy(e.Policy, op); err != nil {
			return nil, err
		}
		for _, path := range []string{op.SrcPath, op.DstPath} {
			if path == "" {
				continue
			}
			key := strings.ToLower(path)
			if seen[key] {
				return nil, errPolicyDenied
			}
			seen[key] = true
			pin, err := e.Policy.pinUser(path, op.Kind, path == op.DstPath)
			if err != nil {
				return nil, err
			}
			defer pin.close()
			if path == op.DstPath && pin.path != filepath.Dir(path) {
				return nil, errPolicyDenied
			}
		}
		r := undoOpRecord{Index: i, Kind: op.Kind, SrcPath: op.SrcPath, DstPath: op.DstPath, OpState: opPending}
		size := int64(len(op.NewContent))
		if op.Kind == opCreateFile {
			reserve += size + 4096
		}
		if op.SrcPath != "" {
			if err := checkUnlocked(op.SrcPath); err != nil {
				return nil, err
			}
			before, err := snapshotLimited(op.SrcPath, maxBatchBytes-total)
			if err != nil {
				return nil, err
			}
			if before == nil || op.expected != nil && !sameFile(before, op.expected) {
				return nil, errChanged
			}

			r.Before = before
			size = max(size, before.Size)
			if op.Kind == opEditFile || op.Kind == opQuarantine {
				r.PayloadRel = fmt.Sprintf("payload/%d", i)
				r.PayloadSHA256 = before.SHA256
				reserve += before.Size
				if op.Kind == opEditFile {
					reserve += before.Size
				}
			}
		}
		total += size
		if total > maxBatchBytes {
			return nil, errBatchLimit
		}
		m.Ops = append(m.Ops, r)
	}
	if err := e.checkRetention(volume, reserve+maxManifestBytes, false, &m.quotaWarning); err != nil {
		return nil, err
	}
	initDir := e.dir(".init-" + m.TxID)
	if err := os.Mkdir(initDir, 0700); err != nil {
		return nil, err
	}
	initPin, err := pinPath(initDir, false, true)
	if err != nil {
		return nil, err
	}
	defer initPin.close()
	if err = os.Mkdir(filepath.Join(initDir, "payload"), 0700); err != nil {
		return nil, err
	}
	if err = saveManifest(initDir, m); err != nil {
		return nil, err
	}
	if err = e.crash("before_publish", -1); err != nil {
		return nil, err
	}
	if err = syscall.MoveFile(u16ptr(initDir), u16ptr(dir)); err != nil {
		return nil, err
	}
	payloadPin, err := pinPath(filepath.Join(dir, "payload"), false, false)
	if err != nil {
		return nil, errManifestTampered
	}
	defer payloadPin.close()
	if err = e.crash("intent", -1); err != nil {
		return nil, err
	}
	for i, op := range ops {
		r := &m.Ops[i]
		stage := slot(dir, "new_", i)
		switch op.Kind {
		case opEditFile, opCreateFile:
			data := op.NewContent
			if op.Kind == opEditFile {
				payload := slot(dir, "", i)
				if err = durableCopy(op.SrcPath, payload, r.Before); err != nil {
					return nil, err
				}
				saved, err := snapshot(payload)
				if err != nil {
					return nil, err
				}
				if saved == nil || saved.SHA256 != r.PayloadSHA256 {
					return nil, errChanged
				}
				data, err = editContent(payload, data, op.PreserveNL)
				if err != nil {
					return nil, err
				}
				if op.MaxBytes > 0 && len(data) > op.MaxBytes {
					return nil, errBatchLimit
				}
				total += max(r.Before.Size, int64(len(data))) - max(r.Before.Size, int64(len(op.NewContent)))
				if total > maxBatchBytes {
					return nil, errBatchLimit
				}
			}
			if err = writeExclusive(stage, bytes.NewReader(data)); err != nil {
				return nil, err
			}
		case opCreateDir:
			if err = os.Mkdir(stage, 0700); err != nil {
				return nil, err
			}
		case opMoveRename, opQuarantine:
			stage = op.SrcPath
		}
		r.ActualAfter, err = snapshot(stage)
		if err != nil {
			return nil, err
		}
		if r.ActualAfter == nil || stage == op.SrcPath && !sameFile(r.Before, r.ActualAfter) {
			return nil, errChanged
		}
		r.ActualAfter.CanonicalPath = r.target()
		if op.Kind == opQuarantine {
			r.ActualAfter.CanonicalPath = slot(dir, "", i)
		}
		r.OpState = opCaptured
		if err = e.save(m); err != nil {
			return nil, err
		}
	}
	m.State = txCaptured
	if err = e.save(m); err != nil {
		return nil, err
	}
	*unrecovered = true
	if err = e.crash("captured", -1); err != nil {
		return nil, err
	}
	rollbackFailure := func(err error) error {
		checked, checkErr := e.load(m.TxID, volume)
		if checkErr != nil {
			return errors.Join(err, checkErr)
		}
		restored, rollbackErr := e.rollback(checked)
		*unrecovered = rollbackErr != nil || checked.State != txRolledBack || len(restored.Conflicts) != 0 || len(restored.Skipped) != 0
		return errors.Join(err, rollbackErr)
	}
	if err = ctx.Err(); err != nil {
		return nil, rollbackFailure(err)
	}
	for i := range m.Ops {
		if err = ctx.Err(); err != nil {
			return nil, rollbackFailure(err)
		}
		if remoteActive() {
			return nil, rollbackFailure(errRemote)
		}
		r := &m.Ops[i]
		stage := slot(dir, "new_", i)
		switch r.Kind {
		case opEditFile:
			err = moveExclusive(stage, r.staging(m.TxID), r.ActualAfter)
			if err == nil {
				err = replaceChecked(r.SrcPath, r.staging(m.TxID), slot(dir, "old_", i), slot(dir, "", i), r.Before, r.ActualAfter, r.Before)
			}
		case opQuarantine, opMoveRename:
			err = moveExclusive(r.SrcPath, r.ActualAfter.CanonicalPath, r.Before)
		default:
			err = moveExclusive(stage, r.DstPath, r.ActualAfter)
		}
		if err != nil {
			return nil, rollbackFailure(err)
		}
		if err = e.crash("after_mutation", i); err != nil {
			return nil, err
		}
		r.OpState = opApplied
		if err = e.save(m); err != nil {
			return nil, rollbackFailure(err)
		}
		if err = e.crash("op_applied", i); err != nil {
			return nil, err
		}
	}
	if err = e.crash("before_commit", -1); err != nil {
		return nil, err
	}
	for _, r := range m.Ops {
		if err = verifyFile(r.ActualAfter.CanonicalPath, r.ActualAfter); err != nil {
			return nil, rollbackFailure(err)
		}
	}
	m.State = txCommitted
	if err = e.save(m); err != nil {
		return nil, rollbackFailure(err)
	}
	*unrecovered = false
	return m, nil
}

func validSnapshot(s *fileSnapshot, path string, volume uint32, dir bool) bool {
	return s != nil && s.CanonicalPath == path && s.Identity.VolumeSerial == volume && s.Identity.NumLinks == 1 && s.Identity.Attributes&(0x4000|syscall.FILE_ATTRIBUTE_REPARSE_POINT) == 0 && (s.Identity.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0) == dir && s.Size >= 0 && s.Size <= maxBatchBytes && digestPattern.MatchString(s.SHA256)
}

func readUndoManifest(dir, id string) (undoManifest, error) {
	path := filepath.Join(dir, "manifest.json")
	pin, err := pinPath(path, false, false)
	if err != nil {
		return undoManifest{}, errManifestTampered
	}
	defer pin.close()
	f, err := os.Open(path)
	if err != nil {
		return undoManifest{}, errManifestTampered
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil || len(raw) > maxManifestBytes || !utf8.Valid(raw) {
		return undoManifest{}, errManifestTampered
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var m undoManifest
	if dec.Decode(&m) != nil || dec.Decode(new(any)) != io.EOF || m.SchemaVersion != 1 || m.TxID != id || !(undoStep{m.SessionID, m.TurnID, m.StepIndex}).valid() || m.CreatedAt.IsZero() || len(m.Ops) == 0 || len(m.Ops) > maxBatchFiles {
		return undoManifest{}, errManifestTampered
	}
	return m, nil
}

func (e *undoEngine) load(id string, volume uint32) (*undoManifest, error) {
	if !txPattern.MatchString(id) {
		return nil, errManifestTampered
	}
	payloadPin, err := pinPath(filepath.Join(e.dir(id), "payload"), false, false)
	if err != nil {
		return nil, errManifestTampered
	}
	defer payloadPin.close()
	if payloadPin.id.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 || payloadPin.ntfs(volume) != nil {
		return nil, errManifestTampered
	}
	m, err := readUndoManifest(e.dir(id), id)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, r := range m.Ops {
		if r.Index != i || r.Kind == opRead || !validOpPaths(r.Kind, r.SrcPath, r.DstPath) {
			return nil, errManifestTampered
		}
		if r.Unapplied && (r.OpState != opReverted || r.Restoring != nil) {
			return nil, errManifestTampered
		}
		switch r.OpState {
		case opPending:
			if r.ActualAfter != nil {
				return nil, errManifestTampered
			}
			if m.State != txIntent && m.State != txRollingBack {
				return nil, errManifestTampered
			}
		case opCaptured:
			if m.State != txIntent && m.State != txCaptured && m.State != txRollingBack {
				return nil, errManifestTampered
			}
		case opApplied:
			if m.State != txCaptured && m.State != txCommitted && m.State != txRollingBack {
				return nil, errManifestTampered
			}
		case opConflict, opReverted:
			if m.State != txRollingBack && m.State != txRolledBack {
				return nil, errManifestTampered
			}
		default:
			return nil, errManifestTampered
		}
		for _, p := range []string{r.SrcPath, r.DstPath} {
			if p == "" {
				continue
			}
			key := strings.ToLower(p)
			if seen[key] || !strings.EqualFold(e.Policy.storeFor(p), e.Policy.UndoRoot) {
				return nil, errManifestTampered
			}
			seen[key] = true
			t, err := e.Policy.pinUserOpts(p, r.Kind, true, r.Kind != opCreateFile)
			if err != nil {
				return nil, errManifestTampered
			}
			err = t.ntfs(volume)
			t.close()
			if err != nil {
				return nil, errManifestTampered
			}
		}
		if r.SrcPath != "" {
			if !validSnapshot(r.Before, r.SrcPath, volume, false) {
				return nil, errManifestTampered
			}
		} else if r.Before != nil {
			return nil, errManifestTampered
		}
		payload := slot(e.dir(id), "", i)
		target := r.target()
		if r.Kind == opQuarantine {
			target = payload
		}
		if r.ActualAfter != nil || r.OpState != opPending && r.OpState != opReverted {
			if !validSnapshot(r.ActualAfter, target, volume, r.Kind == opCreateDir) {
				return nil, errManifestTampered
			}
			if (r.Kind == opQuarantine || r.Kind == opMoveRename) && !sameFile(r.Before, r.ActualAfter) {
				return nil, errManifestTampered
			}
		}
		if r.RestorePath != "" || r.Restoring != nil {
			if r.OpState == opPending || r.ActualAfter == nil {
				return nil, errManifestTampered
			}
			if m.State != txRollingBack && m.State != txRolledBack || r.SrcPath == "" || !validSnapshot(r.Restoring, r.RestorePath, volume, false) || r.Restoring.SHA256 != r.Before.SHA256 {
				return nil, errManifestTampered
			}
			if r.RestorePath != r.SrcPath && !r.validConflictPath() {
				return nil, errManifestTampered
			}
			t, err := e.Policy.pinUser(r.RestorePath, r.Kind, true)
			if err != nil {
				return nil, errManifestTampered
			}
			t.close()
		}
		if r.Kind == opEditFile && (m.State == txCaptured || m.State == txRollingBack || m.State == txCommitted) {
			stagePin, err := e.Policy.pinUser(r.staging(id), r.Kind, true)
			if err != nil {
				return nil, errManifestTampered
			}
			stagePin.close()
		}
		if r.Kind == opEditFile || r.Kind == opQuarantine {
			if r.PayloadRel != fmt.Sprintf("payload/%d", i) || r.PayloadSHA256 != r.Before.SHA256 {
				return nil, errManifestTampered
			}
			saved, err := snapshot(payload)
			if err != nil {
				return nil, errManifestTampered
			}
			if saved != nil {
				if saved.SHA256 != r.PayloadSHA256 || saved.Size != r.Before.Size || saved.Identity.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
					return nil, errManifestTampered
				}
				if r.Kind == opQuarantine && !sameFile(saved, r.Before) {
					return nil, errManifestTampered
				}
			} else if r.Kind == opEditFile && r.OpState != opPending && r.ActualAfter != nil {
				return nil, errManifestTampered
			} else if r.Kind == opQuarantine && r.OpState == opApplied {
				if m.State != txRollingBack || r.Restoring == nil || verifyFile(r.RestorePath, r.Restoring) != nil {
					return nil, errManifestTampered
				}
			}
		} else if r.PayloadRel != "" || r.PayloadSHA256 != "" {
			return nil, errManifestTampered
		}
	}
	return &m, nil
}

func (e *undoEngine) loadAll(volume uint32) ([]*undoManifest, error) {
	return e.scanTransactions(volume, (e.health == StoreHealthReady || e.health == StoreHealthRecovering) && !remoteActive())
}

// A missing lock file requires a read-only preflight. Only its holder may clean staging.
func (e *undoEngine) scanTransactions(volume uint32, locked bool) ([]*undoManifest, error) {
	entries, err := os.ReadDir(e.Policy.UndoRoot)
	if err != nil {
		return nil, err
	}
	if locked {
		for _, d := range entries {
			if id, ok := strings.CutPrefix(d.Name(), ".prune-"); ok && txPattern.MatchString(id) && d.IsDir() {
				if err := e.unstage(e.dir(d.Name())); err != nil {
					return nil, err
				}
				return e.scanTransactions(volume, true)
			}
		}
	}
	e.intents = make(map[string]undoTurnIntent)
	var out []*undoManifest
	for _, entry := range entries {
		if entry.Name() == "undo.lock" {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".drop-") && txPattern.MatchString(strings.TrimPrefix(name, ".drop-")) && entry.IsDir() {
			if locked {
				if err := finishDrop(e.dir(name), strings.TrimPrefix(name, ".drop-")); err != nil {
					return nil, err
				}
			}
			continue
		}
		// Published recycling packages are resumed before accepting new work.
		if id, ok := strings.CutPrefix(entry.Name(), ".init-"); ok && txPattern.MatchString(id) && entry.IsDir() {
			if locked {
				if err := e.prune(entry.Name()); err != nil {
					return nil, err
				}
			}
			continue
		}
		if id, ok := intentID(entry.Name()); ok {
			intent, err := e.readIntent(id)
			if err != nil {
				return nil, err
			}
			e.intents[id] = intent
			continue
		}
		if !txPattern.MatchString(entry.Name()) {
			return nil, errManifestTampered
		}
		m, err := e.load(entry.Name(), volume)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if err := e.validateGroups(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r undoOpRecord) conflictName(n int) string {
	ext := filepath.Ext(r.SrcPath)
	if ext == filepath.Base(r.SrcPath) {
		ext = ""
	}
	return r.namedConflict(n, "восстановлено", ext)
}

func (r undoOpRecord) namedConflict(n int, label, ext string) string {
	if n > 1 {
		label += fmt.Sprintf(" %d", n)
	}
	return strings.TrimSuffix(r.SrcPath, ext) + " (" + label + ")" + ext
}

func (r undoOpRecord) validConflictPath() bool {
	// Older manifests used a separate edit label and treated dotfiles as extensions.
	legacy := "восстановлено"
	if r.Kind == opEditFile {
		legacy = "версия до правки"
	}
	for i := 1; i <= 1000; i++ {
		if r.RestorePath == r.conflictName(i) || r.RestorePath == r.namedConflict(i, legacy, filepath.Ext(r.SrcPath)) {
			return true
		}
	}
	return false
}

func (e *undoEngine) Restore(id string) (restoreResult, error) {
	var result restoreResult
	if err := e.allowMutation(); err != nil {
		return result, err
	}
	if !txPattern.MatchString(id) {
		return result, errManifestTampered
	}
	err := e.withStore(id, func(engine *undoEngine, volume uint32) error {
		all, err := engine.loadAll(volume)
		if err != nil {
			return err
		}
		var m *undoManifest
		for _, tx := range all {
			if tx.TxID == id {
				m = tx
				break
			}
		}
		if m == nil {
			return errManifestTampered
		}
		if _, ok := engine.intents[m.groupID()]; ok {
			return errUndoInProgress
		}
		result, err = engine.rollback(m)
		return err
	})
	if err == errNoUndoStore {
		return result, errManifestTampered
	}
	return result, err
}

func (e *undoEngine) RecoverIncomplete() error { return e.maintain(e.recoverIncomplete) }
func (e *undoEngine) recoverIncomplete() error {
	err := e.eachStore(func(engine *undoEngine, volume uint32) error {
		all, err := engine.loadAll(volume)
		if err != nil {
			return err
		}
		for id := range engine.intents {
			if _, err = engine.restoreGroup(all, id); err != nil {
				return err
			}
		}
		for _, m := range all {
			if m.State == txCommitted || m.State == txRolledBack {
				continue
			}
			if _, err = engine.rollback(m); err != nil {
				return err
			}
		}
		return nil
	})
	if err == errNoUndoStore {
		return nil
	}
	return err
}

func (result *restoreResult) record(r undoOpRecord) {
	switch r.OpState {
	case opReverted:
		if !r.Unapplied {
			result.Restored++
		}
	case opConflict:
		saved := r.RestorePath
		if saved == r.SrcPath {
			saved = ""
		}
		path := r.target()
		if saved != "" {
			path = r.SrcPath
		}
		result.Conflicts = append(result.Conflicts, undoConflict{r.Index, path, saved, "later writer"})
	}
}

func (e *undoEngine) rollback(m *undoManifest) (restoreResult, error) {
	result := restoreResult{TxID: m.TxID}
	if m.State == txRolledBack {
		for i := len(m.Ops) - 1; i >= 0; i-- {
			result.record(m.Ops[i])
		}
		return result, nil
	}
	dir := e.dir(m.TxID)
	pin, err := pinPath(filepath.Join(dir, "payload"), false, false)
	if err != nil {
		return result, errManifestTampered
	}
	defer pin.close()
	if m.State != txRollingBack {
		m.State = txRollingBack
		if err = e.save(m); err != nil {
			return result, err
		}
		if err = e.crash("rolling_back", -1); err != nil {
			return result, err
		}
	}
	for i := len(m.Ops) - 1; i >= 0; i-- {
		r := &m.Ops[i]
		if r.OpState == opReverted || r.OpState == opConflict {
			result.record(*r)
			continue
		}
		conflict, err := e.revert(m, r)
		if err != nil {
			return result, err
		}
		if err = e.crash("after_revert", i); err != nil {
			return result, err
		}
		if conflict {
			r.OpState = opConflict
		} else {
			r.OpState = opReverted
		}
		result.record(*r)
		if err = e.save(m); err != nil {
			return result, err
		}
		if err = e.crash("op_reverted", i); err != nil {
			return result, err
		}
	}
	m.State = txRolledBack
	return result, e.save(m)
}

// Preserve a stale private copy without ever overwriting an unverified file.
func prepareRestoreCopy(source, from string, r *undoOpRecord) (*fileSnapshot, error) {
	saved, err := snapshotForRevert(from)
	if err != nil {
		return nil, err
	}
	if saved != nil {
		if r.Restoring == nil && saved.SHA256 == r.Before.SHA256 && saved.Size == r.Before.Size && saved.Identity.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return saved, nil
		}
		if saved.Identity.Attributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
			return nil, errManifestTampered
		}
		var suffix [8]byte
		if _, err = rand.Read(suffix[:]); err != nil {
			return nil, err
		}
		stale := fmt.Sprintf("%s.stale-%x", from, suffix)
		if err = syscall.MoveFile(u16ptr(from), u16ptr(stale)); err != nil {
			return nil, err
		}
	}
	if err = durableCopy(source, from, r.Before); err != nil {
		return nil, err
	}
	saved, err = snapshot(from)
	if err != nil {
		return nil, err
	}
	if saved == nil || saved.SHA256 != r.Before.SHA256 {
		return nil, errChanged
	}
	return saved, nil
}

func (e *undoEngine) revert(m *undoManifest, r *undoOpRecord) (bool, error) {
	if r.OpState == opPending {
		r.Unapplied = true
		return false, nil
	}
	dir := e.dir(m.TxID)
	for _, path := range []string{r.SrcPath, r.DstPath} {
		if path == "" {
			continue
		}
		pin, err := e.Policy.pinUserOpts(path, r.Kind, true, r.Kind != opCreateFile)
		if err != nil {
			return false, err
		}
		defer pin.close()
	}
	if r.Restoring != nil && verifyFile(r.RestorePath, r.Restoring) == nil {
		return r.RestorePath != r.SrcPath, nil
	}
	if r.Kind == opEditFile && r.RestorePath == r.SrcPath && verifyFile(slot(dir, "replaced_", r.Index), r.ActualAfter) == nil {
		return false, nil
	}
	current, err := snapshotForRevert(r.ActualAfter.CanonicalPath)
	if err != nil {
		return false, err
	}
	matches := sameFile(current, r.ActualAfter)
	if r.OpState == opCaptured && !matches {
		// The syscall may have completed before its applied record was flushed.
		// Only touch an object whose pre-recorded identity proves ownership.
		applied := false
		if r.Kind == opEditFile {
			stage := r.staging(m.TxID)
			if verifyFile(stage, r.ActualAfter) == nil {
				if err = moveExclusive(stage, slot(dir, "new_", r.Index), r.ActualAfter); err != nil {
					return false, err
				}
			}
			backup := slot(dir, "old_", r.Index)
			applied = verifyFile(backup, r.Before) == nil
			if current == nil && applied {
				return false, moveExclusive(backup, r.SrcPath, r.Before)
			}
		}
		if !applied && (current == nil || current.Identity != r.ActualAfter.Identity) {
			// A staged creation/edit or an unmoved source proves no mutation.
			original := slot(dir, "new_", r.Index)
			if r.Kind == opMoveRename || r.Kind == opQuarantine {
				original = r.SrcPath
			}
			r.Unapplied = verifyFile(original, r.ActualAfter) == nil
			return false, nil
		}
	}
	switch r.Kind {
	case opCreateFile:
		if current == nil {
			return false, nil
		}
		if !matches {
			return true, nil
		}
		return false, moveExclusive(r.DstPath, slot(dir, "reverted_", r.Index), current)
	case opCreateDir:
		if current == nil {
			return false, nil
		}
		if current.Identity != r.ActualAfter.Identity {
			return true, nil
		}
		err = syscall.RemoveDirectory(u16ptr(r.DstPath))
		if err == syscall.ERROR_DIR_NOT_EMPTY {
			return true, nil
		}
		return false, err
	case opMoveRename, opQuarantine:
		if !matches {
			return true, nil
		}
	}
	conflict := !matches
	if r.Kind != opEditFile {
		src, err := snapshotForRevert(r.SrcPath)
		if err != nil {
			return false, err
		}
		conflict = src != nil
	}
	from := r.ActualAfter.CanonicalPath
	restoring := r.Before
	if r.Kind == opEditFile || r.Kind == opMoveRename && conflict {
		source := from
		if r.Kind == opEditFile {
			source = slot(dir, "", r.Index)
		}
		from = slot(dir, "restore_", r.Index)
		if r.Restoring != nil && r.Kind == opEditFile && verifyFile(r.staging(m.TxID), r.Restoring) == nil {
			from = r.staging(m.TxID)
			restoring = r.Restoring
		} else if r.Kind == opEditFile && !conflict && verifyFile(slot(dir, "old_", r.Index), r.Before) == nil {
			// ReplaceFile kept the original NTFS object. Restore its identity
			// so earlier operations can still apply the full later-writer guard.
			from = slot(dir, "old_", r.Index)
		} else if r.Restoring != nil && r.Restoring.Identity != r.Before.Identity && verifyFile(from, r.Restoring) == nil {
			restoring = r.Restoring
		} else {
			// Copy into an exclusive private file first. The destination of a
			// conflicted rename belongs to the user and must remain in place.
			restoring, err = prepareRestoreCopy(source, from, r)
			if err != nil {
				return false, err
			}
		}
	}
	for n := 0; n <= 1000; n++ {
		if n == 0 && conflict {
			continue
		}
		dest := r.SrcPath
		if n > 0 {
			dest = r.conflictName(n)
		}
		pin, err := e.Policy.pinUser(dest, r.Kind, true)
		if err != nil {
			return false, err
		}
		occupied := pin.path == dest
		pin.close()
		if occupied && (n > 0 || r.Kind != opEditFile) {
			continue
		}
		plan := *restoring
		plan.CanonicalPath = dest
		r.RestorePath = dest
		r.Restoring = &plan
		if err = e.save(m); err != nil {
			return false, err
		}
		if n == 0 && r.Kind == opEditFile {
			stage := r.staging(m.TxID)
			if from != stage {
				if err = moveExclusive(from, stage, restoring); err != nil {
					return false, err
				}
			}
			return false, replaceChecked(dest, stage, slot(dir, "replaced_", r.Index), slot(dir, "", r.Index), r.ActualAfter, restoring, r.Before)
		}
		// MoveFileEx without REPLACE_EXISTING publishes the whole file with
		// CREATE_NEW semantics, without leaving an empty reservation on crash.
		err = moveExclusive(from, dest, restoring)
		if os.IsExist(err) {
			continue
		}
		return n != 0, err
	}
	return false, os.ErrExist
}

func (e *undoEngine) ListRecent(limit int) ([]undoManifest, error) {
	var out []undoManifest
	err := e.eachStore(func(engine *undoEngine, volume uint32) error {
		all, err := engine.loadAll(volume)
		if err != nil {
			return err
		}
		for _, m := range all {
			if m.State == txCommitted {
				out = append(out, *m)
			}
		}
		return nil
	})
	if err == errNoUndoStore {
		return nil, nil
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, err
}

func (e *undoEngine) PruneRetention() error { return e.maintain(e.pruneRetention) }
func (e *undoEngine) pruneRetention() error {
	err := e.eachStore(func(engine *undoEngine, volume uint32) error { return engine.enforceRetention(volume, 0, true) })
	if err == errNoUndoStore {
		return nil
	}
	return err
}

func packageBytes(dir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, ok := info.Sys().(*syscall.Win32FileAttributeData)
		if !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return errManifestTampered
		}
		if !d.IsDir() {
			size += info.Size()
		}
		return nil
	})
	return size, err
}

// Both unpublished intents and expired transactions live directly under the locked root.
func (e *undoEngine) prune(name string) error {
	if !txPattern.MatchString(strings.TrimPrefix(name, ".init-")) {
		return errManifestTampered
	}
	path := e.dir(name)
	if _, err := packageBytes(path); err != nil {
		return err
	}
	return recyclePackage(path)
}

func (e *undoEngine) retentionDays() int {
	if e == nil || e.RetentionDays == 0 {
		return 30
	}
	return min(365, max(1, e.RetentionDays))
}
func (e *undoEngine) retentionText() string { return T("undo.retention", e.retentionDays()) }

func (e *undoEngine) enforceRetention(volume uint32, reserve int64, scheduled bool) error {
	return e.checkRetention(volume, reserve, scheduled, nil)
}

func (e *undoEngine) checkRetention(volume uint32, reserve int64, scheduled bool, warning *bool) error {
	all, err := e.loadAll(volume)
	if err != nil {
		return err
	}
	if _, ok := e.intents[e.step.TurnID]; ok && reserve > 0 {
		return errUndoInProgress
	}
	type group struct {
		ids             []string
		size            int64
		newest          time.Time
		live, protected bool
	}
	groups := map[string]*group{}
	var ordered []*group
	total := reserve
	var committed, rolled []*group
	for _, m := range all {
		size, err := packageBytes(e.dir(m.TxID))
		if err != nil {
			return err
		}
		// Reserve space for committed files until they return to the payload.
		if m.State == txCommitted {
			for _, r := range m.Ops {
				if r.Kind == opCreateFile {
					size += r.ActualAfter.Size + 4096
				}
			}
		}
		total += size
		id := m.groupID()
		if reserve > 0 && id == e.step.TurnID && m.SessionID != e.step.SessionID {
			return errManifestTampered
		}
		g := groups[id]
		if g == nil {
			_, active := e.intents[id]
			g = &group{newest: m.CreatedAt, protected: active || id == e.step.TurnID && reserve > 0}
			groups[id] = g
			ordered = append(ordered, g)
		}
		g.ids = append(g.ids, m.TxID)
		g.size += size
		g.live = g.live || m.State == txCommitted
		g.protected = g.protected || m.State != txCommitted && m.State != txRolledBack
	}
	for _, g := range ordered {
		if g.live {
			committed = append(committed, g)
		} else {
			rolled = append(rolled, g)
		}
	}
	// Foreground mutations never depend on quota or Shell availability.
	if !scheduled {
		if warning != nil {
			*warning = total >= maxUndoBytes*9/10
		}
		return nil
	}
	cutoff := e.now().AddDate(0, 0, -e.retentionDays())
	var prune []*group
	for _, group := range [][]*group{rolled, committed} {
		for i := len(group) - 1; i >= 0; i-- {
			m := group[i]
			if m.protected {
				continue
			}
			if m.live {
				if i == 0 && m.size <= maxUndoBytes {
					continue
				}
				if total <= maxUndoBytes && (i < 5 || !m.newest.Before(cutoff)) {
					continue
				}
			}
			prune = append(prune, m)
			total -= m.size
		}
	}
	for _, m := range prune {
		if err = e.pruneGroup(m.ids); err != nil {
			return err
		}
	}
	return nil
}
