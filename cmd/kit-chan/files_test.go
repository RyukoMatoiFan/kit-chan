//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestReadAttachment(t *testing.T) {
	dir := t.TempDir()

	good := filepath.Join(dir, "notes.md")
	writeFile(t, good, "# Привет\nСодержимое файла.")
	text, name, err := readAttachment(good)
	if err != nil {
		t.Fatalf("valid .md rejected: %v", err)
	}
	if name != "notes.md" || text != "# Привет\nСодержимое файла." {
		t.Fatalf("got name=%q text=%q", name, text)
	}

	upper := filepath.Join(dir, "UPPER.TXT")
	writeFile(t, upper, "plain text")
	if _, _, err := readAttachment(upper); err != nil {
		t.Fatalf("uppercase .TXT rejected: %v", err)
	}

	bom := filepath.Join(dir, "bom.txt")
	writeFile(t, bom, "\uFEFFwith bom")
	text, _, err = readAttachment(bom)
	if err != nil || strings.HasPrefix(text, "\uFEFF") {
		t.Fatalf("BOM handling: err=%v text=%q", err, text)
	}

	bad := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(bad, []byte{0xFF, 0xFE, 0x41}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readAttachment(bad); err == nil || err.Error() != T("err.unreadable") {
		t.Fatalf("non-UTF8 not rejected: %v", err)
	}

	wrong := filepath.Join(dir, "pic.png")
	writeFile(t, wrong, "x")
	if _, _, err := readAttachment(wrong); err == nil || err.Error() != T("err.file_type", "pic.png") {
		t.Fatalf(".png not rejected: %v", err)
	}

	empty := filepath.Join(dir, "empty.txt")
	writeFile(t, empty, "   \n  ")
	if _, _, err := readAttachment(empty); err == nil || err.Error() != T("err.file_empty", "empty.txt") {
		t.Fatalf("whitespace file not rejected: %v", err)
	}

	big := filepath.Join(dir, "big.md")
	if err := os.WriteFile(big, make([]byte, maxAttachBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readAttachment(big); err == nil || err.Error() != T("err.file_large", "big.md", humanSize(maxAttachBytes+1), humanSize(maxAttachBytes)) {
		t.Fatalf("oversized file not rejected: %v", err)
	}

	if _, _, err := readAttachment(dir); err == nil {
		t.Fatal("directory accepted")
	}
	if _, _, err := readAttachment(filepath.Join(dir, "missing.txt")); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestAttachmentReadDetectsBOMAndCRLF(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "win.txt")
	writeFile(t, orig, "\uFEFFline1\r\nline2\r\n")
	text, name, hasBOM, isCRLF, err := readAttachmentEx(orig)
	if err != nil {
		t.Fatalf("readAttachmentEx: %v", err)
	}
	if name != "win.txt" || !hasBOM || !isCRLF || text != "line1\r\nline2\r\n" {
		t.Fatalf("unexpected attachment metadata: name=%q hasBOM=%v isCRLF=%v text=%q", name, hasBOM, isCRLF, text)
	}
}

func TestHideFromCaptureDefaultAndToggle(t *testing.T) {
	if defaultAppSettings().HideFromCapture {
		t.Fatal("HideFromCapture should default to false so screenshots work out of the box")
	}
	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	if st.load().HideFromCapture {
		t.Fatal("fresh store should have HideFromCapture=false")
	}
	_, err := st.update(func(s *appSettings) { s.HideFromCapture = true })
	if err != nil {
		t.Fatalf("update settings: %v", err)
	}
	if !st.load().HideFromCapture {
		t.Fatal("HideFromCapture=true was not persisted")
	}
	c := hiddenChat(t)
	if c.hideFromCapture || c.excludeCaptureOK {
		t.Fatalf("chatWindow should start capturable by default: hide=%v ok=%v", c.hideFromCapture, c.excludeCaptureOK)
	}
	c.setHideFromCapture(true)
	if !c.hideFromCapture {
		t.Fatal("setHideFromCapture(true) did not set flag")
	}
	c.setHideFromCapture(false)
	if c.hideFromCapture || c.excludeCaptureOK {
		t.Fatalf("setHideFromCapture(false) did not reset flags: hide=%v ok=%v", c.hideFromCapture, c.excludeCaptureOK)
	}
}

func TestDecodeBMPAndDIBAndLoadImage(t *testing.T) {
	// Build a minimal 2x2 24bpp bottom-up BMP (red top-left, blue bottom-right).
	const w, h = 2, 2
	stride := ((w*3 + 3) / 4) * 4 // 8 bytes per row
	pixSize := stride * h
	var bmp bytes.Buffer
	bmp.WriteString("BM")
	binary.Write(&bmp, binary.LittleEndian, uint32(54+pixSize))
	binary.Write(&bmp, binary.LittleEndian, uint32(0))
	binary.Write(&bmp, binary.LittleEndian, uint32(54))
	// BITMAPINFOHEADER
	binary.Write(&bmp, binary.LittleEndian, uint32(40))
	binary.Write(&bmp, binary.LittleEndian, int32(w))
	binary.Write(&bmp, binary.LittleEndian, int32(h)) // positive = bottom-up
	binary.Write(&bmp, binary.LittleEndian, uint16(1))
	binary.Write(&bmp, binary.LittleEndian, uint16(24))
	binary.Write(&bmp, binary.LittleEndian, uint32(0)) // BI_RGB
	binary.Write(&bmp, binary.LittleEndian, uint32(pixSize))
	binary.Write(&bmp, binary.LittleEndian, int32(0))
	binary.Write(&bmp, binary.LittleEndian, int32(0))
	binary.Write(&bmp, binary.LittleEndian, uint32(0))
	binary.Write(&bmp, binary.LittleEndian, uint32(0))
	// Bottom row (y=1): (0,1)=green, (1,1)=blue (BGR order)
	row1 := make([]byte, stride)
	row1[0], row1[1], row1[2] = 0, 255, 0
	row1[3], row1[4], row1[5] = 255, 0, 0
	bmp.Write(row1)
	// Top row (y=0): (0,0)=red, (1,0)=white
	row0 := make([]byte, stride)
	row0[0], row0[1], row0[2] = 0, 0, 255
	row0[3], row0[4], row0[5] = 255, 255, 255
	bmp.Write(row0)

	img, err := decodeBMP(bmp.Bytes())
	if err != nil {
		t.Fatalf("decodeBMP: %v", err)
	}
	r, g, b, _ := img.At(0, 0).RGBA()
	if r>>8 != 255 || g>>8 != 0 || b>>8 != 0 {
		t.Fatalf("top-left pixel = (%d,%d,%d), want red", r>>8, g>>8, b>>8)
	}
	r, g, b, _ = img.At(1, 1).RGBA()
	if r>>8 != 0 || g>>8 != 0 || b>>8 != 255 {
		t.Fatalf("bottom-right pixel = (%d,%d,%d), want blue", r>>8, g>>8, b>>8)
	}

	// Also test loadImageFileAsJPEG on a PNG with transparency.
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "sample.png")
	src := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	src.SetNRGBA(4, 4, color.NRGBA{R: 50, G: 120, B: 220, A: 180})
	var pbuf bytes.Buffer
	if err := png.Encode(&pbuf, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pngPath, pbuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	jpgBytes, err := loadImageFileAsJPEG(pngPath)
	if err != nil {
		t.Fatalf("loadImageFileAsJPEG: %v", err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(jpgBytes))
	if err != nil {
		t.Fatalf("jpeg.Decode: %v", err)
	}
	if decoded.Bounds().Dx() != 16 || decoded.Bounds().Dy() != 16 {
		t.Fatalf("decoded size = %v", decoded.Bounds())
	}
}
