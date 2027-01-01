//go:build windows

package main

import (
	"embed"
	"math"
	"math/rand"
	"sync"
	"time"
	"unsafe"
)

//go:embed assets/sprites/*.png
var spriteFS embed.FS

type spriteKind int

const (
	sprIdle spriteKind = iota
	sprBlink
	sprHappy
	sprSleep
	sprSurprised
	sprWhaleHop
	sprHalfBlink
	sprHappy2
	sprWhaleMorph
	sprWhaleSwim
	sprSad
)

var spriteFileNames = map[spriteKind]string{
	sprIdle:       "assets/sprites/chibi_idle.png",
	sprBlink:      "assets/sprites/chibi_blink.png",
	sprHappy:      "assets/sprites/chibi_happy.png",
	sprSleep:      "assets/sprites/chibi_sleep.png",
	sprSurprised:  "assets/sprites/chibi_surprised.png",
	sprWhaleHop:   "assets/sprites/whale_hop.png",
	sprHalfBlink:  "assets/sprites/chibi_halfblink.png",
	sprHappy2:     "assets/sprites/chibi_happy_2.png",
	sprWhaleMorph: "assets/sprites/whale_morph.png",
	sprWhaleSwim:  "assets/sprites/whale_swim.png",
	sprSad:        "assets/sprites/chibi_sad.png",
}

// spriteLibrary decodes embedded 256x256 sprites on demand for the active DPI
// and keeps raw 256x256 buffers for sharp
// single-pass Catmull-Rom animation compositing.
type spriteLibrary struct {
	mu       sync.Mutex
	dpi      int32
	cache    map[spriteKind]*dib
	rawCache map[spriteKind]*dib
}

func newSpriteLibrary(dpi int32) *spriteLibrary {
	if dpi <= 0 {
		dpi = 96
	}
	return &spriteLibrary{
		dpi:      dpi,
		cache:    map[spriteKind]*dib{},
		rawCache: map[spriteKind]*dib{},
	}
}

func (l *spriteLibrary) setDPI(dpi int32) {
	if dpi <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dpi != dpi {
		l.dpi = dpi
		l.cache = map[spriteKind]*dib{}
	}
}

func (l *spriteLibrary) getRaw(kind spriteKind) *dib {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d, ok := l.rawCache[kind]; ok && d != nil {
		return d
	}
	name, ok := spriteFileNames[kind]
	if !ok {
		return nil
	}
	raw, err := spriteFS.ReadFile(name)
	if err != nil {
		if d, err2 := loadRawSpriteDIB(artworkPNG); err2 == nil {
			l.rawCache[kind] = d
			return d
		}
		return nil
	}
	d, err := loadRawSpriteDIB(raw)
	if err != nil {
		return nil
	}
	l.rawCache[kind] = d
	return d
}

func (l *spriteLibrary) get(kind spriteKind) *dib {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d, ok := l.cache[kind]; ok && d != nil {
		return d
	}
	name, ok := spriteFileNames[kind]
	if !ok {
		return nil
	}
	raw, err := spriteFS.ReadFile(name)
	if err != nil {
		// Fallback to embedded primary chibi artwork if a sprite is absent.
		if d, err2 := loadMascotDIBForDPI(artworkPNG, l.dpi); err2 == nil {
			l.cache[kind] = d
			return d
		}
		return nil
	}
	d, err := loadMascotDIBForDPI(raw, l.dpi)
	if err != nil {
		return nil
	}
	l.cache[kind] = d
	return d
}

// ---------------------------------------------------------------------------
// Living character animation engine ("lives nearby, never interrupts")
// ---------------------------------------------------------------------------

type animState int

const (
	animIdle animState = iota
	animBlink
	animHappy
	animSleep
	animWake
	animSurprised
	animShake
	animWhaleHop
	animHeadBubble
	animBubbleSkit
	animNodOffSkit
	animPetting
	animSad
)

const (
	whaleCooldown   = 20 * time.Second
	petCooldown     = 45 * time.Second
	sleepIdleAfter  = 15 * time.Minute
	skitMinInterval = 8 * time.Minute
	skitMaxInterval = 18 * time.Minute
)

var (
	procSHQueryUserNotifState = shell32.NewProc("SHQueryUserNotificationState")
)

const (
	qunsBusy             = 2
	qunsRunningD3DFull   = 3
	qunsPresentationMode = 4
)

func isFullscreenAppActive() bool {
	if procSHQueryUserNotifState.Find() != nil {
		return false
	}
	var state uint32
	hr, _, _ := procSHQueryUserNotifState.Call(uintptr(unsafe.Pointer(&state)))
	if hr != 0 {
		return false
	}
	return state == qunsBusy || state == qunsRunningD3DFull || state == qunsPresentationMode
}

func areWindowsAnimationsEnabled() bool {
	var enabled int32 = 1
	ok, _, _ := procSystemParametersInfoW.Call(
		uintptr(spiGetClientAreaAnimation),
		0,
		uintptr(unsafe.Pointer(&enabled)),
		0,
	)
	if ok == 0 {
		return true
	}
	return enabled != 0
}

type lastInputInfo struct {
	CbSize uint32
	DwTime uint32
}

func userIdleDuration() time.Duration {
	if procGetLastInputInfo.Find() != nil || procGetTickCount.Find() != nil {
		return 0
	}
	var lii lastInputInfo
	lii.CbSize = uint32(unsafe.Sizeof(lii))
	if ok, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&lii))); ok == 0 {
		return 0
	}
	nowTick, _, _ := procGetTickCount.Call()
	elapsedMs := uint32(nowTick) - lii.DwTime
	// Guard against 1-tick clock skew (DwTime slightly ahead of GetTickCount)
	// while still supporting normal 49.7-day uint32 rollover.
	if elapsedMs > 0xF0000000 {
		return 0
	}
	return time.Duration(elapsedMs) * time.Millisecond
}

// animEnv lets unit tests inject clock, fullscreen, quiet, idle, and random roll.
type animEnv struct {
	now           func() time.Time
	isFullscreen  func() bool
	animEnabled   func() bool
	userIdle      func() time.Duration
	isChatVisible func() bool
	isQuiet       func() bool
	profile       func() userProfile
	randFloat     func() float64
}

type animFrame struct {
	Sprite      spriteKind
	BlendSprite spriteKind // secondary sprite blended over Sprite when BlendAlpha > 0
	BlendAlpha  float64    // 0.0 = 100% Sprite, 1.0 = 100% BlendSprite
	OffsetX     int
	OffsetY     int
	OffsetXF    float64 // optional sub-pixel X offset (takes precedence when non-zero)
	OffsetYF    float64 // optional sub-pixel Y offset (takes precedence when non-zero)
	ScaleX      float64
	ScaleY      float64
	RotateDeg   float64 // gentle tilt/pitch in degrees around anchor
	AnchorY     float64 // vertical pivot in [0..1]; <=0 defaults to 0.85 (feet)
	ShowHeart   bool
	HeartT      float64
	ShowZzz     bool
	ZzzT        float64
	ShowBubbles bool
	BubbleT     float64
	ShowSplash  bool    // translucent aqua splash-poof veil masking morph transitions
	SplashT     float64 // 0..1 progress of current splash burst
	SplashY     float64 // normalized vertical center [0..1] of splash (default 0.56)
	ShowHeadBub bool
	HeadBubPop  bool
	ShowStar    bool
	SeasonHat   string // "", "newyear", "flower", "birthday"
	NextDelayMs uint32 // adaptive Win32 timer delay: 25-33ms active, 3000-7000ms idle
}

type animEngine struct {
	speaking bool
	env      animEnv
	rng      *rand.Rand

	bornAt      time.Time
	state       animState
	stateStart  time.Time
	blinkStep   int
	doubleBlink bool
	nextBlinkAt time.Time
	nextSkitAt  time.Time
	lastWhaleAt time.Time
	lastPetAt   time.Time
	morningWoke string // "YYYY-MM-DD" of morning first-click greeting

	// Gaze follow smoothing (80-120ms lead, 150-250ms reaction pause)
	hoverStart  time.Time
	gazeTargetX float64
	gazeX       float64

	// Secret headpat tracker (3 gentle horizontal passes across head within 1.5s)
	petTimes   []time.Time
	petLastDir int
	petLastX   int32
	petHasLast bool
}

