//go:build windows

package main

import (
	"bytes"
	"image"
	"image/png"
	"math"
	"testing"
	"time"
)

func TestSadSprite(t *testing.T) {
	const path = "assets/sprites/chibi_sad.png"
	if spriteFileNames[sprSad] != path {
		t.Fatalf("sprSad maps to %q", spriteFileNames[sprSad])
	}
	data, err := spriteFS.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 256, 256) {
		t.Fatalf("unexpected bounds %v", img.Bounds())
	}
	for _, p := range []image.Point{{0, 0}, {255, 0}, {0, 255}, {255, 255}} {
		if _, _, _, a := img.At(p.X, p.Y).RGBA(); a != 0 {
			t.Errorf("opaque corner %v", p)
		}
	}
	if _, _, _, a := img.At(128, 128).RGBA(); a != 0xffff {
		t.Fatal("expected opaque center")
	}
	lib := newSpriteLibrary(96)
	check := func(name string, got *dib, decode func([]byte) (*dib, error)) {
		t.Helper()
		want, err := decode(data)
		if err != nil {
			t.Fatal(err)
		}
		fallback, err := decode(artworkPNG)
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || got.W != want.W || got.H != want.H || !bytes.Equal(got.bits, want.bits) || bytes.Equal(got.bits, fallback.bits) {
			t.Errorf("%s did not load the sad sprite", name)
		}
	}
	check("getRaw", lib.getRaw(sprSad), loadRawSpriteDIB)
	check("get", lib.get(sprSad), func(data []byte) (*dib, error) {
		return loadMascotDIBForDPI(data, 96)
	})
}

func TestAnimSadPersistsUntilCleared(t *testing.T) {
	now := time.Date(2026, 5, 10, 8, 0, 0, 0, time.Local)
	var idle time.Duration
	e := newAnimEngine(animEnv{
		now:          func() time.Time { return now },
		isFullscreen: func() bool { return false },
		animEnabled:  func() bool { return true },
		userIdle:     func() time.Duration { return idle },
	})
	e.OnSad()
	first := e.Step()
	now = now.Add(2250 * time.Millisecond)
	f := e.Step()
	if first.Sprite != sprSad || f.Sprite != sprSad || f.NextDelayMs < 45 || f.NextDelayMs > 66 ||
		math.Abs(f.RotateDeg) < 1.5 || math.Abs(f.RotateDeg) > 2 || f.OffsetYF < 1 || f.OffsetYF > 2 ||
		f.ScaleY == first.ScaleY || f.OffsetYF == first.OffsetYF {
		t.Fatalf("expected gentle sad motion, got %+v then %+v", first, f)
	}
	e.OnClick()
	e.OnDragStart()
	if !e.IsSad() {
		t.Fatal("morning click or drag changed sad state")
	}
	e.OnDragEnd()
	for _, x := range []int32{50, 80, 50, 80, 50} {
		if e.OnMouseMove(x, 20, 128, 128) {
			t.Fatal("headpat interrupted sad state")
		}
	}
	now = now.Add(skitMaxInterval)
	for _, d := range []time.Duration{0, sleepIdleAfter} {
		idle = d
		if f := e.Step(); !e.IsSad() || f.Sprite != sprSad || f.BlendAlpha != 0 {
			t.Fatalf("idle activity interrupted sad state: %+v", f)
		}
	}
	e.speaking = true
	if e.Step().Sprite != sprSad {
		t.Fatal("speech hid sad sprite")
	}
	e.speaking = false
	idle = 0
	e.ClearSad()
	if e.Step().Sprite != sprIdle || e.state != animIdle || !e.nextBlinkAt.After(now) || !e.nextSkitAt.After(now) {
		t.Fatal("expected fresh idle timers")
	}
	e.OnSad()
	if !e.OnSend() || e.state != animWhaleHop {
		t.Fatal("send should start whale hop")
	}
	e.OnSad()
	if e.OnSend() || e.state != animIdle {
		t.Fatal("send during cooldown should restore idle")
	}
	for _, react := range []func(){e.OnReplyReady, e.OnRescueWave} {
		e.OnSad()
		react()
		e.ClearSad()
		if e.state != animHappy {
			t.Fatal("expected happy reaction to survive redundant clear")
		}
	}
}

