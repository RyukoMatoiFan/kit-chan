//go:build windows && e2e

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func settingsFrame(h uintptr) bool {
	if !isWindowVisible(h) || windowClassName(h) != "ApplicationFrameWindow" {
		return false
	}
	if child := windowAnchor(h).ContentHWND; child != 0 {
		h = child
	}
	return strings.EqualFold(filepath.Base(windowProcessName(h)), "SystemSettings.exe")
}

func coachCheckpoint(t *testing.T, c *chatWindow, name string, frame uintptr) {
	t.Helper()
	pumpUntilTimeout(t, 30*time.Second, func() bool {
		s := c.coach
		if s == nil {
			t.Fatal("session ended without guidance")
		}
		if s.fallbackKey == "coach.open_failed" {
			t.Fatal("coach.open_failed")
		}
		if !s.presented || s.Info.Hint == "" || !isWindowVisible(c.playBar.hwnd) {
			return false
		}
		switch s.State {
		case CoachWaitingForResult:
			if !isWindowVisible(s.frame.hwnd.Load()) || s.Info.TargetRect.w() <= 0 || s.Info.TargetRect.h() <= 0 {
				t.Fatal("missing highlight")
			}
			t.Log("CoachShowing rendered", s.Info.TargetRect)
		case CoachTextFallback, CoachAmbiguous, CoachTargetLost, CoachBlocked:
			if s.frame.hwnd.Load() != 0 {
				t.Fatal("stale highlight")
			}
			reason := map[CoachState]string{CoachTargetLost: "target lost", CoachTextFallback: "text fallback", CoachAmbiguous: "ambiguous", CoachBlocked: "blocked"}[s.State]
			t.Logf("%s: %s %s", name, reason, s.fallbackKey)
		default:
			return false
		}
		if frame == 0 || s.Anchor.FrameHWND != frame || activeHWND() != frame {
			t.Fatal("missing or inactive Coach anchor")
		}
		return true
	})
	dir := os.Getenv("KITCHAN_SHOTDIR")
	if dir == "" {
		dir = t.TempDir()
	}
	mustOK(t, os.MkdirAll(dir, 0700))
	// PrintWindow returns a blank image for layered windows. Opt only
	// our test bar into screen capture while recording its bounds.
	h := c.playBar.hwnd
	if !nativeOverlayHooks.SetDisplayAffinity(h, 0) {
		t.Fatal("bar capture")
	}
	defer nativeOverlayHooks.SetDisplayAffinity(h, 0x11)
	testRenderBubble(t, h, filepath.Join(dir, name+".png"))
}

func requireCoachForeground(t *testing.T, c *chatWindow, frame uintptr, name string) {
	t.Helper()
	if frame == 0 || !isWindowVisible(frame) {
		t.Fatal("missing target", name)
	}
	procSetForegroundWindow.Call(frame)
	until := time.Now().Add(time.Second)
	pumpUntilTimeout(t, 3*time.Second, func() bool { return activeHWND() == frame || time.Now().After(until) })
	if c.coach == nil || c.coach.fallbackKey == "coach.open_failed" {
		t.Fatal("coach failed to open", name)
	}
	if activeHWND() != frame {
		if !isWindowVisible(frame) {
			t.Fatal("target disappeared", name)
		}
		t.Skipf("non-interactive foreground lock: activeHWND != %s frame; cannot verify live CoachShowing", name)
	}
}
func TestNativeSettingsCoach(t *testing.T) {
	c := hiddenChat(t)
	for _, h := range enumOpenWindows() {
		if settingsFrame(h) {
			t.Fatal("Settings already open; refusing to navigate it")
		}
	}
	var frame uintptr
	var pid uint32
	t.Cleanup(func() {
		c.closePlayBar()
		if frame == 0 {
			for _, h := range enumOpenWindows() {
				if settingsFrame(h) {
					frame, pid = h, windowPID(h)
					break
				}
			}
		}
		if frame != 0 && windowPID(frame) == pid && settingsFrame(frame) {
			postMsg(frame, wmClose, 0, 0)
			testPumpUntil(t, func() bool { return !settingsFrame(frame) })
		}
	})
	for _, id := range []string{"larger_text", "no_sound"} {
		c.startPlay(id)

		pumpUntilTimeout(t, 15*time.Second, func() bool {
			if c.coach == nil {
				t.Fatal("coach closed")
			}
			if !c.coach.opened {
				return false
			}
			for _, h := range enumOpenWindows() {
				if settingsFrame(h) {
					frame, pid = h, windowPID(h)
					return true
				}
			}
			return false
		})
		requireCoachForeground(t, c, frame, "Settings")
		coachCheckpoint(t, c, id, frame)
	}
}