func newAnimEngine(env animEnv) *animEngine {
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	if env.now == nil {
		env.now = time.Now
	}
	if env.isFullscreen == nil {
		env.isFullscreen = isFullscreenAppActive
	}
	if env.animEnabled == nil {
		env.animEnabled = areWindowsAnimationsEnabled
	}
	if env.userIdle == nil {
		env.userIdle = userIdleDuration
	}
	if env.isChatVisible == nil {
		env.isChatVisible = func() bool { return false }
	}
	if env.isQuiet == nil {
		env.isQuiet = func() bool { return false }
	}
	if env.profile == nil {
		env.profile = func() userProfile { return userProfile{} }
	}
	if env.randFloat == nil {
		env.randFloat = rng.Float64
	}
	now := env.now()
	e := &animEngine{
		env:        env,
		rng:        rng,
		bornAt:     now,
		state:      animIdle,
		stateStart: now,
	}
	e.scheduleNextBlink(now)
	e.scheduleNextSkit(now)
	return e
}

func (e *animEngine) paused() bool {
	if e.env.isQuiet() || e.env.isFullscreen() || !e.env.animEnabled() {
		return true
	}
	return false
}

func (e *animEngine) scheduleNextBlink(now time.Time) {
	// 2.6-5.4 seconds between natural blinks
	sec := 2.6 + e.env.randFloat()*2.8
	e.nextBlinkAt = now.Add(time.Duration(sec * float64(time.Second)))
}

func (e *animEngine) scheduleNextSkit(now time.Time) {
	span := skitMaxInterval - skitMinInterval
	d := skitMinInterval + time.Duration(e.env.randFloat()*float64(span))
	e.nextSkitAt = now.Add(d)
}

func (e *animEngine) setState(st animState, now time.Time) {
	if (e.state == animBubbleSkit || e.state == animNodOffSkit) && st != e.state {
		e.scheduleNextSkit(now)
	}
	e.state = st
	e.stateStart = now
}

func (e *animEngine) IsSad() bool { return e.state == animSad }

func (e *animEngine) OnSad() {
	if !e.IsSad() {
		e.OnMouseLeave()
		e.gazeX = 0
		e.setState(animSad, e.env.now())
	}
}

func (e *animEngine) ClearSad() {
	if !e.IsSad() {
		return
	}
	now := e.env.now()
	e.setState(animIdle, now)
	e.scheduleNextBlink(now)
	e.scheduleNextSkit(now)
}

// OnSend triggers the signature blue-whale hop transformation with >=20s cooldown.
func (e *animEngine) OnSend() bool {
	e.ClearSad()
	if e.paused() {
		return false
	}
	now := e.env.now()
	if !e.lastWhaleAt.IsZero() && now.Sub(e.lastWhaleAt) < whaleCooldown {
		return false
	}
	e.lastWhaleAt = now
	e.setState(animWhaleHop, now)
	return true
}

// OnReplyReady plays a brief happy reaction when Kit-chan finishes replying.
func (e *animEngine) OnReplyReady() {
	e.ClearSad()
	if e.paused() {
		return
	}
	e.setState(animHappy, e.env.now())
}

// OnRescueWave plays a friendly wave after desktop rescue.
func (e *animEngine) OnRescueWave() {
	e.ClearSad()
	if e.paused() {
		return
	}
	e.setState(animHappy, e.env.now())
}

// OnClick reacts gently to the first morning click.
func (e *animEngine) OnClick() {
	if e.IsSad() || e.paused() {
		return
	}
	now := e.env.now()
	if e.state == animSleep {
		e.setState(animWake, now)
		return
	}
	day := now.Format("2006-01-02")
	if now.Hour() >= 6 && now.Hour() < 11 && e.morningWoke != day {
		e.morningWoke = day
		e.setState(animHappy, now)
	}
}

// OnDragStart switches to cute surprised expression while being moved.
func (e *animEngine) OnDragStart() {
	if e.IsSad() || e.paused() {
		return
	}
	e.setState(animSurprised, e.env.now())
}

// OnDragEnd plays a brief squash-and-stretch shake with splash droplets.
func (e *animEngine) OnDragEnd() {
	if e.IsSad() {
		return
	}
	now := e.env.now()
	if e.paused() {
		if e.state == animSurprised {
			e.setState(animIdle, now)
		}
		return
	}
	e.setState(animShake, now)
}

// OnMouseMove tracks subtle gaze offset and the secret headpat gesture
// (3 gentle horizontal reversals across the top 45% within 1.5s, 45s cooldown).
func (e *animEngine) OnMouseMove(localX, localY, w, h int32) bool {
	if e.IsSad() || e.paused() || w <= 0 || h <= 0 || localX < 0 || localX >= w || localY < 0 || localY >= h {
		return false
	}
	now := e.env.now()
	if e.state == animSleep {
		e.setState(animWake, now)
		return true
	}
	// Subtle gaze target [-1..+1] after a natural 180ms reaction pause.
	if e.hoverStart.IsZero() {
		e.hoverStart = now
	}
	if now.Sub(e.hoverStart) >= 180*time.Millisecond {
		norm := (float64(localX)/float64(w))*2.0 - 1.0
		if norm < -1 {
			norm = -1
		}
		if norm > 1 {
			norm = 1
		}
		e.gazeTargetX = norm
	}

	// Headpat region: top 45% of sprite.
	if float64(localY) > float64(h)*0.45 {
		return false
	}
	if !e.lastPetAt.IsZero() && now.Sub(e.lastPetAt) < petCooldown {
		return false
	}
	if !e.petHasLast {
		e.petLastX = localX
		e.petHasLast = true
		return false
	}
	dx := localX - e.petLastX
	if dx > 5 || dx < -5 {
		dir := 1
		if dx < 0 {
			dir = -1
		}
		e.petLastX = localX
		if e.petLastDir != 0 && dir != e.petLastDir {
			// Prune old reversals outside 1.5s window.
			cutoff := now.Add(-1500 * time.Millisecond)
			kept := e.petTimes[:0]
			for _, ts := range e.petTimes {
				if ts.After(cutoff) {
					kept = append(kept, ts)
				}
			}
			kept = append(kept, now)
			e.petTimes = kept
			if len(e.petTimes) >= 3 {
				e.petTimes = nil
				e.petLastDir = 0
				e.petHasLast = false
				e.lastPetAt = now
				e.setState(animPetting, now)
				return true
			}
		}
		e.petLastDir = dir
	}
	return false
}

func (e *animEngine) OnMouseLeave() {
	e.hoverStart = time.Time{}
	e.gazeTargetX = 0
	e.petTimes = nil
	e.petLastDir = 0
	e.petHasLast = false
}

func (e *animEngine) seasonOverlay(now time.Time) string {
	prof := e.env.profile()
	if prof.isBirthday(now) {
		return "birthday"
	}
	if isNewYearWindow(now) {
		return "newyear"
	}
	if isWomensDay(now) {
		return "flower"
	}
	return ""
}

func animClamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func smoothstep(t float64) float64 {
	t = animClamp01(t)
	return t * t * (3.0 - 2.0*t)
}

// smootherstep (Perlin quintic C2 ease) has zero first AND second derivative at 0 and 1,
// eliminating visible velocity and acceleration kinks at every keyframe boundary.
func smootherstep(t float64) float64 {
	t = animClamp01(t)
	return t * t * t * (t*(t*6.0-15.0) + 10.0)
}

type motionKey struct {
	ms  float64
	ox  float64
	oy  float64
	sx  float64
	sy  float64
	rot float64
}

