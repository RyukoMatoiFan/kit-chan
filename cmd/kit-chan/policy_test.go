//go:build windows

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantError(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func putFile(t *testing.T, path, data string) {
	t.Helper()
	mustOK(t, os.MkdirAll(filepath.Dir(path), 0700))
	mustOK(t, os.WriteFile(path, []byte(data), 0600))
}

func fixture(t *testing.T) (policyOptions, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "work")
	undo := filepath.Join(root, "undo")
	for _, d := range []string{dir, undo, dir + "-outside"} {
		mustOK(t, os.Mkdir(d, 0700))
	}
	return policyOptions{KnownFolders: []string{dir}, UndoRoot: undo, DisableRegistrySyncScan: true}, dir
}

func TestPolicyAllowlist(t *testing.T) {
	p, d := fixture(t)
	extra := d + "-outside"
	p.AllowedFolders = []string{extra}
	for _, root := range []string{d, extra} {
		file := filepath.Join(root, "report.txt")
		putFile(t, file, "ok")
		for _, op := range []undoOpSpec{{Kind: opRead, SrcPath: file}, {Kind: opEditFile, SrcPath: file}, {Kind: opQuarantine, SrcPath: file}, {Kind: opMoveRename, SrcPath: file, DstPath: file + ".new.txt"}, {Kind: opCreateFile, DstPath: file + ".new"}, {Kind: opCreateDir, DstPath: filepath.Join(root, "new", "nested")}} {
			t.Run(filepath.Base(root)+"/"+string(op.Kind), func(t *testing.T) { mustOK(t, checkPathPolicy(p, op)) })
		}
	}
	p.AllowedFolders = nil
	t.Run("sibling", func(t *testing.T) {
		wantError(t, checkPathPolicy(p, undoOpSpec{Kind: opRead, SrcPath: filepath.Join(extra, "report.txt")}), errPolicyDenied)
	})
}

func TestPolicyDenylist(t *testing.T) {
	p, d := fixture(t)
	for _, key := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)", "ProgramData", "AppData", "LocalAppData"} {
		t.Run(key, func(t *testing.T) {
			root := os.Getenv(key)
			if root == "" {
				t.Fatal("missing system folder")
			}
			p.AllowedFolders = []string{root}
			wantError(t, checkPathPolicy(p, undoOpSpec{Kind: opCreateFile, DstPath: filepath.Join(root, "example.txt")}), errPolicyDenied)
		})
	}
	for _, name := range []string{".ssh/a", ".aws/a", ".gnupg/a", "Chrome/User Data/a", "Edge/User Data/a", "Firefox/Profiles/a", "Yandex/User Data/a", "Brave/User Data/a", "Opera/Profile/a", ".env", ".env.local", "cert.PEM", "a.key", "a.pfx", "a.p12", "a.kdbx", "mySeed.txt", "passwords.csv", "Recovery.txt", "id_rsa.pub", "id_ed25519.pub"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(d, name)
			putFile(t, file, "fixture")
			p.AllowedFolders = []string{filepath.Dir(file)}
			wantError(t, checkPathPolicy(p, undoOpSpec{Kind: opRead, SrcPath: file}), errPolicyDenied)
		})
	}
}