func TestNativeExplorerCoach(t *testing.T) {
	c := hiddenChat(t)
	e, d, _ := newLedger(t)
	dir := filepath.Join(d, "Новая папка", "Downloads")
	mustOK(t, os.MkdirAll(dir, 0700))
	path := filepath.Join(dir, "Мой отчёт.txt")
	putFile(t, path, "fixture")
	e.Policy.KnownFolders = []string{dir}
	c.runner = newFSAgentRunner(newAPIClient(), e)
	if resolveUserPath(c.localPolicy(), "Downloads") != dir {
		t.Fatal("unexpected binding")
	}
	t.Cleanup(func() {
		c.closePlayBar()
		shellFixture(t, path, `
 for($i=0;$i -lt 50;$i++){
 $found=$false
 foreach($w in @($shell.Windows())){
 try{
 if($w.Document -and $w.Document.Folder -and $w.Document.Folder.Self.Path -ieq $dir){
 $found=$true
 if($i -eq 0){$w.Quit()}
 }
 }catch{}
 }
 if(!$found){exit 0}
 Start-Sleep -Milliseconds 100
 }
 throw 'fixture window remained open'`)
	})
	c.play = newPlaybook("low_disk")
	c.play.transition(coachDone)
	c.beginCoach(&highlightOverlay{owner: c.hwnd})
	pumpUntilTimeout(t, 15*time.Second, func() bool {
		if c.coach == nil || c.coach.fallbackKey == "coach.open_failed" {
			t.Fatal("Explorer open failed")
		}
		return c.coach.opened
	})
	// Wait for the Explorer window launched by beginCoach to finish registering before selecting the file.
	shellFixture(t, path, `
 for($i=0;$i -lt 80;$i++){
 foreach($w in @($shell.Windows())){
 try{
 if($w.Document -and $w.Document.Folder -and $w.Document.Folder.Self.Path -ieq $dir){exit 0}
 }catch{}
 }
 Start-Sleep -Milliseconds 100
 }
 throw 'explorer window did not open'`)
	mustOK(t, revealFileInExplorer(path))
	raw := shellFixture(t, path, `
 $file=[IO.Path]::GetFileName($path)
 for($i=0;$i -lt 60;$i++){
 foreach($w in @($shell.Windows())){
 try{
 if($w.Document -and $w.Document.Folder -and $w.Document.Folder.Self.Path -ieq $dir){
 $sel=$w.Document.SelectedItems()
 if($sel.Count -eq 1 -and $sel.Item(0).Path -ieq $path){Write-Output ([int64]$w.HWND);exit 0}
 if($i -ge 15){
 $item=$w.Document.Folder.ParseName($file)
 if($item){$w.Document.SelectItem($item, 17)}
 }
 }
 }catch{}
 }
 Start-Sleep -Milliseconds 100
 }
 throw 'fixture not selected'`)

	value, err := strconv.ParseUint(raw, 10, 64)
	mustOK(t, err)
	frame := uintptr(value)
	if windowClassName(frame) != "CabinetWClass" {
		t.Fatal("wrong Explorer frame")
	}
	requireCoachForeground(t, c, frame, "Explorer")
	coachCheckpoint(t, c, "explorer", frame)
}
