//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

var crashSignal = errors.New("simulated crash")
var testNow = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func newLedger(t *testing.T) (*undoEngine, string, []undoOpSpec) {
	p, d := fixture(t)
	f := func(n string) string { return filepath.Join(d, n) }
	for _, n := range []string{"q.txt", "e.txt", "m.txt"} {
		putFile(t, f(n), "original:"+n+"\r\n")
	}
	return &undoEngine{Policy: p, RetentionDays: 30, Hooks: undoEngineHooks{Clock: func() time.Time { return testNow }}}, d, []undoOpSpec{
		{Kind: opQuarantine, SrcPath: f("q.txt")},
		{Kind: opEditFile, SrcPath: f("e.txt"), NewContent: []byte("edited\r\n"), PreserveNL: true},
		{Kind: opMoveRename, SrcPath: f("m.txt"), DstPath: f("moved.txt")},
		{Kind: opCreateFile, DstPath: f("new.txt"), NewContent: []byte("created")},
		{Kind: opCreateDir, DstPath: f("folder")},
	}
}

func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	for attempt := 0; ; attempt++ {
		out, err := readTree(root)
		var pe *os.PathError
		// A temporary entry can disappear between WalkDir and ReadFile.
		// Re-enumerate the entire tree. Never filter entries or retry mismatches.
		if attempt < 3 && errors.As(err, &pe) && filepath.Ext(pe.Path) == ".tmp" &&
			(os.IsNotExist(err) || errors.Is(err, syscall.Errno(32))) {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		mustOK(t, err)
		return out
	}
}

func readTree(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[rel] = "dir"
			return nil
		}
		b, err := os.ReadFile(path)
		out[rel] = "file:" + string(b)
		return err
	})
	return out, err
}

func assertTree(t *testing.T, root string, want map[string]string) {
	t.Helper()
	got := tree(t, root)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tree differs: got %v want %v", got, want)
	}
}