func evalMotionCurve(keys []motionKey, ms float64) (ox, oy, sx, sy, rot float64) {
	if len(keys) == 0 {
		return 0, 0, 1, 1, 0
	}
	if ms <= keys[0].ms {
		k := keys[0]
		return k.ox, k.oy, k.sx, k.sy, k.rot
	}
	last := keys[len(keys)-1]
	if ms >= last.ms {
		return last.ox, last.oy, last.sx, last.sy, last.rot
	}
	for i := 0; i < len(keys)-1; i++ {
		a, b := keys[i], keys[i+1]
		if ms <= b.ms {
			span := b.ms - a.ms
			if span <= 0 {
				return b.ox, b.oy, b.sx, b.sy, b.rot
			}
			u := smootherstep((ms - a.ms) / span)
			return a.ox + (b.ox-a.ox)*u,
				a.oy + (b.oy-a.oy)*u,
				a.sx + (b.sx-a.sx)*u,
				a.sy + (b.sy-a.sy)*u,
				a.rot + (b.rot-a.rot)*u
		}
	}
	return last.ox, last.oy, last.sx, last.sy, last.rot
}

var whaleMotionKeys = []motionKey{
	{ms: 0, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},
	{ms: 340, ox: 0, oy: 4.5, sx: 1.09, sy: 0.89, rot: -1.8},       // gentle anticipation crouch
	{ms: 510, ox: 0, oy: -4.0, sx: 0.91, sy: 0.93, rot: 1.5},       // tuck into water-splash morph
	{ms: 720, ox: -1.2, oy: -14.5, sx: 1.03, sy: 0.98, rot: 6.5},   // emerge upward as blue whale
	{ms: 1140, ox: -3.6, oy: -19.5, sx: 1.02, sy: 0.99, rot: 0.0},  // serene glide apex
	{ms: 1580, ox: -1.2, oy: -13.5, sx: 1.01, sy: 0.99, rot: -6.0}, // gentle downward swim
	{ms: 1760, ox: 0, oy: -3.5, sx: 0.92, sy: 0.94, rot: -1.5},     // curl into return splash
	{ms: 1960, ox: 0, oy: 3.5, sx: 1.07, sy: 0.92, rot: 0.0},       // soft cushioned landing
	{ms: 2110, ox: 0, oy: -0.8, sx: 0.985, sy: 1.015, rot: 0.0},    // velvety micro-rebound
	{ms: 2250, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},           // rest
}

var happyMotionKeys = []motionKey{
	{ms: 0, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},
	{ms: 220, ox: 0, oy: 1.8, sx: 1.045, sy: 0.955, rot: -1.0},  // soft crouch
	{ms: 580, ox: 0, oy: -6.2, sx: 0.975, sy: 1.03, rot: 3.0},   // buoyant hop 1 apex
	{ms: 960, ox: 0, oy: 1.5, sx: 1.04, sy: 0.96, rot: 0.0},     // soft floaty cushion
	{ms: 1340, ox: 0, oy: -6.0, sx: 0.975, sy: 1.03, rot: -3.0}, // buoyant hop 2 apex
	{ms: 1700, ox: 0, oy: 1.2, sx: 1.03, sy: 0.97, rot: 0.0},    // gentle land
	{ms: 2000, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},        // rest
}

var wakeMotionKeys = []motionKey{
	{ms: 0, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},
	{ms: 460, ox: 0, oy: -1.0, sx: 0.955, sy: 1.06, rot: -2.4}, // drowsy morning stretch
	{ms: 820, ox: 0, oy: 1.5, sx: 1.035, sy: 0.965, rot: 0.6},  // soft settle before smile
	{ms: 1260, ox: 0, oy: -5.2, sx: 0.98, sy: 1.025, rot: 2.6}, // warm awake lift
	{ms: 1640, ox: 0, oy: 1.0, sx: 1.025, sy: 0.975, rot: 0.0}, // cushioned land
	{ms: 2000, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},       // rest
}

var nodOffMotionKeys = []motionKey{
	{ms: 0, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},
	{ms: 650, ox: 0, oy: 1.2, sx: 1.01, sy: 0.99, rot: 2.0},     // eyelids grow heavy
	{ms: 1850, ox: 0, oy: 4.5, sx: 1.02, sy: 0.975, rot: 5.5},   // peacefully nodding off
	{ms: 2180, ox: 0, oy: -3.6, sx: 0.97, sy: 1.045, rot: -2.5}, // soft startled wake
	{ms: 2620, ox: 0, oy: 0.8, sx: 1.015, sy: 0.985, rot: 0.5},  // sheepish settle
	{ms: 3200, ox: 0, oy: 0, sx: 1.00, sy: 1.00, rot: 0},        // rest
}

func setFrameOffset(f *animFrame, ox, oy float64) {
	f.OffsetXF = ox
	f.OffsetYF = oy
	f.OffsetX = int(math.Round(ox))
	f.OffsetY = int(math.Round(oy))
}

// applyIdleBreath layers subtle, continuous breathing and gentle pendulum sway
// using a monotonic lifetime phase so Kit-chan always feels softly alive when
// standing idle (and never resets phase across blinks).
func applyIdleBreath(f *animFrame, lifeSec float64) {
	breath := math.Sin(lifeSec * (2.0 * math.Pi / 4.2))
	sway := math.Sin(lifeSec * (2.0 * math.Pi / 7.8))
	f.ScaleY *= 1.0 + 0.013*breath
	f.ScaleX *= 1.0 - 0.008*breath
	f.OffsetYF += -0.8 * breath
	f.OffsetY = int(math.Round(f.OffsetYF))
	f.RotateDeg += 0.95 * sway
}

func stepBlinkFrame(f *animFrame, ms float64) {
	// 280ms organic blink: idle -> halfblink -> blink -> halfblink -> idle.
	switch {
	case ms < 75:
		f.Sprite = sprIdle
		f.BlendSprite = sprHalfBlink
		f.BlendAlpha = smootherstep(ms / 75.0)
	case ms < 125:
		f.Sprite = sprHalfBlink
		f.BlendSprite = sprBlink
		f.BlendAlpha = smootherstep((ms - 75.0) / 50.0)
	case ms < 175:
		f.Sprite = sprBlink
		p := math.Sin((ms - 125.0) / 50.0 * math.Pi)
		f.ScaleY = 1.0 - 0.008*p
		f.ScaleX = 1.0 + 0.006*p
	case ms < 225:
		f.Sprite = sprBlink
		f.BlendSprite = sprHalfBlink
		f.BlendAlpha = smootherstep((ms - 175.0) / 50.0)
	default:
		f.Sprite = sprHalfBlink
		f.BlendSprite = sprIdle
		f.BlendAlpha = smootherstep((ms - 225.0) / 55.0)
	}
}

