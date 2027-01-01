package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type playSpec struct {
	id, settings string
	steps        []string
}

var playbooks = []playSpec{
	{"no_sound", actionOpenSound, []string{"volume", "output", "mute"}},
	{"no_wifi", actionOpenWiFi, []string{"wifi", "connect"}},
	{"printer_issue", actionOpenPrinters, []string{"power", "queue"}},
	{"low_disk", actionOpenStorage, []string{"space", "downloads"}},
	{"larger_text", actionOpenDisplay, []string{"scale", "large"}},
}

type playbook struct {
	spec                  playSpec
	StepIndex, TotalSteps int
	alternative           bool
}

func newPlaybook(id string) playbook {
	for _, s := range playbooks {
		if id == s.id {
			return playbook{spec: s, StepIndex: 1, TotalSteps: len(s.steps)}
		}
	}
	return playbook{}
}
func (p playbook) step() string {
	if p.StepIndex < 1 || p.StepIndex > p.TotalSteps {
		return ""
	}
	return p.spec.steps[p.StepIndex-1]
}
func (p *playbook) transition(a coachAction) {
	if p.step() == "" {
		return
	}
	switch a {
	case coachDifferent:
		p.alternative = true
	case coachDone:
		if p.StepIndex < p.TotalSteps {
			p.StepIndex++
			p.alternative = false
			return
		}
		*p = playbook{}
	case coachStop:
		*p = playbook{}
	}
}
func (p playbook) info(d pcDiagSummary) coachStepInfo {
	key := "play." + p.step()
	if p.alternative {
		key += ".alt"
	}
	title := T("play." + p.spec.id)
	switch p.spec.id {
	case "larger_text":
		if d.DisplayDPI > 0 {
			title += fmt.Sprintf(" · %d%%", (d.DisplayDPI*100+48)/96)
		}
	case "no_sound":
		if p.step() == "output" && !p.alternative && d.AudioKnown && !d.IsMuted && d.VolumePct >= 10 {
			key = "play.sound_on"
		}
		if d.AudioKnown {
			title += fmt.Sprintf(" · %s %d", T("play.devices"), d.OutputDevices)
		}
	case "printer_issue":
		if d.PrinterKnown {
			title += " · " + displayLiteral(d.PrinterName+" "+d.PrinterStatus) + fmt.Sprintf(" (%d)", d.PrinterJobs)
		}
	case "low_disk":
		if d.DiskKnown {
			title += fmt.Sprintf(" · %.1f GB", d.DiskFreeGB)
		}
	case "no_wifi":
		if !d.WiFiKnown {
			break
		}
		if d.WiFiConnected {
			title += " · " + T("pc.connected")
		} else {
			title += " · " + T("pc.offline")
		}
	}
	return coachStepInfo{StepIndex: p.StepIndex, TotalSteps: p.TotalSteps, Hint: T(key), WindowTitle: title}
}

// Both sources share the same chat-thread bar.
var playOwners sync.Map

func (c *chatWindow) closePlayBar() { c.endCoach(); c.destroyBar() }
func (c *chatWindow) destroyBar() {
	c.playBar.freeFonts()
	if h := c.playBar.hwnd; h != 0 {
		if c.playBar.hotkeys {
			unregisterHotKey(h, 1)
			unregisterHotKey(h, 2)
		}
		playOwners.Delete(h)
		procDestroyWindow.Call(h)
		c.playBar = coachBar{}
	}
}
func (c *chatWindow) choosePlay() {
	var choices []localAction
	for _, s := range playbooks {
		choices = append(choices, localAction{kind: "play", text: s.id, label: T("play." + s.id)})
	}
	c.localReply(T("start.help"), choices)
}

func (p *playbook) branch(d pcDiagSummary) {
	if p.StepIndex != 1 {
		return
	}
	switch p.spec.id {
	case "no_sound":
		if d.AudioKnown && !d.IsMuted && d.VolumePct >= 10 || !d.AudioKnown && d.OutputDevices > 0 {
			p.StepIndex = 2
		}
	case "printer_issue":
		if d.PrinterKnown && (d.PrinterJobs > 0 || d.PrinterFlags&printerStatusPaused != 0) {
			p.StepIndex = 2
		}
	case "no_wifi":
		if d.WiFiConnected {
			p.StepIndex = 2
		}
	}
}

func (p playbook) selector(d pcDiagSummary, large, startLarge bool, base int32) TargetSelector {
	sel := TargetSelector{ActionHint: "click", ExpectedState: p.spec.id}
	var names string
	switch p.step() {
	case "volume":
		sel.ControlType = "Slider"
		sel.ActionHint = "slide"
		names = "Volume|Громкость|Lautstärke|Volumen|音量|볼륨"
	case "output":
		names = "Output|Вывод|Ausgabe|Salida|Sortie|出力|출력|Saída|输出"
	case "mute":
		sel.ActionHint = "toggle"
		names = "Mute|Отключить звук|Включить звук|Unmute|Stumm|Silenciar|Muet|ミュート|음소거|静音"
	case "wifi":
		sel.ActionHint = "toggle"
		names = "Wi-Fi|Wi‑Fi|WLAN|Беспроводная сеть"
	case "connect":
		names = "Show available networks|Доступные сети|Verfügbare Netzwerke|Redes disponibles|Réseaux disponibles|利用可能なネットワーク|사용 가능한 네트워크|Redes disponíveis|可用网络"
	case "power":
		names = d.PrinterName
	case "queue":
		names = "Print queue|Очередь печати|Druckwarteschlange|Cola de impresión|File d’attente|印刷キュー|인쇄 대기열|Fila de impressão|打印队列"
	case "space":
		names = "Storage|Память|Speicher|Almacenamiento|Stockage|ストレージ|저장소|Armazenamento|存储"
	case "downloads":
		names = "Size|Размер|Größe|Tamaño|Taille|サイズ|크기|Tamanho|大小"
	case "scale":
		names = "Scale|Масштаб|Skalierung|Escala|Échelle|拡大縮小|배율|缩放"
	case "large":
		sel.ActionHint = "toggle"
	}
	sel.NameAny = strings.Split(names, "|")
	if names != "" {
		sel.OCRText = sel.NameAny
	}
	sel.GoalProbe = func() bool {
		switch p.spec.id {
		case "no_sound":
			return d.AudioKnown && !d.IsMuted && d.VolumePct >= 10
		case "no_wifi":
			return d.WiFiConnected
		case "printer_issue":
			return d.PrinterKnown && d.PrinterJobs == 0 && d.PrinterFlags == 0
		case "low_disk":
			return d.DiskKnown && !d.DiskLow
		case "larger_text":
			return !startLarge && large || base > 0 && d.DisplayDPI > base
		}
		return false
	}
	return sel
}

