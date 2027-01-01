package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlaybookSteps(t *testing.T) {
	for _, id := range []string{"no_sound", "no_wifi", "printer_issue", "low_disk", "larger_text"} {
		p := newPlaybook(id)
		if p.TotalSteps < 2 || !isAllowedAction(p.spec.settings) {
			t.Fatal(id)
		}
		n := p.TotalSteps
		for i := 1; i <= n; i++ {
			info := p.info(pcDiagSummary{})
			if info.StepIndex != i || info.TotalSteps != n || info.Hint == "" {
				t.Fatal(id, info)
			}
			p.transition(coachDifferent)
			if !p.alternative || p.StepIndex != i || p.info(pcDiagSummary{}).Hint == info.Hint {
				t.Fatal("alternative", id, i)
			}
			stopped := p
			stopped.transition(coachStop)
			if stopped.StepIndex != 0 || stopped.step() != "" || stopped.alternative {
				t.Fatal("stop")
			}
			p.transition(coachDone)
		}
		if p.step() != "" || p.TotalSteps != 0 {
			t.Fatal("finish")
		}
	}
}

func TestPlaybookOpenTargets(t *testing.T) {
	p, d := fixture(t)
	downloads := filepath.Join(d, "Downloads")
	mustOK(t, os.Mkdir(downloads, 0700))
	p.KnownFolders = []string{downloads}
	original, explore := shellOpenSettings, shellExplore
	defer func() { shellOpenSettings, shellExplore = original, explore }()
	var got string
	shellOpenSettings = func(_ uintptr, uri string) error { got = uri; return nil }
	shellExplore = func(_ uintptr, path string) error { got = path; return nil }
	targets := map[string]string{"no_sound": "ms-settings:sound", "no_wifi": "ms-settings:network-wifi", "printer_issue": "ms-settings:printers", "larger_text": "ms-settings:display", "low_disk": "ms-settings:storagesense"}
	for _, spec := range playbooks {
		c := chatWindow{runner: &agentRunner{engine: &undoEngine{Policy: p}}, play: newPlaybook(spec.id)}
		for c.play.step() != "" {
			c.coach = &CoachSession{frame: &highlightOverlay{}}
			got = ""
			want := targets[spec.id]
			switch c.play.step() {
			case "downloads":
				want = downloads
			case "large":
				want = "" // This step stays in chat.
			default:
				if want == "" {
					t.Fatal(spec.id)
				}
			}
			c.openCoachWindow()
			if got != want || !c.coach.opened {
				t.Fatalf("%s/%s: got %q want %q", spec.id, c.play.step(), got, want)
			}
			c.play.transition(coachDone)
		}
	}
}