// Step advances the animation state machine and computes the next frame + timer delay.
func (e *animEngine) Step() animFrame {
	now := e.env.now()
	frame := animFrame{
		Sprite:      sprIdle,
		ScaleX:      1.0,
		ScaleY:      1.0,
		NextDelayMs: 3500,
	}
	// Keep the error visible even while motion is paused or speech is playing.
	if e.IsSad() {
		frame.Sprite = sprSad
		if e.paused() {
			frame.NextDelayMs = 5000
			return frame
		}
		t := now.Sub(e.stateStart).Seconds()
		breath := math.Sin(2 * math.Pi * t / 5.6)
		frame.ScaleY = 1 + 0.016*breath
		frame.ScaleX = 1 - 0.009*breath
		setFrameOffset(&frame, 0, 1.5-0.5*breath)
		frame.RotateDeg = 1.75 * math.Sin(2*math.Pi*t/9)
		frame.NextDelayMs = 60
		return frame
	}
	if e.paused() {
		if e.state != animIdle {
			e.setState(animIdle, now)
		}
		frame.NextDelayMs = 5000
		return frame
	}

	if e.speaking {
		frame.Sprite = sprHappy
		if now.UnixMilli()/240%2 == 0 {
			frame.Sprite = sprHappy2
		}
		frame.NextDelayMs = 120
		return frame
	}
	// Smoothly ease gaze offset + subtle curious head tilt while hovering.
	e.gazeX += (e.gazeTargetX - e.gazeX) * 0.22
	gazeOX := 0.0
	if math.Abs(e.gazeX) > 0.02 {
		gazeOX = e.gazeX * 3.0
		setFrameOffset(&frame, gazeOX, 0)
		frame.RotateDeg = e.gazeX * 2.0
	}

	idleDur := e.env.userIdle()
	// Enter sleep if user has been away >=15 minutes (never play skits to an empty room).
	if idleDur >= sleepIdleAfter && e.state != animSleep && e.state != animSurprised {
		e.setState(animSleep, now)
	}

	elapsed := now.Sub(e.stateStart)

	switch e.state {
	case animSleep:
		// Wake softly as soon as the user returns and interacts with the PC.
		if idleDur < 5*time.Second {
			e.setState(animWake, now)
			frame.Sprite = sprHappy
			frame.BlendSprite = sprSleep
			frame.BlendAlpha = 0.90
			frame.NextDelayMs = 25
			return frame
		}
		sec := elapsed.Seconds()
		frame.Sprite = sprSleep
		frame.ShowZzz = true
		frame.ZzzT = math.Mod(sec/3.4, 1.0)
		// Gentle breathing bob + slow drowsy tilt; 200ms cadence stays near 0% CPU.
		breath := math.Sin(sec * 1.15)
		setFrameOffset(&frame, gazeOX, breath*1.6)
		frame.ScaleY = 1.0 + 0.013*breath
		frame.ScaleX = 1.0 - 0.009*breath
		frame.RotateDeg = 1.5 * math.Sin(sec*0.55)
		frame.NextDelayMs = 200
		return frame

	case animWake:
		const wakeDur = 2000 * time.Millisecond
		if elapsed >= wakeDur {
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		ox, oy, sx, sy, rot := evalMotionCurve(wakeMotionKeys, ms)
		setFrameOffset(&frame, gazeOX+ox, oy)
		frame.ScaleX, frame.ScaleY, frame.RotateDeg = sx, sy, rot
		switch {
		case ms < 460:
			frame.Sprite = sprSleep
			frame.BlendSprite = sprHalfBlink
			frame.BlendAlpha = smootherstep(ms / 460.0)
		case ms < 840:
			frame.Sprite = sprHalfBlink
			frame.BlendSprite = sprHappy
			frame.BlendAlpha = smootherstep((ms - 460.0) / 380.0)
		case ms < 1560:
			frame.Sprite = sprHappy
			p := math.Sin((ms - 840.0) / 720.0 * math.Pi)
			if p > 0.25 {
				frame.BlendSprite = sprHappy2
				frame.BlendAlpha = smootherstep((p - 0.25) / 0.60)
			}
		default:
			frame.Sprite = sprHappy
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = smootherstep((ms - 1560.0) / 440.0)
		}
		frame.NextDelayMs = 25
		return frame

	case animBlink:
		dur := 280 * time.Millisecond
		if e.doubleBlink {
			dur = 640 * time.Millisecond
		}
		lifeSec := now.Sub(e.bornAt).Seconds()
		if elapsed >= dur {
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			applyIdleBreath(&frame, lifeSec)
			frame.NextDelayMs = 66
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		if !e.doubleBlink {
			stepBlinkFrame(&frame, ms)
		} else {
			switch {
			case ms < 270:
				stepBlinkFrame(&frame, ms*(280.0/270.0))
			case ms < 370:
				frame.Sprite = sprIdle
			default:
				stepBlinkFrame(&frame, (ms-370.0)*(280.0/270.0))
			}
		}
		applyIdleBreath(&frame, lifeSec)
		frame.NextDelayMs = 25
		return frame

	case animHappy:
		const happyDur = 2000 * time.Millisecond
		if elapsed >= happyDur {
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		ox, oy, sx, sy, rot := evalMotionCurve(happyMotionKeys, ms)
		setFrameOffset(&frame, gazeOX+ox, oy)
		frame.ScaleX, frame.ScaleY, frame.RotateDeg = sx, sy, rot
		switch {
		case ms < 240:
			frame.Sprite = sprIdle
			frame.BlendSprite = sprHappy
			frame.BlendAlpha = smootherstep(ms / 240.0)
		case ms < 1660:
			frame.Sprite = sprHappy
			// Smooth peak blend into happy_2 around each hop apex (580ms and 1340ms)
			d1 := math.Abs(ms - 580.0)
			d2 := math.Abs(ms - 1340.0)
			dist := math.Min(d1, d2)
			if dist < 240.0 {
				frame.BlendSprite = sprHappy2
				frame.BlendAlpha = smootherstep(1.0 - dist/240.0)
			}
		default:
			frame.Sprite = sprHappy
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = smootherstep((ms - 1660.0) / 340.0)
		}
		frame.NextDelayMs = 25
		return frame

	case animSurprised:
		ms := elapsed.Seconds() * 1000.0
		frame.Sprite = sprSurprised
		if ms < 150 {
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = 1.0 - smootherstep(ms/150.0)
		}
		sec := elapsed.Seconds()
		env := smootherstep(ms / 200.0)
		setFrameOffset(&frame, gazeOX, (-2.2+0.9*math.Sin(sec*3.2))*env)
		frame.RotateDeg = 2.0 * math.Sin(sec*3.2) * env
		frame.NextDelayMs = 25
		return frame

	case animShake:
		const shakeDur = 720 * time.Millisecond
		if elapsed >= shakeDur {
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		t := ms / 720.0
		frame.Sprite = sprIdle
		if ms < 180 {
			frame.BlendSprite = sprSurprised
			frame.BlendAlpha = 1.0 - smootherstep(ms/180.0)
		}
		// Smooth bell-shaped attack + exponential decay so start & end are silky C1
		env := smootherstep(t/0.14) * math.Exp(-3.4*t) * (1.0 - smootherstep((t-0.82)/0.18))
		wob := math.Sin(t * math.Pi * 5.0)
		frame.ScaleX = 1.0 + 0.068*wob*env
		frame.ScaleY = 1.0 - 0.068*wob*env
		frame.RotateDeg = 3.8 * math.Sin(t*math.Pi*4.0) * env
		frame.ShowBubbles = true
		frame.BubbleT = t
		frame.NextDelayMs = 25
		return frame

	case animWhaleHop:
		// ~2.25s silky C2-continuous blue-whale transformation with translucent aqua splash-poof:
		// 0..340ms   soft crouch anticipation (idle)
		// 340..680ms water-splash poof IN (idle -> whale_morph -> whale_hop)
		// 680..1580ms graceful whale glide & swim (whale_hop -> whale_swim)
		// 1580..1940ms water-splash poof OUT (whale_swim -> whale_morph -> idle)
		// 1940..2250ms soft cushioned landing settle (idle)
		const whaleDur = 2250 * time.Millisecond
		if elapsed >= whaleDur {
			// ~8% chance to leave a cute signature bubble perched on her head.
			if e.env.randFloat() < 0.08 {
				e.setState(animHeadBubble, now)
				frame.Sprite = sprIdle
				frame.ShowHeadBub = true
				frame.NextDelayMs = 25
				return frame
			}
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		// Single constant AnchorY=0.62 across the entire transformation guarantees zero pivot jumps!
		frame.AnchorY = 0.62
		ox, oy, sx, sy, rot := evalMotionCurve(whaleMotionKeys, ms)
		setFrameOffset(&frame, gazeOX+ox, oy)
		frame.ScaleX, frame.ScaleY, frame.RotateDeg = sx, sy, rot
		frame.ShowBubbles = true
		frame.BubbleT = ms / 2250.0

		// Translucent anime water-splash poofs mask the two silhouette swaps smoothly
		if ms >= 320 && ms <= 720 {
			frame.ShowSplash = true
			frame.SplashT = (ms - 320.0) / 400.0
			frame.SplashY = 0.56 - 0.05*frame.SplashT
		} else if ms >= 1560 && ms <= 1960 {
			frame.ShowSplash = true
			frame.SplashT = (ms - 1560.0) / 400.0
			frame.SplashY = 0.51 + 0.07*frame.SplashT
		}

		switch {
		case ms < 350:
			frame.Sprite = sprIdle
		case ms < 515:
			// Masked inside peak of splash-in: idle -> whale_morph
			frame.Sprite = sprIdle
			frame.BlendSprite = sprWhaleMorph
			frame.BlendAlpha = smootherstep((ms - 350.0) / 165.0)
		case ms < 685:
			// Emerging from splash-in: whale_morph -> whale_hop
			frame.Sprite = sprWhaleMorph
			frame.BlendSprite = sprWhaleHop
			frame.BlendAlpha = smootherstep((ms - 515.0) / 170.0)
		case ms < 980:
			// Blue whale gliding smoothly up to apex
			frame.Sprite = sprWhaleHop
		case ms < 1260:
			// Silky 280ms mid-air swimming tail-flick transition: whale_hop -> whale_swim
			frame.Sprite = sprWhaleHop
			frame.BlendSprite = sprWhaleSwim
			frame.BlendAlpha = smootherstep((ms - 980.0) / 280.0)
		case ms < 1580:
			// Joyful mid-air whale swim descent
			frame.Sprite = sprWhaleSwim
		case ms < 1765:
			// Masked inside peak of splash-out: whale_swim -> whale_morph
			frame.Sprite = sprWhaleSwim
			frame.BlendSprite = sprWhaleMorph
			frame.BlendAlpha = smootherstep((ms - 1580.0) / 185.0)
		case ms < 1945:
			// Emerging back into chibi form: whale_morph -> idle
			frame.Sprite = sprWhaleMorph
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = smootherstep((ms - 1765.0) / 180.0)
		default:
			frame.Sprite = sprIdle
		}
		frame.NextDelayMs = 25
		return frame

	case animHeadBubble:
		const headBubDur = 1850 * time.Millisecond
		if elapsed >= headBubDur {
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		switch {
		case ms < 1150:
			frame.Sprite = sprIdle
			frame.ShowHeadBub = true
			frame.RotateDeg = 1.8 * math.Sin(ms/1150.0*math.Pi)
		case ms < 1460:
			t := (ms - 1150.0) / 310.0
			frame.Sprite = sprSurprised
			if ms < 1290 {
				frame.BlendSprite = sprIdle
				frame.BlendAlpha = 1.0 - smootherstep((ms-1150.0)/140.0)
			}
			frame.HeadBubPop = ms < 1360
			hop := math.Sin(t * math.Pi)
			setFrameOffset(&frame, gazeOX, -hop*3.0)
			frame.ScaleY = 1.0 + 0.035*hop
			frame.ScaleX = 1.0 - 0.03*hop
		default:
			t := (ms - 1460.0) / 390.0
			frame.Sprite = sprSurprised
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = smootherstep(t)
		}
		frame.NextDelayMs = 25
		return frame

	case animBubbleSkit:
		const skitDur = 2800 * time.Millisecond
		if e.env.isChatVisible() || elapsed >= skitDur {
			e.setState(animIdle, now)
			e.scheduleNextSkit(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		switch {
		case ms < 1800:
			t := ms / 1800.0
			frame.Sprite = sprIdle
			if ms > 1100 && ms < 1720 {
				p := math.Sin((ms - 1100.0) / 620.0 * math.Pi)
				frame.BlendSprite = sprHappy
				frame.BlendAlpha = smootherstep(p) * 0.65
			}
			frame.ShowBubbles = true
			frame.BubbleT = t
			env := math.Sin(t * math.Pi)
			frame.RotateDeg = 2.4 * math.Sin(t*math.Pi*2.0) * env
			setFrameOffset(&frame, gazeOX, -1.6*env)
		case ms < 2360:
			t := (ms - 1800.0) / 560.0
			frame.Sprite = sprSurprised
			if ms < 1960 {
				frame.BlendSprite = sprIdle
				frame.BlendAlpha = 1.0 - smootherstep((ms-1800.0)/160.0)
			}
			frame.HeadBubPop = ms < 2100
			hop := math.Sin(t * math.Pi)
			setFrameOffset(&frame, gazeOX, -hop*3.2)
			frame.RotateDeg = -2.2 * hop
		default:
			t := (ms - 2360.0) / 440.0
			frame.Sprite = sprSurprised
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = smootherstep(t)
		}
		frame.NextDelayMs = 25
		return frame

	case animNodOffSkit:
		const nodDur = 3200 * time.Millisecond
		if e.env.isChatVisible() || elapsed >= nodDur {
			e.setState(animIdle, now)
			e.scheduleNextSkit(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		ox, oy, sx, sy, rot := evalMotionCurve(nodOffMotionKeys, ms)
		setFrameOffset(&frame, gazeOX+ox, oy)
		frame.ScaleX, frame.ScaleY, frame.RotateDeg = sx, sy, rot
		switch {
		case ms < 340:
			frame.Sprite = sprIdle
			frame.BlendSprite = sprHalfBlink
			frame.BlendAlpha = smootherstep(ms / 340.0)
		case ms < 680:
			frame.Sprite = sprHalfBlink
			frame.BlendSprite = sprSleep
			frame.BlendAlpha = smootherstep((ms - 340.0) / 340.0)
		case ms < 1850:
			frame.Sprite = sprSleep
			frame.ShowZzz = true
			frame.ZzzT = (ms - 680.0) / 1170.0
		case ms < 2520:
			frame.Sprite = sprSurprised
			if ms < 2050 {
				frame.BlendSprite = sprSleep
				frame.BlendAlpha = 1.0 - smootherstep((ms-1850.0)/200.0)
			}
		case ms < 2860:
			frame.Sprite = sprSurprised
			frame.BlendSprite = sprHalfBlink
			frame.BlendAlpha = smootherstep((ms - 2520.0) / 340.0)
		default:
			frame.Sprite = sprHalfBlink
			frame.BlendSprite = sprIdle
			frame.BlendAlpha = smootherstep((ms - 2860.0) / 340.0)
		}
		frame.NextDelayMs = 25
		return frame

	case animPetting:
		const petDur = 2200 * time.Millisecond
		if elapsed >= petDur {
			e.setState(animIdle, now)
			e.scheduleNextBlink(now)
			frame.NextDelayMs = 3000
			return frame
		}
		ms := elapsed.Seconds() * 1000.0
		t := ms / 2200.0
		frame.Sprite = sprBlink
		frame.ShowHeart = true
		frame.HeartT = t
		switch {
		case ms < 260:
			frame.BlendSprite = sprHalfBlink
			frame.BlendAlpha = 1.0 - smootherstep(ms/260.0)
		case ms > 1800:
			outT := (ms - 1800.0) / 400.0
			if outT < 0.5 {
				frame.BlendSprite = sprHalfBlink
				frame.BlendAlpha = smootherstep(outT * 2.0)
			} else {
				frame.Sprite = sprHalfBlink
				frame.BlendSprite = sprIdle
				frame.BlendAlpha = smootherstep((outT - 0.5) * 2.0)
			}
		}
		// Slow lullaby head-sway & gentle purr squash
		env := smootherstep(math.Sin(t * math.Pi))
		sway := math.Sin(t * math.Pi * 3.0)
		frame.RotateDeg = 3.6 * sway * env
		frame.ScaleX = 1.0 + 0.025*math.Abs(sway)*env
		frame.ScaleY = 1.0 - 0.025*math.Abs(sway)*env
		frame.NextDelayMs = 25
		return frame
	}

	// Default animIdle: check if a rare idle skit or blink is due.
	lifeSec := now.Sub(e.bornAt).Seconds()
	if !e.env.isChatVisible() && !now.Before(e.nextSkitAt) {
		if e.env.randFloat() < 0.5 {
			e.setState(animBubbleSkit, now)
		} else {
			e.setState(animNodOffSkit, now)
		}
		frame.NextDelayMs = 25
		return frame
	}
	if !now.Before(e.nextBlinkAt) {
		e.doubleBlink = e.env.randFloat() < 0.25
		e.setState(animBlink, now)
		stepBlinkFrame(&frame, 0)
		applyIdleBreath(&frame, lifeSec)
		frame.NextDelayMs = 25
		return frame
	}

	// Calm, continuous breathing + subtle micro-sway so Kit-chan never looks frozen.
	applyIdleBreath(&frame, lifeSec)

	delay := int64(66) // ~15 FPS gentle idle breathing (<0.5% CPU)
	if !e.hoverStart.IsZero() {
		delay = 33 // smoother gaze follow while hovering
	}
	untilBlink := e.nextBlinkAt.Sub(now).Milliseconds()
	if untilBlink > 0 && untilBlink < delay {
		delay = untilBlink
	}
	if delay < 25 {
		delay = 25
	}
	frame.NextDelayMs = uint32(delay)
	return frame
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// Zero-allocation procedural compositing directly into layeredSurface.bits
// ---------------------------------------------------------------------------

// composeAnimFrame copies src into dstBits (same WxH top-down premultiplied BGRA)
// applying optional squash/stretch, tilt, sub-pixel offset, and overlays.
func composeAnimFrame(dstBits []byte, w, h int, src *dib, f animFrame) {
	composeAnimFrameBlended(dstBits, w, h, src, nil, f)
}

func sampleBilinearPremul(bits []byte, sw, sh int, fx, fy float64) (b, g, r, a float64) {
	if fx < -0.5 || fy < -0.5 || fx > float64(sw)-0.5 || fy > float64(sh)-0.5 {
		return 0, 0, 0, 0
	}
	x0 := int(math.Floor(fx))
	y0 := int(math.Floor(fy))
	wx := fx - float64(x0)
	wy := fy - float64(y0)
	x1 := x0 + 1
	y1 := y0 + 1

	w00 := (1.0 - wx) * (1.0 - wy)
	w10 := wx * (1.0 - wy)
	w01 := (1.0 - wx) * wy
	w11 := wx * wy

	if y0 >= 0 && y0 < sh {
		row := y0 * sw
		if x0 >= 0 && x0 < sw {
			i := (row + x0) * 4
			b += float64(bits[i+0]) * w00
			g += float64(bits[i+1]) * w00
			r += float64(bits[i+2]) * w00
			a += float64(bits[i+3]) * w00
		}
		if x1 >= 0 && x1 < sw {
			i := (row + x1) * 4
			b += float64(bits[i+0]) * w10
			g += float64(bits[i+1]) * w10
			r += float64(bits[i+2]) * w10
			a += float64(bits[i+3]) * w10
		}
	}
	if y1 >= 0 && y1 < sh {
		row := y1 * sw
		if x0 >= 0 && x0 < sw {
			i := (row + x0) * 4
			b += float64(bits[i+0]) * w01
			g += float64(bits[i+1]) * w01
			r += float64(bits[i+2]) * w01
			a += float64(bits[i+3]) * w01
		}
		if x1 >= 0 && x1 < sw {
			i := (row + x1) * 4
			b += float64(bits[i+0]) * w11
			g += float64(bits[i+1]) * w11
			r += float64(bits[i+2]) * w11
			a += float64(bits[i+3]) * w11
		}
	}
	return b, g, r, a
}

// composeAnimFrameFromRaw renders raw 256x256 sprite(s) directly into the
// target DPI layered surface (w x h with hit-test margin padPx) in a SINGLE
// Catmull-Rom pass — avoiding double resampling blur during breathing/motion.
// hitRef (optional) preserves invisible alpha=1 click padding around the edges.
func composeAnimFrameFromRaw(dstBits []byte, w, h, padPx int, srcRaw, blendRaw, hitRef *dib, f animFrame) {
	if srcRaw == nil || len(dstBits) < w*h*4 {
		return
	}
	ox := f.OffsetXF
	oy := f.OffsetYF
	if ox == 0 && f.OffsetX != 0 {
		ox = float64(f.OffsetX)
	}
	if oy == 0 && f.OffsetY != 0 {
		oy = float64(f.OffsetY)
	}
	sx := f.ScaleX
	sy := f.ScaleY
	if sx <= 0.1 {
		sx = 1.0
	}
	if sy <= 0.1 {
		sy = 1.0
	}
	blendA := animClamp01(f.BlendAlpha)
	useBlend := blendRaw != nil && blendA > 0.005 && int(blendRaw.W) == int(srcRaw.W) && int(blendRaw.H) == int(srcRaw.H)
	if useBlend && blendA >= 0.995 {
		srcRaw = blendRaw
		useBlend = false
		blendA = 0
	}

	clear(dstBits[:w*h*4])
	sw, sh := int(srcRaw.W), int(srcRaw.H)
	cw := float64(w - 2*padPx)
	ch := float64(h - 2*padPx)
	if cw < 1 {
		cw = float64(w)
	}
	if ch < 1 {
		ch = float64(h)
	}
	anchorY := f.AnchorY
	if anchorY <= 0 {
		anchorY = 0.85
	}
	cx := float64(w) * 0.5
	cy := float64(padPx) + ch*anchorY
	scx := float64(sw) * 0.5
	scy := float64(sh) * anchorY

	baseX := float64(sw) / cw
	baseY := float64(sh) / ch
	rad := f.RotateDeg * math.Pi / 180.0
	cosR := math.Cos(rad)
	sinR := math.Sin(rad)
	invSx := baseX / sx
	invSy := baseY / sy

	m00 := cosR * invSx
	m01 := sinR * invSx
	m10 := -sinR * invSy
	m11 := cosR * invSy

	minX, minY, maxX, maxY := srcRaw.MinX, srcRaw.MinY, srcRaw.MaxX, srcRaw.MaxY
	if maxX <= 0 && maxY <= 0 {
		minX, minY, maxX, maxY = 0, 0, sw-1, sh-1
	}
	if useBlend {
		bMinX, bMinY, bMaxX, bMaxY := blendRaw.MinX, blendRaw.MinY, blendRaw.MaxX, blendRaw.MaxY
		if bMaxX <= 0 && bMaxY <= 0 {
			bMinX, bMinY, bMaxX, bMaxY = 0, 0, sw-1, sh-1
		}
		if bMinX < minX {
			minX = bMinX
		}
		if bMinY < minY {
			minY = bMinY
		}
		if bMaxX > maxX {
			maxX = bMaxX
		}
		if bMaxY > maxY {
			maxY = bMaxY
		}
	}
	loX := float64(minX) - 2.0
	hiX := float64(maxX) + 2.0
	loY := float64(minY) - 2.0
	hiY := float64(maxY) + 2.0

	sb0 := srcRaw.bits
	var sb1 []byte
	invA := 1.0 - blendA
	if useBlend {
		sb1 = blendRaw.bits
	}
	var hitBits []byte
	if hitRef != nil && len(hitRef.bits) >= w*h*4 {
		hitBits = hitRef.bits
	}

	for y := 0; y < h; y++ {
		dy := (float64(y) + 0.5) - (cy + oy)
		dx0 := 0.5 - (cx + ox)
		fx := dx0*m00 + dy*m01 + scx - 0.5
		fy := dx0*m10 + dy*m11 + scy - 0.5
		rowDst := y * w * 4
		for x := 0; x < w; x++ {
			di := rowDst + x*4
			if fx >= loX && fx <= hiX && fy >= loY && fy <= hiY {
				b0, g0, r0, a0 := sampleCatmullRomPremul(sb0, sw, sh, fx, fy)
				if useBlend {
					b1, g1, r1, a1 := sampleCatmullRomPremul(sb1, sw, sh, fx, fy)
					b0 = b0*invA + b1*blendA
					g0 = g0*invA + g1*blendA
					r0 = r0*invA + r1*blendA
					a0 = a0*invA + a1*blendA
				}
				if a0 >= 0.5 {
					a8 := uint8(math.Min(255.0, math.Round(a0)))
					b8 := uint8(math.Min(float64(a8), math.Round(b0)))
					g8 := uint8(math.Min(float64(a8), math.Round(g0)))
					r8 := uint8(math.Min(float64(a8), math.Round(r0)))
					dstBits[di+0] = b8
					dstBits[di+1] = g8
					dstBits[di+2] = r8
					dstBits[di+3] = a8
				} else if hitBits != nil && hitBits[di+3] > 0 {
					dstBits[di+3] = 1
				}
			} else if hitBits != nil && hitBits[di+3] > 0 {
				dstBits[di+3] = 1
			}
			fx += m00
			fy += m10
		}
	}

	drawAnimOverlays(dstBits, w, h, f)
}

// composeAnimFrameBlended renders src (optionally cross-faded with blendSrc)
// into dstBits using sharp Catmull-Rom sampling, sub-pixel offsets, squash/stretch,
// gentle rotation around AnchorY, and procedural overlays.
func composeAnimFrameBlended(dstBits []byte, w, h int, src, blendSrc *dib, f animFrame) {
	if src == nil || len(dstBits) < w*h*4 {
		return
	}
	ox := f.OffsetXF
	oy := f.OffsetYF
	if ox == 0 && f.OffsetX != 0 {
		ox = float64(f.OffsetX)
	}
	if oy == 0 && f.OffsetY != 0 {
		oy = float64(f.OffsetY)
	}
	sx := f.ScaleX
	sy := f.ScaleY
	if sx <= 0.1 {
		sx = 1.0
	}
	if sy <= 0.1 {
		sy = 1.0
	}
	blendA := animClamp01(f.BlendAlpha)
	useBlend := blendSrc != nil && blendA > 0.005 && int(blendSrc.W) == int(src.W) && int(blendSrc.H) == int(src.H)
	if useBlend && blendA >= 0.995 {
		src = blendSrc
		useBlend = false
		blendA = 0
	}

	identityXform := math.Abs(ox) < 0.02 && math.Abs(oy) < 0.02 &&
		math.Abs(sx-1.0) < 0.003 && math.Abs(sy-1.0) < 0.003 &&
		math.Abs(f.RotateDeg) < 0.05 && int(src.W) == w && int(src.H) == h

	noOverlays := !f.ShowHeart && !f.ShowZzz && !f.ShowBubbles && !f.ShowSplash &&
		!f.ShowHeadBub && !f.HeadBubPop && !f.ShowStar && f.SeasonHat == ""

	// Fast path 1: pure identity copy
	if identityXform && !useBlend && noOverlays {
		copy(dstBits, src.bits)
		return
	}

	// Fast path 2: identity cross-fade (e.g., in-place smooth blinking)
	if identityXform {
		if !useBlend {
			copy(dstBits[:w*h*4], src.bits[:w*h*4])
		} else {
			invA := 1.0 - blendA
			sb0 := src.bits
			sb1 := blendSrc.bits
			n := w * h * 4
			for i := 0; i < n; i += 4 {
				a0, a1 := sb0[i+3], sb1[i+3]
				if a0 == 0 && a1 == 0 {
					dstBits[i+0] = 0
					dstBits[i+1] = 0
					dstBits[i+2] = 0
					dstBits[i+3] = 0
					continue
				}
				fa := float64(a0)*invA + float64(a1)*blendA
				a8 := uint8(math.Round(fa))
				b8 := uint8(math.Round(float64(sb0[i+0])*invA + float64(sb1[i+0])*blendA))
				g8 := uint8(math.Round(float64(sb0[i+1])*invA + float64(sb1[i+1])*blendA))
				r8 := uint8(math.Round(float64(sb0[i+2])*invA + float64(sb1[i+2])*blendA))
				if b8 > a8 {
					b8 = a8
				}
				if g8 > a8 {
					g8 = a8
				}
				if r8 > a8 {
					r8 = a8
				}
				dstBits[i+0] = b8
				dstBits[i+1] = g8
				dstBits[i+2] = r8
				dstBits[i+3] = a8
			}
		}
	} else {
		clear(dstBits[:w*h*4])
		sw, sh := int(src.W), int(src.H)
		anchorY := f.AnchorY
		if anchorY <= 0 {
			anchorY = 0.85 // anchor near feet so squash-and-stretch feels grounded
		}
		cx := float64(w) * 0.5
		cy := float64(h) * anchorY
		scx := float64(sw) * 0.5
		scy := float64(sh) * anchorY

		rad := f.RotateDeg * math.Pi / 180.0
		cosR := math.Cos(rad)
		sinR := math.Sin(rad)
		invSx := 1.0 / sx
		invSy := 1.0 / sy

		// Inverse transform: dst (x, y) -> translate by -(cx+ox, cy+oy) -> rotate(-rad) -> scale(1/sx, 1/sy) -> +(scx, scy)
		m00 := cosR * invSx
		m01 := sinR * invSx
		m10 := -sinR * invSy
		m11 := cosR * invSy

		sb0 := src.bits
		var sb1 []byte
		invA := 1.0 - blendA
		if useBlend {
			sb1 = blendSrc.bits
		}

		for y := 0; y < h; y++ {
			dy := float64(y) - (cy + oy)
			dx0 := -(cx + ox)
			fx := dx0*m00 + dy*m01 + scx
			fy := dx0*m10 + dy*m11 + scy
			rowDst := y * w * 4
			for x := 0; x < w; x++ {
				b0, g0, r0, a0 := sampleCatmullRomPremul(sb0, sw, sh, fx, fy)
				if useBlend {
					b1, g1, r1, a1 := sampleCatmullRomPremul(sb1, sw, sh, fx, fy)
					b0 = b0*invA + b1*blendA
					g0 = g0*invA + g1*blendA
					r0 = r0*invA + r1*blendA
					a0 = a0*invA + a1*blendA
				}
				if a0 >= 0.5 {
					a8 := uint8(math.Min(255.0, math.Round(a0)))
					b8 := uint8(math.Min(float64(a8), math.Round(b0)))
					g8 := uint8(math.Min(float64(a8), math.Round(g0)))
					r8 := uint8(math.Min(float64(a8), math.Round(r0)))
					di := rowDst + x*4
					dstBits[di+0] = b8
					dstBits[di+1] = g8
					dstBits[di+2] = r8
					dstBits[di+3] = a8
				}
				fx += m00
				fy += m10
			}
		}
	}

	drawAnimOverlays(dstBits, w, h, f)
}

func drawAnimOverlays(dstBits []byte, w, h int, f animFrame) {
	scale := float64(w) / 136.0
	if scale < 0.6 {
		scale = 0.6
	}

	// Translucent water bubbles (whale transform / splash / bubble skit)
	if f.ShowBubbles {
		for k := 0; k < 5; k++ {
			phase := math.Mod(f.BubbleT+float64(k)*0.19, 1.0)
			bx := int(float64(w)*(0.22+0.14*float64(k)) + math.Sin(phase*6.5+float64(k))*4.5*scale)
			by := int(float64(h) * (0.74 - 0.55*phase))
			rad := int((3.0 + float64(k%3)*1.5) * scale)
			alpha := uint8(195.0 * math.Sin(phase*math.Pi))
			drawPremulBubble(dstBits, w, h, bx, by, rad, alpha)
		}
	}

	// Translucent anime water-splash poof masking morph transitions
	if f.ShowSplash {
		sy := f.SplashY
		if sy <= 0 {
			sy = 0.56
		}
		drawPremulWaterSplash(dstBits, w, h, w/2, int(float64(h)*sy), scale, animClamp01(f.SplashT))
	}

	// Signature bubble perched on head (8% post-whale surprise!)
	if f.ShowHeadBub {
		drawPremulBubble(dstBits, w, h, w/2+int(8*scale), int(18*scale), int(6*scale), 200)
	}
	if f.HeadBubPop {
		px, py := w/2+int(8*scale), int(18*scale)
		for a := 0; a < 6; a++ {
			ang := float64(a) * math.Pi / 3.0
			dx := int(math.Cos(ang) * 7.0 * scale)
			dy := int(math.Sin(ang) * 7.0 * scale)
			drawPremulCircle(dstBits, w, h, px+dx, py+dy, int(1.8*scale), 160, 220, 255, 200)
		}
	}

	// Peach-pink heart #FFB5AE for secret headpat
	if f.ShowHeart {
		hx := w/2 + int((16.0+math.Sin(f.HeartT*math.Pi*2.0)*3.5)*scale)
		hy := int(float64(h)*0.24 - f.HeartT*18.0*scale)
		alpha := uint8(235.0 * math.Sin(math.Min(1.0, f.HeartT*1.15)*math.Pi*0.85))
		drawPremulHeart(dstBits, w, h, hx, hy, int(6.5*scale), 255, 181, 174, alpha)
	}

	// Gentle floating Zzz dots while sleeping
	if f.ShowZzz {
		for k := 0; k < 3; k++ {
			p := math.Mod(f.ZzzT+float64(k)*0.33, 1.0)
			zx := int(float64(w)*0.68 + p*12.0*scale)
			zy := int(float64(h)*0.32 - p*18.0*scale)
			al := uint8(210.0 * math.Sin(p*math.Pi))
			drawPremulZ(dstBits, w, h, zx, zy, int((3.5+float64(k)*1.2)*scale), 120, 170, 235, al)
		}
	}
}

func blendPremulPixel(bits []byte, w, h, x, y int, r, g, b, a uint8) {
	if x < 0 || y < 0 || x >= w || y >= h || a == 0 {
		return
	}
	i := (y*w + x) * 4
	sa := uint32(a)
	inv := 255 - sa
	sb := (uint32(b) * sa) / 255
	sg := (uint32(g) * sa) / 255
	sr := (uint32(r) * sa) / 255

	outB := sb + (uint32(bits[i+0])*inv)/255
	outG := sg + (uint32(bits[i+1])*inv)/255
	outR := sr + (uint32(bits[i+2])*inv)/255
	outA := sa + (uint32(bits[i+3])*inv)/255
	if outA > 255 {
		outA = 255
	}
	if outB > outA {
		outB = outA
	}
	if outG > outA {
		outG = outA
	}
	if outR > outA {
		outR = outA
	}
	bits[i+0] = uint8(outB)
	bits[i+1] = uint8(outG)
	bits[i+2] = uint8(outR)
	bits[i+3] = uint8(outA)
}

func drawPremulCircle(bits []byte, w, h, cx, cy, rad int, r, g, b, a uint8) {
	if rad < 1 {
		rad = 1
	}
	r2 := rad * rad
	for dy := -rad; dy <= rad; dy++ {
		for dx := -rad; dx <= rad; dx++ {
			if dx*dx+dy*dy <= r2 {
				blendPremulPixel(bits, w, h, cx+dx, cy+dy, r, g, b, a)
			}
		}
	}
}

func drawPremulBubble(bits []byte, w, h, cx, cy, rad int, a uint8) {
	if rad < 2 {
		rad = 2
	}
	outer := rad * rad
	inner := (rad - 1) * (rad - 1)
	for dy := -rad; dy <= rad; dy++ {
		for dx := -rad; dx <= rad; dx++ {
			d2 := dx*dx + dy*dy
			if d2 <= outer {
				if d2 >= inner {
					blendPremulPixel(bits, w, h, cx+dx, cy+dy, 180, 230, 255, a)
				} else {
					blendPremulPixel(bits, w, h, cx+dx, cy+dy, 225, 246, 255, a/4)
				}
			}
		}
	}
	// Tiny glossy highlight
	blendPremulPixel(bits, w, h, cx-rad/3, cy-rad/3, 255, 255, 255, a)
}

func drawPremulHeart(bits []byte, w, h, cx, cy, size int, r, g, b, a uint8) {
	if size < 3 {
		size = 3
	}
	s := float64(size)
	for dy := -size; dy <= size; dy++ {
		for dx := -size; dx <= size; dx++ {
			nx := float64(dx) / s
			ny := -float64(dy) / s
			v := nx*nx + ny*ny - 0.85
			if v*v*v-nx*nx*ny*ny*ny <= 0 {
				blendPremulPixel(bits, w, h, cx+dx, cy+dy, r, g, b, a)
			}
		}
	}
}

func drawPremulZ(bits []byte, w, h, x, y, sz int, r, g, b, a uint8) {
	if sz < 3 {
		sz = 3
	}
	for i := 0; i <= sz; i++ {
		blendPremulPixel(bits, w, h, x+i, y, r, g, b, a)
		blendPremulPixel(bits, w, h, x+i, y+sz, r, g, b, a)
		blendPremulPixel(bits, w, h, x+sz-i, y+i, r, g, b, a)
	}
}

// drawPremulWaterSplash renders a soft translucent aqua-white water mist cloud,
// an expanding luminous ripple ring, and swirling splash bubbles to seamlessly
// mask silhouette changes during the blue-whale transformation.
func drawPremulWaterSplash(bits []byte, w, h, cx, cy int, scale, p float64) {
	if p <= 0.005 || p >= 0.995 {
		return
	}
	easeOut := 1.0 - (1.0-p)*(1.0-p)
	env := math.Pow(math.Sin(p*math.Pi), 1.25)

	// 1. Soft radial mist glow + expanding luminous aqua ring in one tight bounding loop
	mistR := (32.0 + 26.0*easeOut) * scale
	ringR := (14.0 + 42.0*easeOut) * scale
	ringW := 5.5 * scale
	maxR := int(math.Ceil(math.Max(mistR, ringR+ringW*2.2)))

	y0 := cy - maxR
	if y0 < 0 {
		y0 = 0
	}
	y1 := cy + maxR
	if y1 >= h {
		y1 = h - 1
	}
	x0 := cx - maxR
	if x0 < 0 {
		x0 = 0
	}
	x1 := cx + maxR
	if x1 >= w {
		x1 = w - 1
	}

	invMistR := 1.0 / mistR
	invRingW2 := 1.0 / (2.0 * ringW * ringW)
	mistPeak := 205.0 * env
	ringPeak := 175.0 * math.Sin(p*math.Pi) * (1.0 - 0.35*p)

	for y := y0; y <= y1; y++ {
		dy := float64(y - cy)
		dy2 := dy * dy
		for x := x0; x <= x1; x++ {
			dx := float64(x - cx)
			d2 := dx*dx + dy2
			dist := math.Sqrt(d2)

			var aMist float64
			if dist < mistR {
				u := 1.0 - dist*invMistR
				aMist = mistPeak * u * u
			}
			dr := dist - ringR
			aRing := ringPeak * math.Exp(-(dr*dr)*invRingW2)

			totA := aMist + aRing
			if totA < 1.0 {
				continue
			}
			if totA > 230.0 {
				totA = 230.0
			}
			// Bright ice-white center transitioning into luminous sky-aqua edges
			core := animClamp01(1.0 - dist*invMistR*1.15)
			r := uint8(165.0 + 82.0*core)
			g := uint8(226.0 + 26.0*core)
			b := uint8(255)
			blendPremulPixel(bits, w, h, x, y, r, g, b, uint8(totA))
		}
	}

	// 2. Swirling water splash droplets & bubbles radiating outward
	for k := 0; k < 10; k++ {
		ang := float64(k)*(math.Pi*2.0/10.0) + 0.55*p
		orbit := (12.0 + 44.0*easeOut) * (0.76 + 0.24*float64(k%3)/2.0) * scale
		bx := cx + int(math.Cos(ang)*orbit)
		by := cy + int(math.Sin(ang)*orbit*0.86)
		rad := int((2.6 + float64(k%3)*1.3) * scale * (0.75 + 0.35*math.Sin(p*math.Pi)))
		al := uint8(215.0 * math.Sin(p*math.Pi))
		drawPremulBubble(bits, w, h, bx, by, rad, al)
	}
}
