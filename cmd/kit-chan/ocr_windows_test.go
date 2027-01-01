package main

import (
	"bytes"
	"image/png"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

func TestLiveOCR(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	screen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, screen)
	dc, _, _ := procCreateCompatibleDC.Call(screen)
	defer procDeleteDC.Call(dc)
	bmp, _, _ := procCreateCompatibleBmp.Call(screen, 820, 180)
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(dc, bmp)
	procPatBltPreview.Call(dc, 0, 0, 820, 180, 0xff0062)
	font := createFontTenths(96, 325, false, false, "Arial")
	defer procDeleteObject.Call(font)
	prev, _, _ := procSelectObject.Call(dc, font)
	r := rect{30, 20, 810, 175}
	procDrawTextW.Call(dc, uintptr(unsafe.Pointer(u16ptr("Volume Sound Delete Pay\nГромкость Звук Удалить"))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), 0)
	procSelectObject.Call(dc, prev)
	procSelectObject.Call(dc, old)
	im, err := readHBitmap(bmp)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err = png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	words, err := recognizeMasked(b.Bytes(), "en")
	if err == noOCRLanguages {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Log(words)
	ru, err := recognizeMasked(b.Bytes(), "ru")
	if err != nil {
		t.Fatal(err)
	}
	t.Log(ru)
	words = append(words, ru...)
	found, warn, block := false, false, false
	for _, w := range words {
		if w.Rect.w() <= 0 || w.Rect.h() <= 0 {
			t.Fatal(w)
		}
		switch strings.ToLower(w.Text) {
		case "volume", "sound", "громкость", "звук":
			found = true
		}
		block = block || controlRisk(w.Text) == riskBlock
		warn = warn || controlRisk(w.Text) == riskWarn
	}
	if !found || !warn || !block {
		t.Fatal("missing text or warning")
	}
}
