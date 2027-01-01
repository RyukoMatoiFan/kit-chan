package main

import (
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var speechURL = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s]+\b[^\s]*`)

func prepareTTSText(text string) string {
	text, _ = (DataPolicy{}).Project(SinkSpeech, DataLabel{}, text)
	text = visibleReply(text)
	text = speechURL.ReplaceAllString(text, " ")
	text = strings.ReplaceAll(text, "[redacted]", " ")
	text = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune("*_`#[]<>|~", r) {
			return ' '
		}
		return r
	}, text)
	return RedactOutgoingText(strings.Join(strings.Fields(text), " "))
}

func speechRate(rate int) int { return max(-2, min(2, rate)) }

type voiceDriver interface {
	speak(string, int) bool
	stop()
	status() (done, failed bool)
	close()
}

type speechRequest struct {
	text, lang string
	rate       int
}
type speechPlayer struct {
	requests      chan speechRequest
	quit          chan struct{}
	speaking      atomic.Bool
	onStateChange func(bool)
	onFailure     func()
}

func newSpeechPlayer(open func(string) voiceDriver, change func(bool), fail func()) *speechPlayer {
	p := &speechPlayer{requests: make(chan speechRequest, 1), quit: make(chan struct{}), onStateChange: change, onFailure: fail}
	go p.run(open)
	return p
}
func (p *speechPlayer) IsSpeaking() bool { return p != nil && p.speaking.Load() }
func (p *speechPlayer) Speak(text, lang string, rate int) {
	p.enqueue(speechRequest{prepareTTSText(text), lang, speechRate(rate)})
}
func (p *speechPlayer) Stop() {
	if p != nil {
		p.enqueue(speechRequest{})
	}
}

// One producer (the UI thread). A stop supersedes even a queued utterance.
func (p *speechPlayer) enqueue(r speechRequest) {
	select {
	case <-p.requests:
	default:
	}
	p.requests <- r
}
func (p *speechPlayer) state(on bool) {
	if p.speaking.Swap(on) != on && p.onStateChange != nil {
		p.onStateChange(on)
	}
}

var speechPeek = user32.NewProc("PeekMessageW")

func (p *speechPlayer) run(open func(string) voiceDriver) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var voice voiceDriver
	var tick <-chan time.Time
	var timer *time.Ticker
	finish := func() {
		if voice != nil {
			voice.stop()
			voice.close()
			voice = nil
			timer.Stop()
			tick = nil
		}
		p.state(false)
	}
	defer finish()
	fail := func() {
		finish()
		if p.onFailure != nil {
			p.onFailure()
		}
	}
	for {
		select {
		case <-p.quit:
			return
		case r := <-p.requests:
			finish()
			if r.text == "" {
				continue
			}
			voice = open(r.lang)
			if voice == nil {
				fail()
				continue
			}
			timer = time.NewTicker(25 * time.Millisecond)
			tick = timer.C
			if len(p.requests) > 0 {
				finish()
				continue
			}
			if !voice.speak(r.text, r.rate) {
				fail()
				continue
			}
			p.state(true)
		case <-tick:
			var m wmsg
			for i := 0; i < 32; i++ {
				ok, _, _ := speechPeek.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1)
				if ok == 0 {
					break
				}
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			}
			if done, bad := voice.status(); bad {
				fail()
			} else if done {
				finish()
			}
		}
	}
}

// SAPI 5, sapi.h. Only in-process COM objects and installed desktop voices.
var (
	clsSpVoice = winGUID{0x96749377, 0x3391, 0x11d2, [8]byte{0x9e, 0xe3, 0, 0xc0, 0x4f, 0x79, 0x73, 0x96}}
	iidSpVoice = winGUID{0x6c44df74, 0x72b9, 0x4992, [8]byte{0xa1, 0xec, 0xef, 0x99, 0x6e, 4, 0x22, 0xd4}}
)

type sapiVoice struct{ obj *uiaObject }

func speechObject(cls, iid *winGUID) *uiaObject {
	var obj *uiaObject
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(cls)), 0, 1, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&obj)))
	if int32(hr) < 0 {
		return nil
	}
	return obj
}

