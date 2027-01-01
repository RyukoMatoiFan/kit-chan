//go:build windows && e2e

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Pass fixture paths as data, never as PowerShell source.
func shellFixture(t *testing.T, path, script string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"), "-NoProfile", "-NonInteractive", "-STA", "-Command",
		`$ErrorActionPreference='Stop'
 $shell=New-Object -ComObject Shell.Application
 $path=$env:KIT_FIXTURE
 $dir=Split-Path -LiteralPath $path
 `+script)
	cmd.Env = append(os.Environ(), "KIT_FIXTURE="+path)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Shell automation: %v %s", err, data)
	}
	return strings.TrimSpace(string(data))
}

func TestNativeRecycle(t *testing.T) {
	root := t.TempDir()
	f, err := os.CreateTemp(root, "kit-*.txt")
	mustOK(t, err)
	path := f.Name()
	// TestMain replaces Shell for ordinary unit tests.
	old := recyclePathFunc
	recyclePathFunc = recycleWindows
	t.Cleanup(func() { recyclePathFunc = old })
	const contents = "recycle fixture"
	_, err = f.WriteString(contents)
	mustOK(t, err)
	mustOK(t, f.Close())
	// Include the pin/release sequence used by retention cleanup.
	mustOK(t, recyclePackage(root))
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("original path still present", err)
	}
	mustOK(t, os.Mkdir(root, 0700))
	shellFixture(t, path, `
 $bin=$shell.NameSpace(10)
 foreach($item in $bin.Items()){
 if($bin.GetDetailsOf($item,1) -eq $dir -and
 [IO.Path]::GetFileNameWithoutExtension($item.Name) -eq [IO.Path]::GetFileNameWithoutExtension($path)){
 if(Test-Path -LiteralPath $path){throw 'destination occupied'}
 $item.InvokeVerb('undelete')
 for($i=0;$i -lt 100;$i++){
 if(Test-Path -LiteralPath $path){exit 0}
 Start-Sleep -Milliseconds 50
 }
 throw 'restore timeout'
 }
 }
 throw 'missing recycle fixture'`)
	got, err := os.ReadFile(path)
	mustOK(t, err)
	if string(got) != contents {
		t.Fatal("restored bytes changed")
	}
}

func TestNativeRestartManager(t *testing.T) {
	path := filepath.Join(t.TempDir(), "locked.txt")
	putFile(t, path, "fixture")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	mustOK(t, err)
	apps, err := CheckLockingApps(path)
	mustOK(t, f.Close())
	mustOK(t, err)
	if len(apps) == 0 || strings.TrimSpace(apps[0]) == "" {
		t.Fatal("missing locker")
	}
	after, err := CheckLockingApps(path)
	mustOK(t, err)
	if len(after) >= len(apps) {
		t.Fatal("locker did not disappear")
	}
}

func TestNativeRecentLink(t *testing.T) {
	p, dir := fixture(t)
	target := filepath.Join(dir, "отчет_декабрь.txt")
	putFile(t, target, "fixture")
	recentDir := t.TempDir()
	lnkPath := filepath.Join(recentDir, "отчет_декабрь.txt.lnk")
	mustOK(t, createShortcutCOM(lnkPath, target, dir, ""))
	got := recentLink(lnkPath)
	if !strings.EqualFold(filepath.Clean(got), filepath.Clean(target)) {
		t.Fatalf("recentLink = %q, want %q", got, target)
	}
	hints := investigateRecent(context.Background(), &undoEngine{Policy: p}, "куда делся отчет", []string{recentDir})
	if len(hints) == 0 || hints[0].Status != "exists" || !strings.EqualFold(filepath.Clean(hints[0].Path), filepath.Clean(target)) {
		t.Fatalf("investigateRecent = %+v, want %q (exists)", hints, target)
	}
}

func TestNativeExplorerSelection(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "отчет_декабрь.txt")
	putFile(t, target, "fixture")
	hwndStr := shellFixture(t, target, `
 $file=[IO.Path]::GetFileName($path)
 $shell.Open($dir)
 $win=$null
 for($i=0;$i -lt 60;$i++){
  foreach($w in @($shell.Windows())){
   try{
    if($w.Document -and $w.Document.Folder -and $w.Document.Folder.Self.Path -ieq $dir){$win=$w;break}
   }catch{}
  }
  if($win){break}
  Start-Sleep -Milliseconds 150
 }
 if(-not $win){throw 'explorer window did not open'}
 $item=$win.Document.Folder.ParseName($file)
 if(-not $item){throw 'ParseName failed'}
 $win.Document.SelectItem($item, 17)
 Start-Sleep -Milliseconds 250
 Write-Output ([int64]$win.HWND)`)
	t.Cleanup(func() {
		cmd := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe"),
			"-NoProfile", "-NonInteractive", "-STA", "-Command",
			`$shell=New-Object -ComObject Shell.Application; foreach($w in @($shell.Windows())){try{if($w.Document.Folder.Self.Path -ieq $env:KIT_CLOSE_DIR){$w.Quit()}}catch{}}`)
		cmd.Env = append(os.Environ(), "KIT_CLOSE_DIR="+dir)
		_, _ = cmd.CombinedOutput()
	})
	hwndVal, err := strconv.ParseUint(hwndStr, 10, 64)
	if err != nil || hwndVal == 0 {
		t.Fatalf("invalid Explorer HWND: %q (%v)", hwndStr, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got := explorerSelection(ctx, uintptr(hwndVal))
	if !strings.EqualFold(filepath.Clean(got.Folder), filepath.Clean(dir)) {
		t.Fatalf("explorerSelection Folder = %q, want %q", got.Folder, dir)
	}
	found := false
	for _, s := range got.Selected {
		if strings.EqualFold(filepath.Clean(s), filepath.Clean(target)) {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("explorerSelection Selected = %v, want %q", got.Selected, target)
	}
}