func TestAnimSadPaused(t *testing.T) {
	for _, mode := range []string{"quiet", "fullscreen", "reduced motion"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Unix(0, 0)
			e := newAnimEngine(animEnv{
				now:          func() time.Time { return now },
				isQuiet:      func() bool { return mode == "quiet" },
				isFullscreen: func() bool { return mode == "fullscreen" },
				animEnabled:  func() bool { return mode != "reduced motion" },
			})
			for _, clear := range []func(){e.ClearSad, func() { e.OnSend() }, e.OnReplyReady, e.OnRescueWave} {
				e.OnSad()
				f := e.Step()
				now = now.Add(time.Second)
				if f.Sprite != sprSad || f.NextDelayMs < 3000 || f.RotateDeg != 0 || f.OffsetYF != 0 ||
					f.ScaleX != 1 || f.ScaleY != 1 || e.Step() != f || !e.IsSad() {
					t.Fatalf("expected static sad frame, got %+v", f)
				}
				clear()
				if e.state != animIdle || e.Step().Sprite != sprIdle {
					t.Fatal("expected paused idle after clearing sad state")
				}
			}
		})
	}
}

func TestAnimWhaleCooldownAndHeadBubble(t *testing.T) {
	now := time.Date(2026, 5, 10, 14, 0, 0, 0, time.Local)
	roll := 0.01 // triggers 8% head bubble
	eng := newAnimEngine(animEnv{
		now:           func() time.Time { return now },
		isFullscreen:  func() bool { return false },
		animEnabled:   func() bool { return true },
		userIdle:      func() time.Duration { return 0 },
		isChatVisible: func() bool { return false },
		isQuiet:       func() bool { return false },
		randFloat:     func() float64 { return roll },
	})

	if !eng.OnSend() {
		t.Fatal("first OnSend should trigger whale hop")
	}
	// Immediate second OnSend must respect 20s cooldown.
	if eng.OnSend() {
		t.Fatal("second OnSend within 20s cooldown must not trigger")
	}

	// Morph-in phase uses whale_morph in-between + translucent aqua splash veil.
	now = now.Add(560 * time.Millisecond)
	f := eng.Step()
	if f.Sprite != sprWhaleMorph || !f.ShowBubbles || !f.ShowSplash {
		t.Fatalf("morph-in frame = %+v, want sprWhaleMorph + bubbles + splash", f)
	}

	// Mid-hop ascent uses whale_hop.
	now = now.Add(240 * time.Millisecond) // 800ms total
	f = eng.Step()
	if f.Sprite != sprWhaleHop || !f.ShowBubbles {
		t.Fatalf("mid-hop frame = %+v, want sprWhaleHop + bubbles", f)
	}

	// Glide/descent uses whale_swim in-between.
	now = now.Add(550 * time.Millisecond) // 1350ms total
	f = eng.Step()
	if f.Sprite != sprWhaleSwim || !f.ShowBubbles {
		t.Fatalf("swim-glide frame = %+v, want sprWhaleSwim + bubbles", f)
	}

	// Finish hop -> enters head bubble state because roll < 0.08.
	now = now.Add(950 * time.Millisecond) // 2300ms total (> 2250ms)
	f = eng.Step()
	if !f.ShowHeadBub {
		t.Fatalf("expected post-whale head bubble, got %+v", f)
	}

	// After 21s cooldown, OnSend triggers again.
	now = now.Add(21 * time.Second)
	if !eng.OnSend() {
		t.Fatal("OnSend after 20s cooldown should succeed")
	}
}

func TestAnimFullscreenAndQuietAutoPause(t *testing.T) {
	now := time.Date(2026, 5, 10, 14, 0, 0, 0, time.Local)
	fullscreen := true
	quiet := false
	eng := newAnimEngine(animEnv{
		now:           func() time.Time { return now },
		isFullscreen:  func() bool { return fullscreen },
		animEnabled:   func() bool { return true },
		userIdle:      func() time.Duration { return 0 },
		isChatVisible: func() bool { return false },
		isQuiet:       func() bool { return quiet },
		randFloat:     func() float64 { return 0.5 },
	})

	if eng.OnSend() {
		t.Fatal("fullscreen must block whale hop")
	}
	f := eng.Step()
	if f.Sprite != sprIdle || f.NextDelayMs < 4000 {
		t.Fatalf("fullscreen frame should stay idle with long timer: %+v", f)
	}

	fullscreen = false
	quiet = true
	if eng.OnSend() {
		t.Fatal("quiet mode must block whale hop")
	}
}

