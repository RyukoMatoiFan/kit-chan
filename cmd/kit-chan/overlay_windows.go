//go:build windows

package main

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

var errHighlightUnverified = errors.New("unverified control")
var errUIPI = errors.New("elevated window inaccessible")
var errDangerousControl = errors.New("unsafe control")

const (
	riskNormal = iota
	riskWarn
	riskBlock
)

var criticalEnglish = regexp.MustCompile(`\b(?:format|pay|transfer|checkout|buy|send|allow)\b`)
var translationControl = regexp.MustCompile(`^перевести (?:страницу|текст|(?:(?:страницу|текст) )?на (?:[а-яё]+кий|english|[.…]+)(?: язык)?)[.…?]*$`)

func controlRisk(name string) int {
	name = normalizeControlName(name)
	if name == "regional format" || translationControl.MatchString(name) {
		return riskNormal
	}
	if criticalEnglish.MatchString(name) || strings.Contains(" "+name+" ", " рау ") {
		return riskBlock
	}
	for _, word := range []string{"форматировать", "оплатить", "перевести", "подтвердить плат", "купить", "отправить", "разрешить", "получить выплату", "получить компенсацию"} {
		if strings.Contains(name, word) {
			return riskBlock
		}
	}
	for _, word := range []string{"удалить", "очистить", "установить", "стереть", "сбросить", "delete", "erase", "install", "remove", "clear", "reset"} {
		if strings.Contains(name, word) {
			return riskWarn
		}
	}
	return riskNormal
}

func (p *uiaWorkerPool) revalidate(ctx context.Context, s *uiSnapshot, id int) error {
	el, ok := highlightElement(s, id)
	if !ok || validateSnapshot(s, time.Now(), s.TargetHWND, s.TargetPID) != nil {
		return errUIAUnavailable
	}
	if controlRisk(el.Name) == riskBlock {
		return errDangerousControl
	}
	fresh, err := p.Snapshot(ctx, s.TargetHWND)
	if err != nil {
		return err
	}
	now := time.Now()
	if validateSnapshot(s, now, fresh.TargetHWND, fresh.TargetPID) != nil || validateSnapshot(fresh, now, s.TargetHWND, s.TargetPID) != nil || s.Anchor != fresh.Anchor || s.WindowRect != fresh.WindowRect || s.dpi != fresh.dpi {
		return errUIAUnavailable
	}
	matches := 0
	for _, current := range fresh.Elements {
		if sameControl(el, current, s.dpi) {
			matches++
		}
	}
	if matches != 1 {
		return errUIAUnavailable
	}
	return nil
}

func normalizeControlName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(name), " "))
}

func sameControl(a, b uiElement, dpi int32) bool {
	if b.IsPassword || b.IsOffscreen || !b.IsEnabled || b.Rect.w() <= 0 || b.Rect.h() <= 0 || a.ControlType != b.ControlType || controlRisk(b.Name) == riskBlock {
		return false
	}
	if a.RuntimeID != "" {
		if a.RuntimeID != b.RuntimeID {
			return false
		}
	} else if a.AutomationId == "" || a.AutomationId != b.AutomationId {
		return false
	}
	// The displayed labels may be identical after privacy redaction.
	if a.nameHash != b.nameHash || normalizeControlName(a.Name) != normalizeControlName(b.Name) {
		return false
	}
	if dpi <= 0 {
		dpi = 96
	}
	near := func(x, y int32) bool {
		delta := int64(x) - int64(y)
		limit := int64(dpi) * 4 / 96
		return delta >= -limit && delta <= limit
	}
	return near(a.Rect.Left, b.Rect.Left) && near(a.Rect.Top, b.Rect.Top) && near(a.Rect.Right, b.Rect.Right) && near(a.Rect.Bottom, b.Rect.Bottom)
}

func highlightElement(s *uiSnapshot, id int) (uiElement, bool) {
	if s != nil {
		for _, el := range s.Elements {
			if el.ID == id {
				return el, !el.IsPassword && !el.IsOffscreen && el.IsEnabled && el.Rect.w() > 0 && el.Rect.h() > 0
			}
		}
	}
	return uiElement{}, false
}

func validateHighlightTarget(s *uiSnapshot, elementID int, h overlayHooks, now time.Time) error {
	if s == nil || h.GetForeground == nil || h.GetWindowPID == nil || h.GetWindowRect == nil {
		return errUIAUnavailable
	}
	fg := h.GetForeground()
	if validateSnapshot(s, now, fg, h.GetWindowPID(fg)) != nil || h.GetWindowRect(s.TargetHWND) != s.WindowRect {
		return errUIAUnavailable
	}
	if _, ok := highlightElement(s, elementID); !ok {
		return errUIAUnavailable
	}
	return nil
}

func showHighlight(hwnd uintptr, s *uiSnapshot, elementID int, h overlayHooks) error {
	if err := validateHighlightTarget(s, elementID, h, time.Now()); err != nil {
		return err
	}
	if h.SetDisplayAffinity == nil || !h.SetDisplayAffinity(hwnd, 0x11) {
		return errOverlayAffinityFailed
	}
	return nil
}