func (c *chatWindow) startPlay(id string) {
	p := newPlaybook(id)
	if p.step() == "" {
		return
	}
	c.closePlayBar()
	c.play = p
	c.localProblem = T("play." + id)
	o := &highlightOverlay{owner: c.hwnd}
	if c.runner != nil && c.runner.ui != nil {
		if prev := c.runner.ui.active.Swap(o); prev != nil {
			prev.dismiss()
		}
	}
	c.beginCoach(o)
}

func (c *chatWindow) showPlayStep() {
	if c.coach != nil && c.coach.State != CoachConfirming {
		c.openCoachWindow()
		c.renderCoach()
	}
}

func (c *chatWindow) openCoachWindow() {
	s := c.coach
	if s == nil {
		return
	}
	now := time.Now()
	c.dirtyCoach(now)
	s.fallbackKey = ""
	s.Info.Warning = false
	s.windowDeadline = time.Time{}
	var err error
	switch c.play.step() {
	case "":
		a := s.Anchor
		if a.FrameHWND == 0 || windowAnchor(a.FrameHWND) != a {
			err = errNoTargetWindow
		} else {
			err = s.pool.bringSafeWindowToFront(a.FrameHWND, a.FramePID)
		}
	case "space":
		err = executeWhitelistedSettingsAction(c.hwnd, actionOpenStorage)
	case "downloads":
		p := c.localPolicy()
		dir := resolveUserPath(p, "Downloads")
		pin, pinErr := p.pinUser(dir, opRead, false)
		err = pinErr
		if err == nil {
			defer pin.close()
			err = openFolderInExplorer(c.hwnd, dir)
		}
	case "large":
		if s.presented {
			showWindow(c.hwnd, 4)
		}
		s.opened, s.State, s.due = true, CoachWaitingForResult, time.Time{}
		return
	default:
		err = executeWhitelistedSettingsAction(c.hwnd, c.play.spec.settings)
	}
	s.opened = err == nil
	if err != nil {
		s.windowFallback()
		return
	}
	s.State = CoachWaitingForWindow
	s.windowDeadline = now.Add(12 * time.Second)
}

func (s *CoachSession) windowFallback() {
	s.State, s.fallbackKey = CoachTextFallback, "coach.open_failed"
	s.due, s.windowDeadline = time.Time{}, time.Time{}
	if s.frame.initial == nil {
		s.Anchor = WindowAnchor{}
	}
}

func (c *chatWindow) advancePlay(a coachAction) {
	s := c.coach
	if s == nil {
		return
	}
	s.last = time.Now()
	s.nudged = false
	c.playBar.focus = 0
	switch a {
	case coachOpen:
		c.openCoachWindow()
		c.renderCoach()
		return
	case coachFix:
		c.applyCoachFix()
		return
	case coachDifferent:
		s.windowDeadline = time.Time{}
		s.fallbackKey = ""
		s.State = CoachPaused
		c.play.transition(a)
		if c.play.step() != "" {
			s.Info = c.play.info(s.Facts)
		}
		s.frame.hide()
		s.Info.TargetRect = rect{}
		s.Generation++
		s.due = time.Time{}
		c.renderCoach()
		c.coachChanged(false, coachDifferent)
		return
	case coachDone:
		if s.State == CoachConfirming {
			s.State = CoachCompleted
			break
		}
		if step := c.play.step(); step != "" {
			c.attempted = append(c.attempted, T("play."+step))
			if c.play.StepIndex == c.play.TotalSteps {
				s.State = CoachConfirming
				s.Generation++
				s.due, s.windowDeadline = time.Time{}, time.Time{}
				if s.cancel != nil {
					s.cancel()
				}
				s.frame.hide()
				s.Info.TargetRect = rect{}
				s.Info.Warning = false
				c.playBar.focus = 0
				c.renderCoach()
				return
			}
			c.play.transition(a)
			if c.play.step() != "" {
				s.State = CoachNextStep
				s.Anchor = WindowAnchor{}
				s.opened = false
				s.Info = c.play.info(s.Facts)
				s.Selector = c.play.selector(s.Facts, c.largeText, s.startLarge, s.startDPI)
				c.openCoachWindow()
				c.renderCoach()
				return
			}
		}
		s.State = CoachCompleted
	case coachStop:
		s.State = CoachIdle
	default:
		return
	}
	c.closePlayBar()
	c.coachChanged(false, a)
}