func openSAPI(lang string) voiceDriver {
	codes := map[string][]string{"ru": {"419"}, "en": {"409", "809", "c09", "1009"}, "fr": {"40c", "c0c"}, "es": {"c0a", "80a", "40a"}, "de": {"407"}, "zh": {"804", "404", "c04"}, "ko": {"412"}, "pt": {"416", "816"}, "ja": {"411"}}[lang]
	if len(codes) == 0 {
		return nil
	}
	hr, _, _ := procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	if int32(hr) < 0 {
		return nil
	}
	obj := speechObject(&clsSpVoice, &iidSpVoice)
	if obj == nil {
		procCoUninitialize.Call()
		return nil
	}
	v := &sapiVoice{obj}
	if !v.selectVoice(codes) {
		v.close()
		return nil
	}
	return v
}
func (v *sapiVoice) selectVoice(codes []string) bool {
	// ISpVoice::GetVoice and ISpObjectToken::GetCategory avoid direct registry access.
	var current, cat *uiaObject
	if !v.obj.get(19, unsafe.Pointer(&current)) || current == nil {
		return false
	}
	defer current.release()
	if !current.get(17, unsafe.Pointer(&cat)) || cat == nil {
		return false
	}
	defer cat.release()
	var hr uintptr
	for _, code := range codes {
		var tokens *uiaObject
		hr, _, _ = syscall.SyscallN(cat.vt[18], uintptr(unsafe.Pointer(cat)), uintptr(unsafe.Pointer(u16ptr("Language="+code))), 0, uintptr(unsafe.Pointer(&tokens)))
		if int32(hr) < 0 || tokens == nil {
			continue
		}
		var token *uiaObject
		hr, _, _ = syscall.SyscallN(tokens.vt[7], uintptr(unsafe.Pointer(tokens)), 0, uintptr(unsafe.Pointer(&token)))
		tokens.release()
		if int32(hr) < 0 || token == nil {
			continue
		}
		hr, _, _ = syscall.SyscallN(v.obj.vt[18], uintptr(unsafe.Pointer(v.obj)), uintptr(unsafe.Pointer(token)))
		token.release()
		if int32(hr) >= 0 {
			return true
		}
	}
	return false
}

const (
	spAsync  = 1
	spPurge  = 2
	spNotXML = 16
)

func (v *sapiVoice) speak(text string, rate int) bool {
	hr, _, _ := syscall.SyscallN(v.obj.vt[28], uintptr(unsafe.Pointer(v.obj)), uintptr(rate))
	if int32(hr) < 0 {
		return false
	}
	hr, _, _ = syscall.SyscallN(v.obj.vt[20], uintptr(unsafe.Pointer(v.obj)), uintptr(unsafe.Pointer(u16ptr(text))), spAsync|spPurge|spNotXML, 0)
	return int32(hr) >= 0
}
func (v *sapiVoice) stop() {
	syscall.SyscallN(v.obj.vt[20], uintptr(unsafe.Pointer(v.obj)), 0, spAsync|spPurge, 0)
}
func (v *sapiVoice) status() (bool, bool) {
	hr, _, _ := syscall.SyscallN(v.obj.vt[32], uintptr(unsafe.Pointer(v.obj)), 0)
	return hr == 0, int32(hr) < 0
}
func (v *sapiVoice) close() { v.obj.release(); procCoUninitialize.Call() }

const (
	wmSpeech     = wmApp + 42
	idSpeakAuto  = 468
	idSpeechRate = 469
)

func nextSpeechRate(rate int) int {
	if rate < 0 {
		return 0
	}
	if rate == 0 {
		return 2
	}
	return -2
}
func rateLabel(rate int) string {
	if rate < 0 {
		return "speech.slow"
	}
	if rate > 0 {
		return "speech.fast"
	}
	return "speech.normal"
}
func (t *transcriptCanvas) speechAt(x, y int32) int {
	y += t.scrollY
	i := t.layout.bubbleAt(y)
	if i < len(t.layout.bubbles) && i < len(t.owner.entries) && ptInRect(t.layout.bubbles[i].speechRect, x, y) {
		return i
	}
	return -1
}
func (c *chatWindow) speechVisible() bool {
	if c.hwnd == 0 || !isWindowVisible(c.hwnd) || c.mascot != nil && c.mascot.hidden10m {
		return false
	}
	minimized, _, _ := fgIsIconic.Call(c.hwnd)
	return minimized == 0
}
func (c *chatWindow) speakEntry(i int) {
	if !c.speechVisible() {
		return
	}
	if c.tts == nil || i < 0 || i >= len(c.entries) {
		return
	}
	e := c.entries[i]
	if c.streamEntryID != 0 && e.id == c.streamEntryID {
		return
	}
	if c.tts.IsSpeaking() && e.id == c.speechID {
		c.tts.Stop()
		return
	}
	c.speechID = e.id
	c.tts.Speak(e.text, i18n.Language(), c.speechRate)
}
func (c *chatWindow) speechChanged(failed bool) {
	on := c.tts.IsSpeaking()
	invalidate(c.hTranscript)
	if m := c.mascot; m != nil && m.anim != nil {
		m.anim.speaking = on
		if !on && !m.anim.IsSad() {
			m.anim.setState(animIdle, m.anim.env.now())
		}
		if !m.hidden10m {
			m.renderAnimFrame(m.anim.Step())
		}
	}
	if failed {
		c.speakAuto = false
		if c.saveSpeech != nil {
			c.saveSpeech(false, c.speechRate)
		}
		if c.busy {
			c.notice = "speech.unavailable"
		} else {
			c.appendMeta(T("speech.unavailable"))
		}
		c.fitWindow()
	}
}