func shouldClearHighlight(s *uiSnapshot, elementID int, h overlayHooks, ev overlayEvent) bool {
	el, ok := highlightElement(s, elementID)
	if !ok || ev.Escape || ev.DPIChanged || h.GetForeground() != s.TargetHWND || !s.matchesPID(h.GetWindowPID(s.TargetHWND)) || h.GetWindowRect(s.TargetHWND) != s.WindowRect {
		return true
	}
	r := el.Rect
	return ev.Click && ev.X >= r.Left && ev.X < r.Right && ev.Y >= r.Top && ev.Y < r.Bottom
}

var nativeOverlayHooks = overlayHooks{
	GetForeground: coachTargetHWND, GetWindowPID: windowPID, GetWindowRect: getWindowRect,
	SetDisplayAffinity: func(hwnd uintptr, mask uint32) bool {
		if procSetWindowDispAffinity.Find() != nil {
			return false
		}
		ok, _, _ := procSetWindowDispAffinity.Call(hwnd, uintptr(mask))
		return ok != 0
	},
}

const (
	eventObjectLocationChange = 0x800b
	wmObserveHighlight        = wmApp + 17
)

// This handle is disposable. Losing it never ends the session.
type highlightOverlay struct {
	hwnd       atomic.Uintptr
	shade      uintptr
	owner      uintptr
	initial    *uiSnapshot
	selector   TargetSelector
	hint       string
	cancelled  atomic.Bool
	first      chan error
	once       sync.Once
	frame      layeredSurface
	lastInfo   coachStepInfo
	lastDPI    int32
	lastQuiet  bool
	pulseStart time.Time
	lastStep   int
}

func (o *highlightOverlay) acknowledge(err error) {
	if o.first != nil {
		o.once.Do(func() { o.first <- err })
	}
}

func (o *highlightOverlay) waitForPaint(ctx context.Context, timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-o.first:
		return err
	case <-ctx.Done():
		o.dismiss()
		return ctx.Err()
	case <-timer.C:
		o.dismiss()
		return errUIAUnavailable
	}
}

func (o *highlightOverlay) dismiss() {
	o.acknowledge(errUIAUnavailable)
	o.cancelled.Store(true)
	if o.owner != 0 {
		postMsg(o.owner, wmObserveHighlight, 0, 0)
	} else if h := o.hwnd.Load(); h != 0 {
		postMsg(h, wmClose, 0, 0)
	}
}
func (o *highlightOverlay) hide() {
	if h := o.hwnd.Swap(0); h != 0 {
		procDestroyWindow.Call(h)
	}
	if o.shade != 0 {
		procDestroyWindow.Call(o.shade)
		o.shade = 0
	}
	o.frame.free()
	o.lastStep = 0
}
func overlayWindow() uintptr {
	style := uintptr(wsExLayered | wsExTransparent | wsExTopmost | wsExToolWindow | wsExNoActivate)
	h, _, _ := procCreateWindowExW.Call(style, uintptr(unsafe.Pointer(u16ptr("STATIC"))), 0, wsPopup, 0, 0, 1, 1, 0, 0, 0, 0)
	if h != 0 && !nativeOverlayHooks.SetDisplayAffinity(h, 0x11) {
		procDestroyWindow.Call(h)
		return 0
	}
	return h
}

func (o *highlightOverlay) paint(info coachStepInfo, dpi int32, quiet bool) bool {
	o.hide()
	r, m := info.TargetRect, info.MonitorRect
	if r.w() <= 0 || r.h() <= 0 {
		return false
	}
	pos, err := paintHighlightPhase(&o.frame, r, m, info.Hint, dpi, info.Warning, 0)
	if err != nil {
		o.frame.free()
		return false
	}
	h := overlayWindow()
	if h == 0 {
		o.frame.free()
		return false
	}
	o.hwnd.Store(h)
	if o.frame.commit(h, pos.X, pos.Y) != nil {
		o.hide()
		return false
	}
	o.lastInfo = info
	o.lastDPI = dpi
	o.lastQuiet = quiet
	o.pulseStart = time.Now()
	o.lastStep = 0
	if !quiet && int64(m.w())*int64(m.h()) <= 16<<20 {
		var shade layeredSurface
		defer shade.free()
		if shade.ensure(m.w(), m.h()) == nil {
			clear(shade.bits)
			// Soft slate dimming (~26.7%, premultiplied BGRA for #0F172A @ alpha 68)
			// with an open spotlight cutout around the target button.
			const shadeA = byte(68)
			const shadeB, shadeG, shadeR = byte(42 * 68 / 255), byte(23 * 68 / 255), byte(15 * 68 / 255)
			cutL, cutT, cutR, cutB := r.Left-5, r.Top-5, r.Right+5, r.Bottom+5
			mw := m.w()
			for y := m.Top; y < m.Bottom; y++ {
				rowOff := (y - m.Top) * mw
				inY := y >= cutT && y < cutB
				for x := m.Left; x < m.Right; x++ {
					if !inY || x < cutL || x >= cutR {
						idx := (rowOff + x - m.Left) * 4
						shade.bits[idx] = shadeB
						shade.bits[idx+1] = shadeG
						shade.bits[idx+2] = shadeR
						shade.bits[idx+3] = shadeA
					}
				}
			}
			o.shade = overlayWindow()
			if o.shade != 0 && shade.commit(o.shade, m.Left, m.Top) == nil {
				showWindow(o.shade, 4)
			}
		}
	}
	showWindow(h, 4)
	return true
}