func TestAnimSleepWakeAndHeadpat(t *testing.T) {
	now := time.Date(2026, 5, 10, 14, 0, 0, 0, time.Local)
	idle := 20 * time.Minute
	eng := newAnimEngine(animEnv{
		now:           func() time.Time { return now },
		isFullscreen:  func() bool { return false },
		animEnabled:   func() bool { return true },
		userIdle:      func() time.Duration { return idle },
		isChatVisible: func() bool { return false },
		isQuiet:       func() bool { return false },
		randFloat:     func() float64 { return 0.5 },
	})

	// User idle >15m -> sleep with Zzz.
	f := eng.Step()
	if f.Sprite != sprSleep || !f.ShowZzz {
		t.Fatalf("expected sleep state, got %+v", f)
	}

	// User returns -> wake transition.
	idle = time.Second
	f = eng.Step()
	if f.Sprite != sprHappy {
		t.Fatalf("expected wake happy transition, got %+v", f)
	}
	now = now.Add(2 * time.Second)
	eng.Step()

	// Secret headpat: 3 direction reversals across top 45% within 1.5s.
	xs := []int32{40, 70, 40, 70, 40}
	triggered := false
	for _, x := range xs {
		now = now.Add(150 * time.Millisecond)
		if eng.OnMouseMove(x, 20, 136, 136) {
			triggered = true
		}
	}
	if !triggered {
		t.Fatal("secret headpat did not trigger")
	}
	f = eng.Step()
	if f.Sprite != sprBlink || !f.ShowHeart {
		t.Fatalf("petting frame = %+v, want sprBlink + heart", f)
	}
}

func TestAnimEdgeCases(t *testing.T) {
	now := time.Date(2026, 5, 10, 14, 0, 0, 0, time.Local)
	quiet := false
	eng := newAnimEngine(animEnv{
		now:           func() time.Time { return now },
		isFullscreen:  func() bool { return false },
		animEnabled:   func() bool { return true },
		userIdle:      func() time.Duration { return 0 },
		isChatVisible: func() bool { return false },
		isQuiet:       func() bool { return quiet },
		randFloat:     func() float64 { return 0.5 },
	})

	// 1. Drag end while quiet must clear animSurprised back to animIdle.
	eng.OnDragStart()
	if eng.state != animSurprised {
		t.Fatalf("expected animSurprised, got %v", eng.state)
	}
	quiet = true
	eng.OnDragEnd()
	quiet = false
	if eng.state != animIdle {
		t.Fatalf("OnDragEnd while paused left state = %v, want animIdle", eng.state)
	}

	// 2. Interrupting a skit must reschedule nextSkitAt into the future.
	now = eng.nextSkitAt.Add(time.Second)
	eng.Step() // enters skit
	if eng.state != animBubbleSkit && eng.state != animNodOffSkit {
		t.Fatalf("expected skit state, got %v", eng.state)
	}
	eng.OnReplyReady()
	if !eng.nextSkitAt.After(now) {
		t.Fatalf("nextSkitAt=%v was not rescheduled past %v after skit interruption", eng.nextSkitAt, now)
	}

	// 3. First mouse coord initializes petLastX without counting a phantom move from 0.
	eng2 := newAnimEngine(animEnv{
		now:           func() time.Time { return now },
		isFullscreen:  func() bool { return false },
		animEnabled:   func() bool { return true },
		userIdle:      func() time.Duration { return 0 },
		isChatVisible: func() bool { return false },
		isQuiet:       func() bool { return false },
		randFloat:     func() float64 { return 0.5 },
	})
	for _, x := range []int32{60, 40, 60, 40} {
		now = now.Add(100 * time.Millisecond)
		if eng2.OnMouseMove(x, 20, 136, 136) {
			t.Fatal("only 2 real reversals should not trigger headpat")
		}
	}

	// 4. Leaving window clears partial headpat history.
	eng2.OnMouseLeave()
	now = now.Add(100 * time.Millisecond)
	if eng2.OnMouseMove(80, 20, 136, 136) {
		t.Fatal("OnMouseLeave must reset partial headpat history")
	}
}

