//go:build windows

package main

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"unsafe"
)

func TestCharFormat2WSize(t *testing.T) {
	if got := unsafe.Sizeof(charFormat2W{}); got != 116 {
		t.Fatalf("unsafe.Sizeof(charFormat2W{}) = %d, want 116", got)
	}
}

func TestPremultipliedSpriteAndHitPad(t *testing.T) {
	// Draw a 10x10 opaque square (A=255 -> 65535 in 16-bit RGBA) and a
	// semi-transparent border so both full-opacity and alpha scaling are verified.
	src := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 11; y < 21; y++ {
		for x := 11; x < 21; x++ {
			a := uint8(255)
			if x == 11 || x == 20 {
				a = 200
			}
			src.SetNRGBA(x, y, color.NRGBA{R: 120, G: 180, B: 240, A: a})
		}
	}
	d := buildPremultipliedSprite(src, 32, 6)
	if d.W != 44 || d.H != 44 {
		t.Fatalf("sprite size = %dx%d, want 44x44", d.W, d.H)
	}
	// Center pixel (15+6, 15+6) must be fully opaque (A=255), never overflowed to 0.
	centerIdx := ((15+6)*int(d.W) + (15 + 6)) * 4
	if d.bits[centerIdx+3] != 255 {
		t.Fatalf("center opaque pixel alpha = %d, want 255", d.bits[centerIdx+3])
	}

	// Verify premultiplication invariant: B, G, R <= A for every pixel.
	hitPadCount := 0
	opaqueCount := 0
	for i := 0; i < len(d.bits); i += 4 {
		b, g, r, a := d.bits[i], d.bits[i+1], d.bits[i+2], d.bits[i+3]
		if b > a || g > a || r > a {
			t.Fatalf("pixel %d violates premultiplied alpha: BGRA=(%d,%d,%d,%d)", i/4, b, g, r, a)
		}
		if a == 1 {
			if b != 0 || g != 0 || r != 0 {
				t.Fatalf("hit-pad pixel %d should have zero RGB, got (%d,%d,%d)", i/4, r, g, b)
			}
			hitPadCount++
		} else if a >= 20 {
			opaqueCount++
		}
	}
	if opaqueCount == 0 {
		t.Fatal("expected opaque pixels")
	}
	if hitPadCount == 0 {
		t.Fatal("expected invisible alpha=1 hit-pad pixels around silhouette")
	}
	// Far corner (0,0) must remain completely transparent (alpha=0).
	if d.bits[3] != 0 {
		t.Fatalf("far corner alpha = %d, want 0", d.bits[3])
	}
}

func TestClampToRect(t *testing.T) {
	wa := rect{Left: 1920, Top: 0, Right: 3840, Bottom: 1040}
	x, y := clampToRect(4000, 1200, 140, 140, wa, 8)
	if x != 3840-8-140 || y != 1040-8-140 {
		t.Fatalf("clamped right/bottom = (%d,%d)", x, y)
	}
	x, y = clampToRect(1800, -50, 140, 140, wa, 8)
	if x != 1928 || y != 8 {
		t.Fatalf("clamped left/top = (%d,%d)", x, y)
	}
}

func TestHistoryStoreRoundTripAndCap(t *testing.T) {
	hs := &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	if got := hs.load(); len(got) != 0 {
		t.Fatalf("empty load = %d", len(got))
	}

	var msgs []chatMessage
	for i := 0; i < 40; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		msgs = append(msgs, chatMessage{Role: role, Content: fmt.Sprintf("msg-%d", i)})
	}
	if err := hs.save(msgs); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded := hs.load()
	if len(loaded) != maxSavedHistory {
		t.Fatalf("loaded %d messages, want %d", len(loaded), maxSavedHistory)
	}
	if loaded[0].Content != "msg-10" || loaded[len(loaded)-1].Content != "msg-39" {
		t.Fatalf("unexpected slice: first=%q last=%q", loaded[0].Content, loaded[len(loaded)-1].Content)
	}

	// Corrupt JSON must not crash.
	if err := os.WriteFile(hs.path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := hs.load(); len(got) != 0 {
		t.Fatalf("corrupt load = %d, want 0", len(got))
	}

	if err := hs.clear(); err != nil {
		t.Fatalf("clear: %v", err)
	}
}

func TestPendingDropByMonotonicID(t *testing.T) {
	c := &chatWindow{}
	c.addEntry(eMeta, "hi")
	c.addEntry(eYou, "q1")
	pid := c.addEntry(eMeta, "Thinking…")
	c.pendingID = pid
	// Insert another entry before dropping pending (simulating out-of-order meta).
	c.addEntry(eMeta, "status")
	c.dropPending()
	if c.pendingID != 0 {
		t.Fatal("pendingID not cleared")
	}
	for _, e := range c.entries {
		if e.id == pid {
			t.Fatal("pending entry not removed")
		}
	}
	if len(c.entries) != 3 {
		t.Fatalf("entries len = %d, want 3", len(c.entries))
	}
}