func TestPolicyAmbiguousPaths(t *testing.T) {
	p, d := fixture(t)
	paths := []string{`\\server\share\x`, `\\?\` + d + `\x`, `\\.\` + d + `\x`}
	names := []string{"a.txt:stream", "CON", "prn.txt", "aUx", "nul.txt", "x.", "x ", `bad.\x`, `..\work\x`, `LONGFO~1\x`}
	for i := 1; i <= 9; i++ {
		names = append(names, fmt.Sprintf("COM%d.txt", i), fmt.Sprintf("LPT%d", i))
	}
	mustOK(t, os.Mkdir(filepath.Join(d, "Long Folder Name"), 0700))
	for _, name := range names {
		paths = append(paths, d+`\`+name)
	}
	for i, path := range paths {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			wantError(t, checkPathPolicy(p, undoOpSpec{Kind: opCreateFile, DstPath: path}), errPolicyDenied)
		})
	}
}

// NTFS mount-point reparse data, with a substitute name and an empty print name.
func makeJunction(t *testing.T, path, target string) {
	mustOK(t, os.Mkdir(path, 0700))
	ptr, err := syscall.UTF16PtrFromString(path)
	mustOK(t, err)
	h, err := syscall.CreateFile(ptr, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	mustOK(t, err)
	defer syscall.CloseHandle(h)
	name, err := syscall.UTF16FromString(`\??\` + target)
	mustOK(t, err)
	buf := make([]byte, 16+2*len(name)+2)
	le := binary.LittleEndian
	le.PutUint32(buf, 0xa0000003)
	le.PutUint16(buf[4:], uint16(len(buf)-8))
	le.PutUint16(buf[10:], uint16(2*len(name)-2))
	le.PutUint16(buf[12:], uint16(2*len(name)))
	for i, c := range name {
		le.PutUint16(buf[16+i*2:], c)
	}
	var n uint32
	mustOK(t, syscall.DeviceIoControl(h, 0x900a4, &buf[0], uint32(len(buf)), nil, 0, &n, nil))
}

func TestPolicyLinks(t *testing.T) {
	p, d := fixture(t)
	src := filepath.Join(d, "file")
	putFile(t, src, "data")
	mustOK(t, os.Link(src, src+"2"))
	f, err := os.Open(src)
	mustOK(t, err)
	var info syscall.ByHandleFileInformation
	mustOK(t, syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &info))
	mustOK(t, f.Close())
	if info.NumberOfLinks != 2 {
		t.Fatal(info.NumberOfLinks)
	}
	t.Run("hard", func(t *testing.T) {
		wantError(t, checkPathPolicy(p, undoOpSpec{Kind: opEditFile, SrcPath: src}), errHardLinkBlocked)
	})
	link := filepath.Join(d, "link")
	makeJunction(t, link, d+"-outside")
	putFile(t, filepath.Join(d+"-outside", "file"), "outside")
	for _, op := range []undoOpSpec{{Kind: opRead, SrcPath: filepath.Join(link, "file")}, {Kind: opCreateFile, DstPath: filepath.Join(link, "new")}} {
		t.Run(string(op.Kind), func(t *testing.T) { wantError(t, checkPathPolicy(p, op), errReparseBlocked) })
	}
}

func TestPolicySync(t *testing.T) {
	p, d := fixture(t)
	cloud := filepath.Join(d, "cloud")
	p.SyncRoots = []string{cloud}
	a, b := filepath.Join(cloud, "a"), filepath.Join(d, "b")
	putFile(t, a, "a")
	putFile(t, b, "b")
	for _, tc := range []struct {
		op   undoOpSpec
		want error
	}{
		{undoOpSpec{Kind: opQuarantine, SrcPath: a}, errSyncRootBlocked},
		{undoOpSpec{Kind: opEditFile, SrcPath: a}, errSyncRootBlocked},
		{undoOpSpec{Kind: opMoveRename, SrcPath: a, DstPath: b + "2"}, errSyncRootBlocked},
		{undoOpSpec{Kind: opMoveRename, SrcPath: b, DstPath: a + "2"}, errSyncRootBlocked},
		{undoOpSpec{Kind: opRead, SrcPath: a}, nil}, {undoOpSpec{Kind: opCreateFile, DstPath: a + "2"}, errSyncRootBlocked},
	} {
		t.Run(string(tc.op.Kind), func(t *testing.T) { wantError(t, checkPathPolicy(p, tc.op), tc.want) })
	}
}

func TestPolicyVolumes(t *testing.T) {
	for _, c := range []struct {
		a, b, u uint32
		fs      string
		want    error
	}{{1, 1, 1, "NTFS", nil}, {2, 1, 1, "NTFS", errCrossVolume}, {1, 2, 1, "NTFS", errCrossVolume}, {1, 1, 2, "NTFS", errCrossVolume}, {1, 1, 1, "exFAT", errCrossVolume}} {
		t.Run(fmt.Sprint(c.a, c.b, c.u, c.fs), func(t *testing.T) { wantError(t, validateVolumes(c.a, c.b, c.u, c.fs), c.want) })
	}
}
