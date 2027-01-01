package main

import "time"

type coachUndo func() bool

func fixUnmuteAudio(provider audioProvider) coachUndo {
	if remoteActive() {
		return nil
	}
	var prev audioState
	if !provider("", func(s audioState, set func(audioState) bool) bool {
		if remoteActive() || (!s.muted && s.scalar >= 0.1) {
			return false
		}
		prev = s
		s.muted = false
		if s.scalar < 0.1 {
			s.scalar = .35
		}
		return set(s)
	}) {
		return nil
	}
	return func() bool {
		return !remoteActive() && provider(prev.id, func(s audioState, set func(audioState) bool) bool {
			return !remoteActive() && s.id == prev.id && set(prev)
		})
	}
}

func fixLargeText(prev bool, set func(bool)) coachUndo {
	if prev || remoteActive() {
		return nil
	}
	set(true)
	return func() bool {
		if remoteActive() {
			return false
		}
		set(prev)
		return true
	}
}

func (c *chatWindow) setCoachText(v bool) {
	c.setLargeText(v)
	if c.mascot != nil && c.mascot.onLargeTextToggle != nil {
		c.mascot.onLargeTextToggle(v)
	}
}
func (c *chatWindow) applyCoachFix() {
	s := c.coach
	if s == nil || remoteActive() {
		return
	}
	if s.undo != nil {
		if s.undo() {
			s.undo = nil
			if s.State == CoachConfirming {
				s.State = CoachWaitingForResult
			}
		}
	} else {
		switch c.play.spec.id {
		case "no_sound":
			s.undo = fixUnmuteAudio(coreAudio(nil))
		case "larger_text":
			s.undo = fixLargeText(c.largeText, c.setCoachText)
		}
	}
	s.nextProbe = time.Time{}
	c.renderCoach()
}
