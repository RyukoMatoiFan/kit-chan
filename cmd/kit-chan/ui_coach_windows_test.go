//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestUIASafeCapture(t *testing.T) {
	s := sampleUI()
	if b, err := captureSafeWindowScreen(10, nil, true); err != errUIAUnavailable || b != nil {
		t.Fatal("missing snapshot accepted")
	}
	if b, err := captureSafeWindowScreen(11, s, true); err != errUIAUnavailable || b != nil {
		t.Fatal("wrong target accepted")
	}
	mr := rect{-4096, -100, 0, 28}
	img := image.NewRGBA(image.Rect(0, 0, 4096, 128))
	draw.Draw(img, img.Bounds(), image.White, image.Point{}, draw.Src)
	s.PasswordRects = []rect{{-4097, -100, -3968, 28}}
	data, err := encodeSafeFrame(img, mr, s, false)
	mustOK(t, err)
	if img.RGBAAt(127, 0) != (color.RGBA{A: 255}) || img.RGBAAt(128, 0).R != 255 {
		t.Fatal("mask not applied at native resolution")
	}
	out, err := jpeg.Decode(bytes.NewReader(data))
	mustOK(t, err)
	if out.Bounds().Dx() != 2048 {
		t.Fatal(out.Bounds())
	}
	if r, _, _, _ := out.At(32, 32).RGBA(); r > 1024 {
		t.Fatal("unmasked JPEG")
	}
	s.PasswordRects = []rect{{}}
	if b, err := encodeSafeFrame(img, mr, s, false); err != errUIAUnavailable || b != nil {
		t.Fatal("invalid mask accepted")
	}
}

func TestUIASetOfMarks(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 200, 40))
	mr := rect{-200, 10, 0, 50}
	els := []uiElement{
		{ID: 1, IsEnabled: true, Rect: rect{-200, 10, -165, 40}},
		{ID: 60, IsEnabled: true, Rect: rect{-160, 10, -125, 40}},
		{ID: 2, IsEnabled: true, IsPassword: true, Rect: rect{-120, 10, -85, 40}},
		{ID: 3, IsEnabled: true, IsOffscreen: true, Rect: rect{-80, 10, -45, 40}},
		{ID: 4, Rect: rect{-40, 10, 0, 40}},
	}
	drawSetOfMarks(img, mr, els)
	if img.RGBAAt(0, 0) != (color.RGBA{A: 255}) || img.RGBAAt(2, 2).R != 255 || img.RGBAAt(40+28, 2).R != 255 {
		t.Fatal("missing bracket or background")
	}
	for x := 80; x < 200; x++ {
		if img.RGBAAt(x, 0).A != 0 {
			t.Fatal("marked hidden or sensitive control")
		}
	}
}

func TestUIAToolDefs(t *testing.T) {
	defs := harnessUIToolDefs()
	if len(defs) != 3 {
		t.Fatal(len(defs))
	}
	for i, name := range []string{"inspect_active_window", "highlight_ui_element", "list_open_windows"} {
		d := defs[i]
		var schema struct {
			Type                 string
			Properties           map[string]json.RawMessage
			Required             []string
			AdditionalProperties *bool
		}
		mustOK(t, json.Unmarshal(d.Function.Parameters, &schema))
		if d.Type != "function" || d.Function.Name != name || schema.Type != "object" || schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Fatal(name)
		}
		if i == 2 && (len(schema.Properties) != 0 || len(schema.Required) != 0) {
			t.Fatal(name)
		}
		if i == 0 && (len(schema.Required) != 0 || schema.Properties["include_screenshot"] == nil || schema.Properties["window_id"] == nil) || i == 1 && (strings.Join(schema.Required, ",") != "snapshot_id,element_id" || schema.Properties["hint_text"] == nil) {
			t.Fatal(name)
		}
	}
	r := newFSAgentRunner(nil, nil)
	r.ui.pool = &uiaWorkerPool{Hooks: uiaHooks{Query: func(context.Context, uintptr) (*uiSnapshot, error) {
		s := sampleUI()
		s.CreatedAt = time.Now()
		s.Elements = append(s.Elements, uiElement{ID: 2, IsEnabled: true, IsPassword: true, Name: "sensitive"})
		return s, nil
	}}}
	call := toolCall{ID: "inspect", Function: toolFunction{Name: defs[0].Function.Name, Arguments: "{}"}}
	msg, err := r.Execute(context.Background(), call)
	mustOK(t, err)
	if !strings.Contains(msg.Content, `"snapshot_id":"s1"`) || strings.Contains(msg.Content, "sensitive") || msg.Image != nil {
		t.Fatal("unsafe or missing inspection")
	}
	call.Function = toolFunction{Name: defs[1].Function.Name, Arguments: `{"snapshot_id":"wrong","element_id":1}`}
	_, err = r.Execute(context.Background(), call)
	wantError(t, err, errUIAUnavailable)
	call.Function.Arguments = `{"snapshot_id":"s1","element_id":1,"click":true}`
	_, err = r.Execute(context.Background(), call)
	wantError(t, err, errToolArgs)
}