func commitOps(t *testing.T, e *undoEngine, ops []undoOpSpec) string {
	t.Helper()
	m, err := e.ExecuteBatch(ops)
	mustOK(t, err)
	if m == nil || m.State != txCommitted || !regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$`).MatchString(m.TxID) {
		t.Fatal("missing committed transaction")
	}
	return m.TxID
}

func manifestPath(e *undoEngine, id string) string {
	return filepath.Join(e.Policy.UndoRoot, id, "manifest.json")
}

func readManifest(t *testing.T, path string) undoManifest {
	t.Helper()
	b, err := os.ReadFile(path)
	mustOK(t, err)
	var m undoManifest
	mustOK(t, json.Unmarshal(b, &m))
	return m
}

func interrupted(t *testing.T, e *undoEngine, ops []undoOpSpec, stage string, idx int) {
	t.Helper()
	e.Hooks.CrashAfter = func(s string, i int) error {
		if s == stage && (idx < 0 || idx == i) {
			return crashSignal
		}
		return nil
	}
	var err error
	if stage == "rolling_back" {
		_, err = e.Restore(commitOps(t, e, ops))
	} else {
		_, err = e.ExecuteBatch(ops)
	}
	wantError(t, err, crashSignal)
}

func TestUndoCrash(t *testing.T) {
	for _, stage := range []string{"intent", "captured", "op_applied", "before_commit", "rolling_back"} {
		indices := []int{-1}
		if stage == "op_applied" {
			indices = []int{0, 1, 2, 3, 4}
		}
		for _, i := range indices {
			t.Run(fmt.Sprintf("%s/%d", stage, i), func(t *testing.T) {
				e, d, ops := newLedger(t)
				before := tree(t, d)
				interrupted(t, e, ops, stage, i)
				files, err := filepath.Glob(filepath.Join(e.Policy.UndoRoot, "*", "manifest.json"))
				mustOK(t, err)
				if len(files) != 1 {
					t.Fatal("missing durable WAL")
				}
				m := readManifest(t, files[0])
				want := txCaptured
				if stage == "intent" || stage == "rolling_back" {
					want = txState(stage)
				}
				if m.State != want || len(m.Ops) != len(ops) {
					t.Fatal("wrong WAL phase")
				}
				if i >= 0 && m.Ops[i].OpState != opApplied {
					t.Fatal("applied op not durable")
				}
				if stage == "before_commit" || i == 4 {
					assertApplied(t, d)
				}
				fresh := &undoEngine{Policy: e.Policy, RetentionDays: 30}
				for n := 0; n < 2; n++ {
					mustOK(t, fresh.RecoverIncomplete())
					assertTree(t, d, before)
				}
				if stage == "before_commit" || stage == "rolling_back" || i >= 3 {
					reverted, err := os.ReadFile(filepath.Join(filepath.Dir(files[0]), "payload", "reverted_3"))
					mustOK(t, err)
					if string(reverted) != "created" {
						t.Fatal("created file was not preserved on rollback")
					}
				}
			})
		}
	}
}

func assertApplied(t *testing.T, d string) {
	t.Helper()
	assertTree(t, d, map[string]string{".": "dir", "folder": "dir", "new.txt": "file:created", "moved.txt": "file:original:m.txt\r\n", "e.txt": "file:edited\r\n"})
}

func TestUndoLaterWriter(t *testing.T) {
	for _, mode := range []string{"restore", "recover"} {
		for _, which := range []string{"quarantine", "edit", "edit_missing", "move", "move_changed", "move_missing", "create", "directory"} {
			t.Run(mode+"/"+which, func(t *testing.T) {
				e, d, ops := newLedger(t)
				var id string
				if mode == "restore" {
					id = commitOps(t, e, ops)
				} else {
					interrupted(t, e, ops, "before_commit", -1)
					paths, err := filepath.Glob(filepath.Join(e.Policy.UndoRoot, "*", "manifest.json"))
					mustOK(t, err)
					if len(paths) != 1 {
						t.Fatal("WAL missing")
					}
					id = filepath.Base(filepath.Dir(paths[0]))
				}
				assertApplied(t, d)
				idx := map[string]int{"quarantine": 0, "edit": 1, "edit_missing": 1, "move": 2, "move_changed": 2, "move_missing": 2, "create": 3, "directory": 4}[which]
				op := ops[idx]
				target := op.SrcPath
				if target == "" || strings.HasPrefix(which, "move_") {
					target = op.DstPath
				}
				if which == "directory" {
					target = filepath.Join(target, "personal.bin")
				}
				if strings.HasSuffix(which, "_missing") {
					mustOK(t, os.Rename(target, target+".away"))
				} else {
					putFile(t, target, "user\x00bytes")
				}
				copyNeeded := which == "quarantine" || strings.HasPrefix(which, "edit") || which == "move"
				if copyNeeded {
					label := "восстановлено"
					for _, suffix := range []string{"", " 2"} {
						putFile(t, strings.TrimSuffix(op.SrcPath, ".txt")+" ("+label+suffix+").txt", "occupied"+suffix)
					}
				}
				expected := tree(t, d)
				// Other operations have no conflicts and must revert.
				for i, other := range ops {
					if i != idx {
						if other.DstPath != "" {
							delete(expected, filepath.Base(other.DstPath))
						}
						if other.SrcPath != "" {
							n := filepath.Base(other.SrcPath)
							expected[n] = "file:original:" + n + "\r\n"
						}
					}
				}
				fresh := &undoEngine{Policy: e.Policy, RetentionDays: 30}
				var saved string
				if mode == "restore" {
					r, err := fresh.Restore(id)
					mustOK(t, err)
					if len(r.Conflicts) != 1 || r.Conflicts[0].OpIndex != idx {
						t.Fatal("wrong conflict")
					}
					saved = r.Conflicts[0].SavedAs
				} else {
					mustOK(t, fresh.RecoverIncomplete())
				}
				m := readManifest(t, manifestPath(e, id))
				if m.State != txRolledBack || len(m.Ops) != 5 || m.Ops[idx].OpState != opConflict {
					t.Fatal("conflict not durable")
				}
				if copyNeeded {
					found := 0
					for n, v := range tree(t, d) {
						if _, known := expected[n]; known {
							continue
						}
						stem := strings.TrimSuffix(filepath.Base(op.SrcPath), ".txt")
						if n != stem+" (восстановлено 3).txt" || v != "file:original:"+stem+".txt\r\n" {
							t.Fatal("invalid conflict copy", n)
						}
						if mode == "restore" && saved != filepath.Join(d, n) {
							t.Fatal("wrong SavedAs")
						}
						expected[n] = v
						found++
					}
					if found != 1 {
						t.Fatal("missing unique conflict copy")
					}
				}
				assertTree(t, d, expected)
				mustOK(t, fresh.RecoverIncomplete())
				assertTree(t, d, expected)
			})
		}
	}
}

// Build a committed fixture independently of ExecuteBatch. A valid trailing
// move exposes implementations that start rollback before validating op 0.
func fixtureSnapshot(t *testing.T, path string) *fileSnapshot {
	t.Helper()
	f, err := os.Open(path)
	mustOK(t, err)
	defer f.Close()
	var info syscall.ByHandleFileInformation
	mustOK(t, syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info))
	stat, err := f.Stat()
	mustOK(t, err)
	data, err := os.ReadFile(path)
	mustOK(t, err)
	return &fileSnapshot{
		CanonicalPath: path, Size: stat.Size(), ModTimeUnixNs: stat.ModTime().UnixNano(),
		SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
		Identity: fileIdentity{
			VolumeSerial: info.VolumeSerialNumber, FileIndexHi: info.FileIndexHigh,
			FileIndexLo: info.FileIndexLow, NumLinks: info.NumberOfLinks, Attributes: info.FileAttributes,
		},
	}
}

func seedCommitted(t *testing.T, e *undoEngine, d string, now time.Time) string {
	t.Helper()
	id := now.UTC().Format("20060102T150405Z") + "-1234abcd"
	path := manifestPath(e, id)
	putFile(t, filepath.Join(e.Policy.UndoRoot, "undo.lock"), "")
	src := filepath.Join(d, "e.txt")
	old := fixtureSnapshot(t, src)
	payload := filepath.Join(filepath.Dir(path), "payload", "0")
	mustOK(t, os.MkdirAll(filepath.Dir(payload), 0700))
	mustOK(t, os.Rename(src, payload))
	putFile(t, src, "edited")
	from, to := filepath.Join(d, "m.txt"), filepath.Join(d, "moved.txt")
	moved := fixtureSnapshot(t, from)
	mustOK(t, os.Rename(from, to))
	m := undoManifest{SchemaVersion: 1, TxID: id, CreatedAt: now, State: txCommitted, Summary: "fixture", Ops: []undoOpRecord{
		{Index: 0, Kind: opEditFile, SrcPath: src, PayloadRel: "payload/0", PayloadSHA256: old.SHA256, Before: old, ActualAfter: fixtureSnapshot(t, src), OpState: opApplied},
		{Index: 1, Kind: opMoveRename, SrcPath: from, DstPath: to, Before: moved, ActualAfter: fixtureSnapshot(t, to), OpState: opApplied},
	}}
	b, err := json.Marshal(m)
	mustOK(t, err)
	putFile(t, path, string(b))
	return id
}

func TestUndoCLITamper(t *testing.T) {
	for _, cmd := range []string{"--list-undo", "--restore"} {
		for _, change := range []string{"id", "schema", "system", "outside", "destination", "relative", "digest", "before", "bytes", "valid"} {
			t.Run(cmd+"/"+change, func(t *testing.T) {
				e, d, _ := newLedger(t)
				before := tree(t, d)
				id := seedCommitted(t, e, d, testNow)
				path := manifestPath(e, id)
				m := readManifest(t, path)
				if len(m.Ops) != 2 || m.Ops[0].Before == nil || m.Ops[0].PayloadRel != "payload/0" {
					t.Fatal("incomplete manifest")
				}
				op := &m.Ops[0]
				outside := filepath.Join(d+"-outside", "file")
				putFile(t, outside, "untouched")
				switch change {
				case "id":
					m.TxID = "../bad"
				case "schema":
					m.SchemaVersion++
				case "system":
					op.SrcPath = `C:` + `\Windows\invalid-fixture.txt`
				case "outside":
					op.SrcPath = outside
				case "destination":
					m.Ops[1].DstPath = outside
				case "relative":
					op.PayloadRel = "payload/../payload/0"
				case "digest":
					op.PayloadSHA256 = strings.Repeat("0", 64)
				case "before":
					op.Before.SHA256 = strings.Repeat("0", 64)
				case "bytes":
					putFile(t, filepath.Join(filepath.Dir(path), "payload", "0"), "changed")
				}
				if change != "valid" && change != "bytes" {
					b, err := json.Marshal(m)
					mustOK(t, err)
					putFile(t, path, string(b))
				}
				args := []string{cmd}
				if cmd == "--restore" {
					args = append(args, id)
				}
				root := filepath.Dir(d)
				snapshot := tree(t, root)
				err := runUndoCLI(e, args)
				if change == "valid" {
					mustOK(t, err)
					if cmd == "--restore" {
						assertTree(t, d, before)
						return
					}
				} else {
					wantError(t, err, errManifestTampered)
				}
				assertTree(t, root, snapshot)
			})
		}
	}
	for _, id := range []string{"../bad", "20260101T000000Z-ABCDEF01", "20260101T000000Z-abcdef01x"} {
		t.Run("invalid_argument", func(t *testing.T) {
			e, d, _ := newLedger(t)
			root := filepath.Dir(d)
			before := tree(t, root)
			wantError(t, runUndoCLI(e, []string{"--restore", id}), errManifestTampered)
			assertTree(t, root, before)
		})
	}
}

func TestUndoRetention(t *testing.T) {
	t.Run("ceiling", func(t *testing.T) {
		if maxUndoBytes != 2<<30 {
			t.Fatal("expected 2 GiB")
		}
	})
	for _, stage := range []string{"intent", "captured", "rolling_back"} {
		t.Run(stage, func(t *testing.T) {
			e, _, ops := newLedger(t)
			interrupted(t, e, ops, stage, -1)
			e.Hooks = undoEngineHooks{Clock: func() time.Time { return testNow.AddDate(1, 0, 0) }}
			before := tree(t, e.Policy.UndoRoot)
			mustOK(t, e.PruneRetention())
			assertTree(t, e.Policy.UndoRoot, before)
		})
	}
	for _, mode := range []string{"age", "young", "size"} {
		t.Run(mode, func(t *testing.T) {
			e, d, _ := newLedger(t)
			e.RetentionDays = 7
			var ids []string
			count := 6
			if mode == "size" {
				count = 2
			}
			for i := 0; i < count; i++ {
				now := testNow.Add(time.Duration(i) * time.Hour)
				dir := filepath.Join(d, fmt.Sprint(i))
				putFile(t, filepath.Join(dir, "e.txt"), "old")
				putFile(t, filepath.Join(dir, "m.txt"), "move")
				ids = append(ids, seedCommitted(t, e, dir, now))
			}
			days := 6
			if mode == "age" {
				days = 8
			}
			e.Hooks.Clock = func() time.Time { return testNow.AddDate(0, 0, days) }
			if mode == "size" {
				// Sparse logical bytes exercise the real ceiling without writing gigabytes.
				for _, id := range ids[:2] {
					path := filepath.Join(e.Policy.UndoRoot, id, "payload", "padding")
					putFile(t, path, "")
					f, err := os.OpenFile(path, os.O_WRONLY, 0)
					mustOK(t, err)
					var n uint32
					err = syscall.DeviceIoControl(syscall.Handle(f.Fd()), 0x900c4, nil, 0, nil, 0, &n, nil)
					if err == nil {
						err = f.Truncate(1<<30 + 1024)
					}
					mustOK(t, f.Close())
					mustOK(t, err)
				}
			}
			mustOK(t, e.PruneRetention())
			for i, id := range ids {
				_, err := os.Stat(manifestPath(e, id))
				if i == 0 && mode != "young" {
					if !os.IsNotExist(err) {
						t.Fatal("oldest not evicted")
					}
				} else {
					mustOK(t, err)
				}
			}
		})
	}
}

func TestUndoLock(t *testing.T) {
	e, d, ops := newLedger(t)
	before := tree(t, d)
	f, err := os.OpenFile(filepath.Join(e.Policy.UndoRoot, "undo.lock"), os.O_CREATE|os.O_RDWR, 0600)
	mustOK(t, err)
	defer f.Close()
	var ov syscall.Overlapped
	ok, _, err := syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx").Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&ov)))
	if ok == 0 {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := e.ExecuteBatch(ops); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("returned under exclusive lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	assertTree(t, d, before)
	mustOK(t, f.Close())
	select {
	case err := <-done:
		mustOK(t, err)
	case <-time.After(6 * time.Second):
		t.Fatal("did not resume after unlock")
	}
	assertApplied(t, d)
}
