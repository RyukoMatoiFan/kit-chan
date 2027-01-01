package main

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"runtime"
	"strings"
	"unsafe"
)

func windowAnchor(h uintptr) WindowAnchor {
	pid := windowPID(h)
	a := WindowAnchor{FrameHWND: h, FramePID: pid, ContentPID: pid}
	if strings.EqualFold(filepath.Base(windowProcessName(h)), "ApplicationFrameHost.exe") {
		a.ContentPID = 0
		child, _, _ := user32.NewProc("FindWindowExW").Call(h, 0, uintptr(unsafe.Pointer(u16ptr("Windows.UI.Core.CoreWindow"))), 0)
		if child != 0 && windowPID(child) != 0 {
			a.ContentHWND = child
			a.ContentPID = windowPID(child)
		}
	}
	return a
}

func selectorFor(el uiElement, verified bool) TargetSelector {
	sel := TargetSelector{AutomationId: el.AutomationId, ControlType: el.ControlType, NameAny: []string{el.Name}, Ancestors: el.Ancestors, OCRText: []string{el.Name}, ActionHint: "click", runtimeID: el.RuntimeID, verifiedOnly: verified}
	switch el.ControlType {
	case "Slider":
		sel.ActionHint = "slide"
	case "CheckBox", "RadioButton":
		sel.ActionHint = "toggle"
	}
	return sel
}

func nameScore(s string, names []string) int {
	s = strings.ToLower(strings.TrimSpace(s))
	best := 0
	for _, name := range names {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		if s == name {
			return 4
		}
		if strings.Contains(s, name) {
			best = 1
		}
	}
	return best
}

func resolveElements(sel TargetSelector, els []uiElement) (uiElement, CoachState) {
	named := false
	for _, name := range sel.NameAny {
		if strings.TrimSpace(name) != "" {
			named = true
			break
		}
	}
	var winner uiElement
	best, tied := 0, false
	for _, el := range els {
		if !el.IsEnabled || el.IsOffscreen || el.IsPassword || el.Rect.w() <= 0 || el.Rect.h() <= 0 || sel.verifiedOnly && !verifiedHighlight(el) {
			continue
		}
		if sel.ControlType != "" && sel.ControlType != el.ControlType {
			continue
		}
		score := nameScore(el.Name, sel.NameAny)
		if sel.runtimeID != "" && sel.runtimeID != el.RuntimeID && named && score != 4 {
			continue
		}
		if sel.runtimeID != "" && sel.runtimeID == el.RuntimeID {
			if named && score == 0 {
				if controlRisk(el.Name) == riskBlock {
					return uiElement{}, CoachBlocked
				}
				continue
			}
			score += 32
		}
		if sel.AutomationId != "" && sel.AutomationId == el.AutomationId {
			score += 16
		}
		if score == 0 {
			continue
		}
		for _, a := range el.Ancestors {
			if nameScore(a, sel.Ancestors) > 0 {
				score++
			}
		}
		if score > best {
			best, winner, tied = score, el, false
		} else if score == best {
			tied = true
		}
	}
	if best == 0 {
		return uiElement{}, CoachTargetLost
	}
	if tied {
		return uiElement{}, CoachAmbiguous
	}
	if controlRisk(winner.Name) == riskBlock {
		return uiElement{}, CoachBlocked
	}
	return winner, CoachShowing
}

type coachResult struct {
	crashNote  string
	generation uint64
	state      CoachState
	snapshot   *uiSnapshot
	element    uiElement
	facts      pcDiagSummary
	probeOnly  bool
	err        error
}

func resolveCoach(ctx context.Context, pool *uiaWorkerPool, h uintptr, sel TargetSelector, anchor WindowAnchor) (*uiSnapshot, uiElement, CoachState, error) {
	snap, err := pool.Snapshot(ctx, h)
	if err == errUIPI {
		return nil, uiElement{}, CoachTextFallback, err
	}
	if err != nil || snap == nil || anchor.FrameHWND != 0 && snap.Anchor != anchor {
		return nil, uiElement{}, CoachTargetLost, nil
	}
	el, state := resolveElements(sel, snap.Elements)
	if state != CoachTargetLost || sel.verifiedOnly || len(sel.OCRText) == 0 {
		return snap, el, state, nil
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	restore, err := physicalPixels()
	if err != nil {
		return nil, uiElement{}, CoachTextFallback, nil
	}
	defer restore()
	mr := targetMonitorRect(h)
	if activeHWND() != h || ctx.Err() != nil {
		return nil, uiElement{}, CoachTextFallback, nil
	}
	data, err := captureSafeWindowScreen(h, snap, false)
	if err != nil {
		return nil, uiElement{}, CoachTextFallback, nil
	}
	els, err := maskedWords(data, intersectRect(snap.WindowRect, mr), snap.WindowRect)
	if err == noOCRLanguages {
		return nil, uiElement{}, CoachTextFallback, err
	}
	if ctx.Err() != nil || activeHWND() != h || guardSnapshot(snap, mr) != nil {
		return nil, uiElement{}, CoachTargetLost, nil
	}
	el, state = resolveElements(TargetSelector{NameAny: sel.OCRText}, els)
	if state == CoachTargetLost {
		state = CoachTextFallback
	}
	return snap, el, state, nil
}

func maskedWords(data []byte, mr, r rect) ([]uiElement, error) {
	im, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil
	}
	b := im.Bounds()
	if mr.w() <= 0 || mr.h() <= 0 || b.Dx() <= 0 || b.Dy() <= 0 {
		return nil, nil
	}
	x := func(n int32) int { return int(n-mr.Left) * b.Dx() / int(mr.w()) }
	y := func(n int32) int { return int(n-mr.Top) * b.Dy() / int(mr.h()) }
	crop := image.Rect(x(r.Left), y(r.Top), x(r.Right), y(r.Bottom)).Intersect(b)
	if crop.Empty() {
		return nil, nil
	}
	var buf bytes.Buffer
	sub, ok := im.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok || png.Encode(&buf, sub.SubImage(crop)) != nil {
		return nil, nil
	}
	words, err := recognizeMasked(buf.Bytes(), i18n.Language())
	if err != nil {
		return nil, err
	}
	sx := func(n int32) int32 { return mr.Left + int32((crop.Min.X+int(n))*int(mr.w())/b.Dx()) }
	sy := func(n int32) int32 { return mr.Top + int32((crop.Min.Y+int(n))*int(mr.h())/b.Dy()) }
	var els []uiElement
	for _, w := range words {
		p := w.Rect
		box := rect{sx(p.Left), sy(p.Top), sx(p.Right), sy(p.Bottom)}
		if len(els) == 0 || els[len(els)-1].ID != w.Line {
			els = append(els, uiElement{ID: w.Line, Name: w.Text, Rect: box, IsEnabled: true})
		} else {
			e := &els[len(els)-1]
			e.Name += " " + w.Text
			e.Rect = rect{min(e.Rect.Left, box.Left), min(e.Rect.Top, box.Top), max(e.Rect.Right, box.Right), max(e.Rect.Bottom, box.Bottom)}
		}
	}
	return els, nil
}