func TestUIACancelAndRecover(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	p := uiaWorkerPool{Hooks: uiaHooks{Query: func(context.Context, uintptr) (*uiSnapshot, error) {
		started <- struct{}{}
		<-release
		s := sampleUI()
		s.CreatedAt = time.Now()
		return s, nil
	}}}
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, err := p.Snapshot(ctx, 10); done <- err }()
		<-started
		cancel()
		wantError(t, <-done, errUIAUnavailable)
	}
	_, err := p.Snapshot(context.Background(), 10)
	wantError(t, err, errUIAUnavailable)
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		p.mu.Lock()
		n := p.stuck
		p.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stuck slots not reclaimed")
		}
		runtime.Gosched()
	}
	if p.cached("s1") != nil {
		t.Fatal("late result cached")
	}
	s, err := p.Snapshot(context.Background(), 10)
	mustOK(t, err)
	if p.cached("s1") != s {
		t.Fatal("snapshot missing")
	}
	wantError(t, validateSnapshot(s, s.CreatedAt.Add(-time.Nanosecond), 10, 20), errUIAUnavailable)
}

func TestUIANativeMTA(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 0)
	if int32(hr) < 0 {
		t.Fatalf("MTA: %x", hr)
	}
	defer procCoUninitialize.Call()
	var api, walker *uiaObject
	hr, _, _ = procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, 1, uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&api)))
	if int32(hr) != 0 || api == nil {
		t.Fatalf("CUIAutomation: %x", hr)
	}
	defer api.release()
	if !api.get(16, unsafe.Pointer(&walker)) || walker == nil {
		t.Fatal("RawViewWalker")
	}
	defer walker.release()
}

func TestOverlayNativeSurface(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var surface layeredSurface
	defer surface.free()
	pos, err := paintHighlight(&surface, rect{100, 100, 200, 150}, rect{0, 0, 800, 600}, "Нажми сюда", 96, false)
	mustOK(t, err)
	pixel := func(x, y int32) []byte { i := 4 * ((y-pos.Y)*surface.w + x - pos.X); return surface.bits[i : i+4] }
	if pixel(150, 120)[3] != 0 || !bytes.Equal(pixel(150, 97), []byte{211, 118, 57, 255}) {
		t.Fatal("expected transparent center and blue outline")
	}
	pos, err = paintHighlight(&surface, rect{100, 100, 200, 150}, rect{0, 0, 800, 600}, "click now", 96, true)
	mustOK(t, err)
	if !bytes.Equal(pixel(150, 97), []byte{20, 125, 196, 255}) {
		t.Fatal("expected amber warning outline")
	}
	pos, err = paintHighlightPhase(&surface, rect{100, 100, 200, 150}, rect{0, 0, 800, 600}, "pulse", 96, false, 0.45)
	mustOK(t, err)
	if pixel(150, 120)[3] != 0 || pixel(150, 97)[3] != 255 {
		t.Fatal("expected transparent center and solid pulsing border")
	}
	if pixel(150, 97)[2] <= 57 || pixel(150, 91)[3] == 0 {
		t.Fatalf("expected brighter pulse color and outer ripple glow, got ring=%v ripple=%v", pixel(150, 97), pixel(150, 91))
	}
}

