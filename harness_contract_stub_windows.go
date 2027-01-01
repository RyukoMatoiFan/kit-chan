//go:build windows

package main

import (
	"context"
	"errors"
	"time"
)

var (
	errUIAUnavailable        = errors.New("UI automation worker unavailable")
	errNoTargetWindow        = errors.New("no visible external window to inspect")
	errOverlayAffinityFailed = errors.New("SetWindowDisplayAffinity WDA_EXCLUDEFROMCAPTURE failed")
)

type uiElement struct {
	AutomationId string
	Ancestors    []string
	RuntimeID    string
	nameHash     [32]byte
	ID           int
	Name         string
	ControlType  string
	Rect         rect
	IsEnabled    bool
	IsOffscreen  bool
	IsPassword   bool
}

type uiSnapshot struct {
	textFirst       bool
	Anchor          WindowAnchor
	entities        scamEntities
	ID              string
	CreatedAt       time.Time
	TargetHWND      uintptr
	TargetPID       uint32
	WindowTitle     string
	ProcessName     string
	WindowRect      rect
	Elements        []uiElement
	matchedElements int
	PasswordRects   []rect
	dpi             int32
}

type uiaHooks struct {
	EnumWindows  func() []uintptr
	Window       func(uintptr) (openWindowCandidate, bool)
	BringToFront func(uintptr, bool) error
	Target       func() (uintptr, bool)
	Query        func(ctx context.Context, targetHWND uintptr) (*uiSnapshot, error)
}
type overlayHooks struct {
	SetDisplayAffinity func(hwnd uintptr, affinity uint32) bool
	GetForeground      func() uintptr
	GetWindowPID       func(hwnd uintptr) uint32
	GetWindowRect      func(hwnd uintptr) rect
}
type overlayEvent struct {
	Elapsed                   time.Duration
	Click, Escape, DPIChanged bool
	X, Y                      int32
}
