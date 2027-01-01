package main

func panelCapacity(space, row, nav int32, n int) int {
	size := max(1, min(5, int(space/row)))
	if n > size {
		size = max(1, min(5, int((space-nav)/row)))
	}
	return size
}

var saveWelcomeDC = gdi32.NewProc("SaveDC")
var restoreWelcomeDC = gdi32.NewProc("RestoreDC")
var clipWelcomeDC = gdi32.NewProc("IntersectClipRect")

func (c *chatWindow) positionWelcome() {
	v := c.welcomeView
	c.welcome = c.computeWelcomeLayout(v.Left, v.Top-c.welcomeOffset, v.w())
	if extra := min(c.welcomeOffset, v.Bottom-c.welcome.bounds.Bottom); extra > 0 {
		c.welcomeOffset -= extra
		c.welcome = c.computeWelcomeLayout(v.Left, v.Top-c.welcomeOffset, v.w())
	}
}
func (c *chatWindow) scrollWelcome(d int32) {
	c.welcomeOffset = max(0, c.welcomeOffset+d)
	c.positionWelcome()
	invalidate(c.hwnd)
}

type canvasTarget struct {
	area          rect
	entry, choice int
}

const (
	speechTarget = -1
	undoTarget   = -2
)

func (c *chatWindow) targets(h uintptr) (a []canvasTarget) {
	if h == c.hwnd && c.welcomeCanvasVisible() {
		if c.historyStore != nil {
			for _, it := range c.welcome.topics {
				a = append(a, canvasTarget{it.hitRect, -1, it.id})
			}
		}
		for _, it := range c.welcome.items {
			a = append(a, canvasTarget{it.hitRect, -1, it.id})
		}
		if it := c.welcome.intro; it.id != 0 {
			a = append(a, canvasTarget{it.hitRect, -1, it.id})
		}
	} else if h == c.hTranscript && c.transcript != nil {
		for i, b := range c.transcript.layout.bubbles {
			if i >= len(c.entries) {
				break
			}
			if b.undoRect.w() > 0 {
				a = append(a, canvasTarget{b.undoRect, i, undoTarget})
			}
			for j, r := range b.choiceRects {
				a = append(a, canvasTarget{r, i, j})
			}
			if b.speechRect.w() > 0 {
				a = append(a, canvasTarget{b.speechRect, i, speechTarget})
			}
		}
	}
	return
}
func (c *chatWindow) activateTarget(t canvasTarget) {
	if t.entry < 0 {
		c.onWelcomeClick(t.choice)
		return
	}
	if t.entry >= len(c.entries) {
		return
	}
	e := c.entries[t.entry]
	switch t.choice {
	case speechTarget:
		c.speakEntry(t.entry)
	case undoTarget:
		if e.turn != nil && c.transcript.onUndoTurn != nil {
			c.transcript.onUndoTurn(e.turn)
		}
	default:
		if t.choice < len(e.choices) {
			c.onChoiceClick(e.choices[t.choice])
		}
	}
}
func (c *chatWindow) focusTarget(h uintptr, a []canvasTarget, i int) {
	c.kbdNav = true
	c.canvasIndex = i
	setFocus(h)
	c.folderFocus = ""
	if i >= 0 && i < len(a) && a[i].entry >= 0 {
		t := a[i]
		if e := c.entries[t.entry]; e.folderGrant != nil && t.choice >= 0 && t.choice < len(e.choices) {
			c.folderFocus = e.choices[t.choice].Action
		}
	}
	if i >= 0 && i < len(a) {
		v := c.welcomeView
		if h == c.hTranscript {
			v.Top = c.transcript.scrollY
			v.Bottom = v.Top + c.transcript.viewportH
		}
		r := a[i].area
		delta := max(0, r.Bottom-v.Bottom) + min(0, r.Top-v.Top)
		if h == c.hTranscript {
			c.transcript.scroll(v.Top + delta)
		} else {
			c.scrollWelcome(delta)
		}
	}
	invalidate(h)
}
func (c *chatWindow) canvasKey(h, k uintptr, back bool) bool {
	if h != c.hwnd && h != c.hTranscript && k != vkTab {
		if _, button := c.btnKind[h]; !button || k < 0x25 || k > 0x28 {
			return false
		}
		back = k <= 0x26
		k = vkTab
	}
	a := c.targets(h)
	i := c.canvasIndex
	switch k {
	case vkReturn, 32:
		if i < 0 || i >= len(a) {
			return false
		}
		t := a[i]
		if t.entry >= 0 && t.entry < len(c.entries) {
			e := c.entries[t.entry]
			if e.folderGrant != nil && (!c.kbdNav || t.choice < 0 || t.choice >= len(e.choices) || c.folderFocus != e.choices[t.choice].Action) {
				return true
			}
		}
		c.activateTarget(t)
		if getFocus() == c.hwnd && !c.welcomeCanvasVisible() {
			c.focusActiveControl()
		}
		return true
	case 0x25, 0x26, 0x27, 0x28:
		if len(a) == 0 {
			return false
		}
		back = k <= 0x26
	case vkTab:
	default:
		return false
	}
	step := 1
	if back {
		step = -1
	}
	if i+step >= 0 && i+step < len(a) {
		c.focusTarget(h, a, i+step)
		return true
	}
	if k != vkTab {
		c.focusTarget(h, a, (i+step+len(a))%len(a))
		return true
	}
	prev := uintptr(0)
	if back {
		prev = 1
	}
	current := h
	if current == c.hwnd {
		current = 0
	}
	next, _, _ := bubbleGetNextDlgTabItem.Call(c.hwnd, current, prev)
	if c.welcomeCanvasVisible() && current != 0 {
		first, _, _ := bubbleGetNextDlgTabItem.Call(c.hwnd, 0, prev)
		if first == next {
			next = c.hwnd
		}
	}
	if next != 0 {
		a = c.targets(next)
		j := 0
		if back {
			j = len(a) - 1
		}
		c.focusTarget(next, a, j)
	}
	return true
}

func (c *chatWindow) drawCanvasFocus(h, dc uintptr, offset int32) {
	if !c.kbdNav || getFocus() != h {
		return
	}
	a := c.targets(h)
	if c.canvasIndex < 0 || c.canvasIndex >= len(a) {
		return
	}
	r := a[c.canvasIndex].area
	r.Top -= offset
	r.Bottom -= offset
	radius := float64(uiMetrics.R8)
	filled := false
	target := a[c.canvasIndex]
	if h == c.hTranscript && target.entry >= 0 {
		b := c.transcript.layout.bubbles[target.entry]
		if target.choice >= 0 {
			k := b.choiceKinds[target.choice]
			filled = choiceColors[k].text == uiPalette.surfaceRaised
			if k != choiceFolderCheck && k != choiceFolderAllow {
				radius = float64(r.h()) * 48 / float64(c.dpi)
			}
		} else if target.choice == undoTarget {
			radius = float64(r.h()) * 48 / float64(c.dpi)
		}
	}
	c.drawFocusRing(dc, r, radius, c.dpi, filled)
}