func TestNavigationWindows(t *testing.T) {
	if !untrustedTool("list_open_windows") {
		t.Fatal("trusted window titles")
	}
	data := map[uintptr]windowInfo{
		10: {"winword.exe", "Draft " + testCard, "Default"},
		11: {"notepad.exe", "Notes", "Default"},
		16: {"browser.exe", "Сбербанк Онлайн", "Default"},
		12: {"KeePass.exe", "Vault", "Default"},
		13: {"pwsh.exe", "Console", "Default"},
		14: {"consent.exe", "UAC", "Winlogon"},
		15: {"WindowsTerminal.exe", "Shell", "Default"},
	}
	minimized := false
	focused, queries := 0, 0
	p := &uiaWorkerPool{Hooks: uiaHooks{
		EnumWindows: func() []uintptr { return []uintptr{16, 11, 12, 10, 13, 14, 15} },
		Window: func(h uintptr) (openWindowCandidate, bool) {
			info, ok := data[h]
			return openWindowCandidate{info: info, pid: 20, minimized: minimized}, ok
		},
		BringToFront: func(h uintptr, restore bool) error {
			if h != 10 || !restore {
				t.Error(h, restore)
			}
			focused++
			return nil
		},
		Query: func(_ context.Context, h uintptr) (*uiSnapshot, error) {
			queries++
			if h != 10 {
				t.Error(h)
			}
			s := sampleUI()
			s.CreatedAt = time.Now()
			return s, nil
		},
	}}
	u := &uiTools{pool: p}
	ctx := context.Background()
	list := safetyCall(t, "list_open_windows", map[string]string{})
	msg, err := u.Execute(ctx, list)
	mustOK(t, err)
	var result struct {
		Windows []map[string]any
		Hidden  int `json:"private_hidden_count"`
	}
	mustOK(t, json.Unmarshal([]byte(msg.Content), &result))
	if len(result.Windows) != 4 || result.Hidden != 3 || result.Windows[1]["window_id"] != "win_2" || result.Windows[1]["title"] != "Draft [redacted]" || result.Windows[1]["process"] != "winword.exe" {
		t.Fatal(msg.Content)
	}
	for _, h := range []uintptr{12, 14, 16} {
		info := data[h]
		if strings.Contains(msg.Content, info.Process) || strings.Contains(msg.Content, info.Title) {
			t.Fatal(msg.Content)
		}
	}
	inspect := safetyCall(t, "inspect_active_window", map[string]string{"window_id": "win_2"})
	msg, err = u.Execute(ctx, inspect)
	mustOK(t, err)
	if queries != 1 || !strings.Contains(msg.Content, "snapshot_id") {
		t.Fatal(msg.Content)
	}
	minimized = true
	msg, err = u.Execute(ctx, inspect)
	mustOK(t, err)
	if queries != 1 || !strings.Contains(msg.Content, "\"minimized\":true") || len(msg.localActions) != 1 || msg.localActions[0].kind != "focus_window" {
		t.Fatal(msg.Content)
	}
	e, d, _ := newLedger(t)
	fs := fsTools{ui: u, Engine: e}
	focus := safetyCall(t, "suggest_safe_action", map[string]any{"action": "focus_window", "window_id": "win_2", "execute": true, "label": "fake"})
	msg, err = fs.Execute(context.WithValue(ctx, navigationKey{}, &turnNavigation{}), focus)
	mustOK(t, err)
	if focused != 0 || len(msg.localActions) != 1 || msg.localActions[0].hwnd != 10 || msg.localActions[0].label == "fake" {
		t.Fatal(msg.Content)
	}
	c := chatWindow{runner: &agentRunner{engine: e, ui: u}, sessionID: "test"}
	orig, explore := shellOpenSettings, shellExplore
	defer func() { shellOpenSettings, shellExplore = orig, explore }()
	clicks := 0
	shellOpenSettings = func(_ uintptr, _ string) error { clicks++; return nil }
	shellExplore = shellOpenSettings
	c.entries = []entry{{kind: eKit}}
	for _, a := range []localAction{{kind: "settings", text: actionOpenSound}, {kind: "reveal", path: d}, msg.localActions[0]} {
		c.entries[0].choices = append(c.entries[0].choices, c.issueLocal(a))
	}
	choices := c.entries[0].choices
	for _, i := range []int{0, 1, 2, 0} {
		c.dispatchChoice(choices[i], nil)
	}
	if clicks != 3 || focused != 1 || len(c.entries[0].choices) != 3 {
		t.Fatal(clicks, focused)
	}
	data[10] = windowInfo{"1password.exe", "1Password", "Default"}
	_, err = u.Execute(ctx, inspect)
	wantError(t, err, errPrivacyBlocked)
	_, err = fs.Execute(ctx, focus)
	wantError(t, err, errPrivacyBlocked)
	c.dispatchChoice(choices[2], nil)
	if focused != 1 || queries != 1 {
		t.Fatal("private target")
	}
	delete(data, 10)
	_, err = u.Execute(ctx, inspect)
	wantError(t, err, errNoTargetWindow)
	_, err = u.Execute(ctx, list)
	mustOK(t, err)
	if len(u.windows) != 3 {
		t.Fatal("stale window")
	}
	for _, w := range u.windows {
		if w.hwnd == 10 {
			t.Fatal("stale window")
		}
	}
	c.clearLocal()
	for _, ch := range choices {
		if _, ok := c.consumeLocal(ch.Action); ok {
			t.Fatal("stale button")
		}
	}
}

func TestNavigationWindowRefresh(t *testing.T) {
	handles := make([]uintptr, 28)
	for i := range handles {
		handles[i] = uintptr(i + 1)
	}
	p := &uiaWorkerPool{Hooks: uiaHooks{
		EnumWindows: func() []uintptr { return handles },
		Window: func(h uintptr) (openWindowCandidate, bool) {
			name := "Editor"
			if h == 28 {
				name = "1Password"
			}
			return openWindowCandidate{info: windowInfo{"editor.exe", name, "Default"}, pid: 20}, true
		},
	}}
	r := newFSAgentRunner(nil, nil)
	r.ui.pool = p
	list := safetyCall(t, "list_open_windows", map[string]any{})
	done := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() {
			m, _, err := r.executeStep(context.Background(), 0, list)
			if err == nil && (strings.Count(m.Content, "\"window_id\"") != 25 || !strings.Contains(m.Content, "\"private_hidden_count\":1")) {
				t.Error(m.Content)
			}
			done <- err
		}()
	}
	for i := 0; i < 4; i++ {
		mustOK(t, <-done)
	}
	if len(r.ui.windows) != 25 {
		t.Fatal(len(r.ui.windows))
	}
	_, err := r.ui.lookupWindow("win_1")
	wantError(t, err, errNoTargetWindow)
}