const highlightPulsePeriod = 1200 * time.Millisecond

func (o *highlightOverlay) tickPulse(now time.Time, reducedMotion bool) {
	h := o.hwnd.Load()
	if h == 0 || o.lastQuiet || reducedMotion || o.pulseStart.IsZero() {
		return
	}
	elapsed := now.Sub(o.pulseStart)
	if elapsed < 0 {
		return
	}
	step := int(elapsed / (50 * time.Millisecond))
	if step == o.lastStep {
		return
	}
	o.lastStep = step
	phase := math.Mod(elapsed.Seconds(), highlightPulsePeriod.Seconds()) / highlightPulsePeriod.Seconds()
	pos, err := paintHighlightPhase(&o.frame, o.lastInfo.TargetRect, o.lastInfo.MonitorRect, o.lastInfo.Hint, o.lastDPI, o.lastInfo.Warning, phase)
	if err != nil {
		return
	}
	_ = o.frame.commit(h, pos.X, pos.Y)
}

func paintHighlight(surface *layeredSurface, r, mr rect, hint string, dpi int32, warning bool) (point, error) {
	return paintHighlightPhase(surface, r, mr, hint, dpi, warning, 0)
}

func paintHighlightPhase(surface *layeredSurface, r, mr rect, hint string, dpi int32, warning bool, phase float64) (point, error) {
	var pos point
	if r.w() <= 0 || r.h() <= 0 || r.w() > 16384 || r.h() > 16384 || r.Right <= mr.Left || r.Left >= mr.Right || r.Bottom <= mr.Top || r.Top >= mr.Bottom {
		return pos, errUIAUnavailable
	}
	phase = math.Mod(phase, 1.0)
	if phase < 0 {
		phase += 1.0
	}
	pulse := 0.5 - 0.5*math.Cos(2*math.Pi*phase)
	baseR, baseG, baseB := 57, 118, 211
	peakR, peakG, peakB := 98, 166, 250
	if warning {
		baseR, baseG, baseB = 196, 125, 20
		peakR, peakG, peakB = 242, 168, 38
	}
	red := baseR + int(math.Round(float64(peakR-baseR)*pulse))
	green := baseG + int(math.Round(float64(peakG-baseG)*pulse))
	blue := baseB + int(math.Round(float64(peakB-baseB)*pulse))
	scale := float64(max(dpi, 96)) / 96
	pad := int32(math.Ceil(14 * scale))
	pos = point{r.Left - pad, r.Top - pad}
	w, h := r.w()+2*pad, r.h()+2*pad
	if w <= 0 || h <= 0 || int64(w)*int64(h) > 16<<20 {
		return pos, errUIAUnavailable
	}
	if err := surface.ensure(w, h); err != nil {
		return pos, err
	}
	c := newAACanvas(int(w), int(h), aaColor{})
	// Expanding soft ripple ring (phase > 0) draws attention to the click area.
	if phase > 0.001 {
		ease := 1 - (1-phase)*(1-phase)
		grow := 3.0 + 8.0*ease
		rippleA := byte(math.Round(176 * (1 - phase) * (1 - phase)))
		if rippleA > 4 {
			c.strokeRoundRect(
				float64(r.Left-pos.X)-grow*scale,
				float64(r.Top-pos.Y)-grow*scale,
				float64(r.w())+2*grow*scale,
				float64(r.h())+2*grow*scale,
				(6+grow*0.35)*scale,
				2.4*scale,
				aaColor{rippleA, rippleA, rippleA},
			)
		}
	}
	glowOuter := byte(math.Round(32 + 56*pulse))
	glowMid := byte(math.Round(86 + 54*pulse))
	for _, stroke := range []struct {
		width float64
		ink   aaColor
	}{
		{8 + 3.5*pulse, aaColor{glowOuter, glowOuter, glowOuter}},
		{5 + 1.5*pulse, aaColor{glowMid, glowMid, glowMid}},
		{3 + 0.6*pulse, aaColor{255, 255, 255}},
	} {
		c.strokeRoundRect(float64(r.Left-pos.X-3), float64(r.Top-pos.Y-3), float64(r.w()+6), float64(r.h()+6), 6*scale, stroke.width*scale, stroke.ink)
	}
	// Convert coverage to premultiplied BGRA.
	for i := 0; i < len(c.bits); i += 4 {
		a := int(c.bits[i])
		surface.bits[i], surface.bits[i+1], surface.bits[i+2], surface.bits[i+3] = byte(blue*a/255), byte(green*a/255), byte(red*a/255), byte(a)
	}
	return pos, nil
}