func TestAnimSmoothInBetweensAndBlendedCompose(t *testing.T) {
	// Verify all 10 embedded sprites decode cleanly at 96 DPI.
	lib := newSpriteLibrary(96)
	all := []spriteKind{
		sprIdle, sprHalfBlink, sprBlink, sprHappy, sprHappy2,
		sprSleep, sprSurprised, sprWhaleMorph, sprWhaleHop, sprWhaleSwim,
	}
	for _, k := range all {
		d := lib.get(k)
		if d == nil || d.W <= 0 || d.H <= 0 {
			t.Fatalf("sprite %v failed to decode", k)
		}
	}

	// Verify blink visits half-blink in-between and smooth cross-fade.
	now := time.Date(2026, 5, 10, 14, 0, 0, 0, time.Local)
	eng := newAnimEngine(animEnv{
		now:           func() time.Time { return now },
		isFullscreen:  func() bool { return false },
		animEnabled:   func() bool { return true },
		userIdle:      func() time.Duration { return 0 },
		isChatVisible: func() bool { return false },
		isQuiet:       func() bool { return false },
		randFloat:     func() float64 { return 0.5 },
	})
	// Verify gentle idle breathing & micro-sway are active (never static while awake).
	now = now.Add(1050 * time.Millisecond)
	idleF := eng.Step()
	if idleF.Sprite != sprIdle || idleF.NextDelayMs > 100 || (idleF.ScaleY == 1.0 && idleF.RotateDeg == 0) {
		t.Fatalf("idle breathing frame = %+v, want subtle breath/sway + <=100ms timer", idleF)
	}

	now = eng.nextBlinkAt.Add(time.Millisecond)
	f := eng.Step()
	if f.Sprite != sprIdle || f.BlendSprite != sprHalfBlink {
		t.Fatalf("blink start = %+v, want idle->halfblink", f)
	}
	now = now.Add(100 * time.Millisecond)
	f = eng.Step()
	if f.Sprite != sprHalfBlink || f.BlendSprite != sprBlink || f.BlendAlpha <= 0 || f.BlendAlpha >= 1 {
		t.Fatalf("blink mid = %+v, want halfblink->blink crossfade", f)
	}

	// Verify happy bounce reaches happy_2 peak with tilt.
	eng.OnReplyReady()
	now = now.Add(580 * time.Millisecond)
	f = eng.Step()
	if f.Sprite != sprHappy || f.BlendSprite != sprHappy2 || f.BlendAlpha < 0.5 || f.RotateDeg == 0 {
		t.Fatalf("happy peak = %+v, want happy->happy_2 crossfade + tilt", f)
	}

	// Verify C1 motion continuity across the full 2250ms whale transformation (zero jumps!).
	now = now.Add(30 * time.Second)
	if !eng.OnSend() {
		t.Fatal("OnSend should trigger whale hop")
	}
	prev := eng.Step()
	for ms := 10; ms <= 2240; ms += 10 {
		now = now.Add(10 * time.Millisecond)
		cur := eng.Step()
		if cur.AnchorY != prev.AnchorY {
			t.Fatalf("AnchorY jumped at %dms: %.3f -> %.3f", ms, prev.AnchorY, cur.AnchorY)
		}
		if d := cur.OffsetYF - prev.OffsetYF; d > 1.2 || d < -1.2 {
			t.Fatalf("OffsetYF jump at %dms: %.3f -> %.3f", ms, prev.OffsetYF, cur.OffsetYF)
		}
		if d := cur.ScaleX - prev.ScaleX; d > 0.025 || d < -0.025 {
			t.Fatalf("ScaleX jump at %dms: %.3f -> %.3f", ms, prev.ScaleX, cur.ScaleX)
		}
		if d := cur.ScaleY - prev.ScaleY; d > 0.025 || d < -0.025 {
			t.Fatalf("ScaleY jump at %dms: %.3f -> %.3f", ms, prev.ScaleY, cur.ScaleY)
		}
		if d := cur.RotateDeg - prev.RotateDeg; d > 1.0 || d < -1.0 {
			t.Fatalf("RotateDeg jump at %dms: %.3f -> %.3f", ms, prev.RotateDeg, cur.RotateDeg)
		}
		prev = cur
	}

	// Verify bilinear + rotation + cross-fade + water-splash compositor produces valid premultiplied BGRA.
	s0 := lib.get(sprIdle)
	s1 := lib.get(sprWhaleMorph)
	dst := make([]byte, int(s0.W)*int(s0.H)*4)
	composeAnimFrameBlended(dst, int(s0.W), int(s0.H), s0, s1, animFrame{
		Sprite:      sprIdle,
		BlendSprite: sprWhaleMorph,
		BlendAlpha:  0.5,
		OffsetXF:    1.5,
		OffsetYF:    -6.25,
		ScaleX:      1.08,
		ScaleY:      0.93,
		RotateDeg:   7.5,
		AnchorY:     0.62,
		ShowBubbles: true,
		BubbleT:     0.4,
		ShowSplash:  true,
		SplashT:     0.5,
		SplashY:     0.55,
	})
	nonZero := 0
	for i := 0; i < len(dst); i += 4 {
		b, g, r, a := dst[i], dst[i+1], dst[i+2], dst[i+3]
		if b > a || g > a || r > a {
			t.Fatalf("invalid premultiplied pixel at %d: BGRA=(%d,%d,%d,%d)", i, b, g, r, a)
		}
		if a >= 20 {
			nonZero++
		}
	}
	if nonZero < 500 {
		t.Fatalf("expected rendered sprite pixels, got only %d opaque pixels", nonZero)
	}
}

