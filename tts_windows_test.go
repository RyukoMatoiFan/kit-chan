package main

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPrepareTTSText(t *testing.T) {
	text := prepareTTSText("**Ответ** [[CHOICE:не читать]] [[ACTION:test]] https://example.invalid/path?q=foo\n+7 999 123 45 67")
	if !strings.Contains(text, "Ответ") || strings.Contains(text, "redacted") || strings.ContainsAny(text, "*[]9") || strings.Contains(text, "example") || strings.Contains(text, "читать") {
		t.Fatal(text)
	}
}
func TestSpeechSettings(t *testing.T) {
	st := settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	s := st.load()
	if s.SpeakAuto || s.SpeechRate != 0 {
		t.Fatal("not quiet")
	}
	s.SpeakAuto = true
	for n, want := range map[int]int{-8: -2, 0: 0, 2: 2, 99: 2} {
		s.SpeechRate = n
		mustOK(t, st.save(s))
		if got := st.load(); !got.SpeakAuto || got.SpeechRate != want {
			t.Fatal(got.SpeechRate)
		}
	}
	if nextSpeechRate(0) != 2 || nextSpeechRate(2) != -2 || nextSpeechRate(-2) != 0 || rateLabel(-2) != "speech.slow" {
		t.Fatal("rate cycle")
	}
}

type silentVoice struct {
	stopped  chan struct{}
	complete bool
}

func (v silentVoice) speak(s string, rate int) bool { return s == "hello" && rate == 2 }
func (v silentVoice) stop()                         { close(v.stopped) }
func (v silentVoice) close()                        {}
func (v silentVoice) status() (bool, bool)          { return v.complete, false }
func TestSpeechPlayer(t *testing.T) {
	for _, mode := range []string{"initialization", "missing voice", "stop", "complete"} {
		t.Run(mode, func(t *testing.T) {
			states := make(chan bool, 4)
			failed := make(chan struct{}, 1)
			stopped := make(chan struct{})
			p := newSpeechPlayer(func(string) voiceDriver {
				if mode == "initialization" {
					return nil
				}
				if mode == "missing voice" {
					return openSAPI("unknown")
				}
				return silentVoice{stopped, mode == "complete"}
			}, func(on bool) { states <- on }, func() { failed <- struct{}{} })
			defer close(p.quit)
			p.Speak("hello", "en", 5)
			select {
			case <-failed:
				if p.IsSpeaking() || mode == "stop" || mode == "complete" {
					t.Fatal(mode)
				}
				return
			case on := <-states:
				if !on || mode == "initialization" || mode == "missing voice" {
					t.Fatal(mode)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("start timeout")
			}
			if mode == "stop" {
				if !p.IsSpeaking() {
					t.Fatal("not speaking")
				}
				p.Stop()
			}
			select {
			case on := <-states:
				if on || p.IsSpeaking() {
					t.Fatal("still speaking")
				}
			case <-time.After(time.Second):
				t.Fatal("stop timeout")
			}
			select {
			case <-stopped:
			default:
				t.Fatal("purge missing")
			}
		})
	}
}
func TestSAPISelectionWithoutPlayback(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for _, lang := range []string{"ru", "en"} {
		if v := openSAPI(lang); v != nil {
			v.close()
			t.Log(lang, "selected")
		} else {
			t.Log(lang, "unavailable")
		}
	}
}

func TestSpeechAnimation(t *testing.T) {
	now := time.Unix(0, 0)
	e := newAnimEngine(animEnv{now: func() time.Time { return now }, isFullscreen: func() bool { return false }, animEnabled: func() bool { return true }, userIdle: func() time.Duration { return 0 }})
	e.speaking = true
	first := e.Step()
	now = now.Add(240 * time.Millisecond)
	second := e.Step()
	if first.Sprite != sprHappy2 || second.Sprite != sprHappy {
		t.Fatal("no speech motion")
	}
	e.speaking = false
	if e.Step().Sprite != sprIdle {
		t.Fatal("expected closed mouth")
	}
}
