//go:build windows

package main

import (
	"runtime"
	"testing"
)

func TestHeaderDragHitArea(t *testing.T) {
	c := &chatWindow{dpi: 96, mascot: &mascot{}}
	if !c.isHeaderDragPoint(12, 0) || !c.isHeaderDragPoint(120, hHeadBar-1) {
		t.Fatal("expected points inside 44 DIP header to be draggable")
	}
	if c.isHeaderDragPoint(120, hHeadBar) || c.isHeaderDragPoint(120, hHeadBar+20) {
		t.Fatal("expected points below header not to start header drag")
	}
	if c.isHeaderDragPoint(-1, 10) || c.isHeaderDragPoint(10, -1) {
		t.Fatal("expected negative coordinates not to start header drag")
	}

	c.dpi = 144 // 150% DPI -> 66 px header
	if !c.isHeaderDragPoint(20, 65) || c.isHeaderDragPoint(20, 66) {
		t.Fatal("expected header drag height to scale with DPI")
	}

	c.mascot = nil
	if c.isHeaderDragPoint(20, 10) {
		t.Fatal("expected nil mascot to disable header drag")
	}
}

func TestHeaderDragMovesMascotAndPersistsPosition(t *testing.T) {
	var savedX, savedY int32
	var saveCount int
	m := &mascot{
		x:         400,
		y:         300,
		coachAway: true,
		onPositionChanged: func(x, y int32) {
			savedX, savedY = x, y
			saveCount++
		},
	}
	c := &chatWindow{dpi: 96, mascot: m}

	if !c.startHeaderDrag(point{X: 250, Y: 100}) {
		t.Fatal("startHeaderDrag failed")
	}
	if !c.headerDragging || !m.dragging || m.didDrag {
		t.Fatalf("unexpected initial drag state: headerDragging=%v dragging=%v didDrag=%v", c.headerDragging, m.dragging, m.didDrag)
	}

	// Movement below drag threshold must not move Kit-chan or save position.
	if c.moveHeaderDrag(point{X: 251, Y: 101}) {
		t.Fatal("expected 1px jitter not to trigger drag")
	}
	if m.x != 400 || m.y != 300 {
		t.Fatalf("mascot moved on jitter: (%d, %d)", m.x, m.y)
	}

	// Movement past threshold moves mascot smoothly by delta.
	if !c.moveHeaderDrag(point{X: 330, Y: 160}) {
		t.Fatal("expected large movement to trigger drag")
	}
	if m.x != 480 || m.y != 360 {
		t.Fatalf("unexpected mascot position: got (%d, %d), want (480, 360)", m.x, m.y)
	}

	if !c.endHeaderDrag() {
		t.Fatal("expected endHeaderDrag to report completed drag")
	}
	if c.headerDragging || m.dragging || m.didDrag {
		t.Fatal("drag flags were not cleared on endHeaderDrag")
	}
	if saveCount != 1 || savedX != 480 || savedY != 360 {
		t.Fatalf("unexpected onPositionChanged: count=%d pos=(%d,%d)", saveCount, savedX, savedY)
	}
	if !m.userMovedDuringCoach || m.homePos != (point{480, 360}) {
		t.Fatalf("expected coachAway drag to update homePos and userMovedDuringCoach, got %+v %v", m.homePos, m.userMovedDuringCoach)
	}
}

func TestHeaderDragClickAndCancelDoNotPersist(t *testing.T) {
	saveCount := 0
	m := &mascot{
		x: 500,
		y: 250,
		onPositionChanged: func(x, y int32) {
			saveCount++
		},
	}
	c := &chatWindow{dpi: 96, mascot: m}

	// Click without moving past threshold should not persist position.
	c.startHeaderDrag(point{X: 100, Y: 20})
	if c.endHeaderDrag() {
		t.Fatal("expected click without movement to return false")
	}
	if saveCount != 0 || m.x != 500 || m.y != 250 {
		t.Fatalf("unexpected move/save on plain click: count=%d pos=(%d,%d)", saveCount, m.x, m.y)
	}

	// Cancel mid-drag (WM_CAPTURECHANGED) must reset state without persisting.
	c.startHeaderDrag(point{X: 100, Y: 20})
	c.moveHeaderDrag(point{X: 180, Y: 90})
	c.cancelHeaderDrag()
	if c.headerDragging || m.dragging || m.didDrag {
		t.Fatal("cancelHeaderDrag did not reset drag state")
	}
	if saveCount != 0 {
		t.Fatalf("expected cancelHeaderDrag not to call onPositionChanged, got %d", saveCount)
	}
}

func TestHeaderDragLiveWindowsSync(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	art, err := loadArtwork()
	if err != nil {
		t.Fatalf("loadArtwork failed: %v", err)
	}

	m, err := newMascot(art)
	if err != nil {
		t.Fatalf("newMascot failed: %v", err)
	}
	defer unregisterTestClass(t, mascotClass)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(m.hwnd)

	c, err := newChatWindow(m, &keyStore{}, nil)
	if err != nil {
		t.Fatalf("newChatWindow failed: %v", err)
	}
	defer procDestroyWindow.Call(c.hwnd)
	m.chat = c

	wa := workArea()
	c.wa = func() rect { return wa }

	mascotR := getWindowRect(m.hwnd)
	startX := wa.Left + (wa.Right-wa.Left)/2
	startY := wa.Bottom - mascotR.h() - 60
	if minY := wa.Top + 40; startY < minY {
		startY = minY
	}
	m.moveTo(startX, startY)
	c.showBeside(m.hwnd)
	beforeMascot := getWindowRect(m.hwnd)
	beforeChat := getWindowRect(c.hwnd)

	c.startHeaderDrag(point{X: beforeChat.Left + 40, Y: beforeChat.Top + 16})
	c.moveHeaderDrag(point{X: beforeChat.Left + 100, Y: beforeChat.Top + 56})
	c.endHeaderDrag()

	afterMascot := getWindowRect(m.hwnd)
	afterChat := getWindowRect(c.hwnd)
	if afterMascot.Left-beforeMascot.Left != 60 || afterMascot.Top-beforeMascot.Top != 40 {
		t.Fatalf("mascot did not move by (+60,+40): before=%+v after=%+v", beforeMascot, afterMascot)
	}
	if afterChat.Left-beforeChat.Left != 60 || afterChat.Top-beforeChat.Top != 40 {
		t.Fatalf("chat window did not follow mascot synchronously: before=%+v after=%+v", beforeChat, afterChat)
	}
}