func laplacianEnergyBGRA(bits []byte, w, h int) float64 {
	luma := func(x, y int) float64 {
		i := (y*w + x) * 4
		return 0.114*float64(bits[i+0]) + 0.587*float64(bits[i+1]) + 0.299*float64(bits[i+2])
	}
	var sum float64
	for y := 1; y < h-1; y++ {
		for x := 1; x < w-1; x++ {
			if bits[(y*w+x)*4+3] < 200 {
				continue
			}
			lap := 4*luma(x, y) - luma(x-1, y) - luma(x+1, y) - luma(x, y-1) - luma(x, y+1)
			sum += lap * lap
		}
	}
	return sum
}

func TestSinglePassCatmullRomSharpnessAndHitPad(t *testing.T) {
	lib := newSpriteLibrary(96)
	rawIdle := lib.getRaw(sprIdle)
	if rawIdle == nil || rawIdle.W != 256 || rawIdle.H != 256 {
		t.Fatalf("expected raw 256x256 sprite, got %+v", rawIdle)
	}
	hitRef := lib.get(sprIdle)
	w, h := int(hitRef.W), int(hitRef.H)
	_, padPx := mascotDimensionsForDPI(96)

	breath := animFrame{
		Sprite:    sprIdle,
		OffsetYF:  -0.75,
		ScaleX:    0.992,
		ScaleY:    1.013,
		RotateDeg: 0.92,
		AnchorY:   0.85,
	}

	// Single-pass Catmull-Rom directly from 256x256 raw sprite.
	dstSingle := make([]byte, w*h*4)
	t0 := time.Now()
	composeAnimFrameFromRaw(dstSingle, w, h, padPx, rawIdle, nil, hitRef, breath)
	elapsed := time.Since(t0)

	// Baseline double-pass bilinear (downsampled 210x210 -> bilinear again).
	dstDouble := make([]byte, w*h*4)
	sw, sh := w, h
	cx, cy := float64(w)*0.5, float64(h)*0.85
	rad := breath.RotateDeg * 3.141592653589793 / 180.0
	cosR, sinR := 0.999871, 0.016056
	_ = rad
	m00, m01 := cosR/breath.ScaleX, sinR/breath.ScaleX
	m10, m11 := -sinR/breath.ScaleY, cosR/breath.ScaleY
	for y := 0; y < h; y++ {
		dy := float64(y) - (cy + breath.OffsetYF)
		fx := -cx*m00 + dy*m01 + cx
		fy := -cx*m10 + dy*m11 + cy
		for x := 0; x < w; x++ {
			b0, g0, r0, a0 := sampleBilinearPremul(hitRef.bits, sw, sh, fx, fy)
			if a0 >= 0.5 {
				di := (y*w + x) * 4
				a8 := uint8(a0 + 0.5)
				if b0 > float64(a8) {
					b0 = float64(a8)
				}
				if g0 > float64(a8) {
					g0 = float64(a8)
				}
				if r0 > float64(a8) {
					r0 = float64(a8)
				}
				dstDouble[di+0] = uint8(b0 + 0.5)
				dstDouble[di+1] = uint8(g0 + 0.5)
				dstDouble[di+2] = uint8(r0 + 0.5)
				dstDouble[di+3] = a8
			}
			fx += m00
			fy += m10
		}
	}

	sharpSingle := laplacianEnergyBGRA(dstSingle, w, h)
	sharpDouble := laplacianEnergyBGRA(dstDouble, w, h)
	t.Logf("sharpness: single-pass Catmull-Rom=%.0f vs double-pass bilinear=%.0f (ratio=%.2fx, frame=%v)",
		sharpSingle, sharpDouble, sharpSingle/sharpDouble, elapsed)
	if sharpSingle <= sharpDouble*1.15 {
		t.Fatalf("expected single-pass Catmull-Rom to be clearly sharper: single=%.0f double=%.0f", sharpSingle, sharpDouble)
	}

	// Verify premultiplied invariant and preserved alpha=1 hit-test pad.
	hitPadCount := 0
	for i := 0; i < len(dstSingle); i += 4 {
		b, g, r, a := dstSingle[i], dstSingle[i+1], dstSingle[i+2], dstSingle[i+3]
		if b > a || g > a || r > a {
			t.Fatalf("invalid premultiplied pixel at %d: BGRA=(%d,%d,%d,%d)", i, b, g, r, a)
		}
		if a == 1 && b == 0 && g == 0 && r == 0 {
			hitPadCount++
		}
	}
	if hitPadCount < 500 {
		t.Fatalf("expected preserved alpha=1 hit-test padding, got only %d pixels", hitPadCount)
	}
}
