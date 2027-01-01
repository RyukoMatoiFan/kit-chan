package main

import (
	"testing"
	"time"
)

func TestLiveAudioReadOnly(t *testing.T) {
	var f pcDiagSummary
	start := time.Now()
	ok := coreAudio(&f)("", nil)
	t.Log("known", ok, "named", f.DeviceName != "", "outputs", f.OutputDevices, "elapsed", time.Since(start))
	if f.OutputDevices == 0 {
		t.Skip("no audio render endpoints present on host")
	}
	if !ok || !f.AudioKnown || f.DeviceName == "" || f.OutputDevices < 1 || f.VolumePct < 0 || f.VolumePct > 100 {
		t.Fatal("default render endpoint unavailable")
	}
}
func TestAudioUndo(t *testing.T) {
	s := audioState{"one", true, .03215}
	before := s
	provider := func(id string, visit func(audioState, func(audioState) bool) bool) bool {
		return visit(s, func(n audioState) bool { s = n; return true })
	}
	undo := fixUnmuteAudio(provider)
	if undo == nil || s.muted || s.scalar != .35 {
		t.Fatal(s)
	}
	testRemote.Store(true)
	defer testRemote.Store(false)
	if undo() || fixUnmuteAudio(provider) != nil {
		t.Fatal("remote")
	}
	testRemote.Store(false)
	if !undo() || s != before {
		t.Fatal(s)
	}
}
func TestTextUndo(t *testing.T) {
	var large bool
	set := func(on bool) { large = on }
	undo := fixLargeText(false, set)
	if !large || undo == nil {
		t.Fatal("large")
	}
	testRemote.Store(true)
	defer testRemote.Store(false)
	if undo() || !large || fixLargeText(false, set) != nil {
		t.Fatal("remote")
	}
	testRemote.Store(false)
	if !undo() || large {
		t.Fatal("undo")
	}
}
