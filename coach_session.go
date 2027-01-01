package main

import "time"

type CoachState int

const (
	CoachIdle CoachState = iota
	CoachPreparing
	CoachWaitingForWindow
	CoachResolvingTarget
	CoachShowing
	CoachWaitingForResult
	CoachConfirming
	CoachNextStep
	CoachCompleted
	CoachPaused
	CoachTargetDirty
	CoachTargetLost
	CoachAmbiguous
	CoachTextFallback
	CoachBlocked
)

type TargetSelector struct {
	AutomationId, ControlType   string
	NameAny, Ancestors, OCRText []string
	ActionHint                  string
	ExpectedState               string      `json:"done_when"`
	GoalProbe                   func() bool `json:"-"`
	runtimeID                   string
	verifiedOnly                bool
}
type WindowAnchor struct {
	FrameHWND, ContentHWND uintptr
	FramePID, ContentPID   uint32
}

func (s *uiSnapshot) framePID() uint32 {
	if s.Anchor.FrameHWND != 0 {
		return s.Anchor.FramePID
	}
	return s.TargetPID
}

func (s *uiSnapshot) matchesPID(pid uint32) bool {
	a := s.Anchor
	if a.FrameHWND == 0 {
		return s.TargetPID == pid
	}
	return a.FramePID != 0 && a.ContentPID != 0 && a.FrameHWND == s.TargetHWND && pid != 0 && (s.TargetPID == a.FramePID || s.TargetPID == a.ContentPID) && (pid == a.FramePID || pid == a.ContentPID)
}

// Owned by the chat message loop. Workers receive immutable copies only.
type CoachSession struct {
	presented          bool
	hooks              []uintptr
	pool               uiaWorkerPool
	window             rect
	dpi                int32
	spoken             string
	quiet              bool
	startDPI           int32
	startLarge         bool
	sampled            bool
	goalMet, goalKnown bool
	windowDeadline     time.Time
	fallbackKey        string
	nextProbe          time.Time
	probing            bool
	probes             chan coachResult
	cancel             func()

	State      CoachState
	Generation uint64
	Selector   TargetSelector
	Anchor     WindowAnchor
	Info       coachStepInfo
	Facts      pcDiagSummary
	last, due  time.Time
	nudged     bool
	undo       coachUndo
	frame      *highlightOverlay
	results    chan coachResult
	probe      func(string) pcDiagSummary
	waiting    bool
	opened     bool
}

func (s *CoachSession) dirty(now time.Time) {
	s.Generation++
	s.State = CoachTargetDirty
	s.Info.TargetRect = rect{}
	s.due = now.Add(200 * time.Millisecond)
	s.last = now
	s.nudged = false
}
func (s *CoachSession) ready(now time.Time) bool {
	return !s.waiting && !s.due.IsZero() && !now.Before(s.due)
}
func (s *CoachSession) nudge(now time.Time) bool {
	if s.nudged || now.Sub(s.last) < time.Minute {
		return false
	}
	s.nudged = true
	return true
}

// Remember only valid observations. A failed probe must not manufacture a transition.
func (s *CoachSession) verifyGoal(known bool) bool {
	if !known || s.Selector.GoalProbe == nil {
		return false
	}
	met := s.Selector.GoalProbe()
	changed := s.goalKnown && !s.goalMet && met
	s.goalKnown, s.goalMet = true, met
	if !changed || !s.presented || s.State == CoachPaused || s.State == CoachConfirming {
		return false
	}
	s.State = CoachConfirming
	s.Generation++
	s.due, s.windowDeadline = time.Time{}, time.Time{}
	if s.cancel != nil {
		s.cancel()
	}
	s.Info.TargetRect = rect{}
	s.Info.Warning = false
	return true
}
