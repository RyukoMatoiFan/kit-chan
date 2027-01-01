//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"strings"
	"testing"
	"time"
)

func syntheticScreenJPEG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 64, 36))
	for y := 0; y < 36; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 4), uint8(60 + y*4), 180, 255})
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80})
	return buf.Bytes()
}

func testScreenJPEG(t *testing.T) []byte {
	t.Helper()
	return syntheticScreenJPEG()
}

func TestVisionMockSendsOnlyCurrentAttachment(t *testing.T) {
	srv, rec := newFakeAPI(t, 200, okReply("вижу"), 0)
	c := &apiClient{endpoint: srv.URL, model: "deepseek-flash", timeout: 5 * time.Second, hc: srv.Client()}
	history := []chatMessage{{Role: "user", Content: "раньше"}, {Role: "assistant", Content: "ответ"}, {Role: "user", Content: "что на экране?"}}
	outgoing := append([]chatMessage(nil), history...)
	want := testScreenJPEG(t)
	outgoing[len(outgoing)-1].Image = want
	if _, err := c.complete(context.Background(), "fake", outgoing); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(rec.body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Messages) != 3 || string(body.Messages[0].Content) != `"раньше"` {
		t.Fatal("history shape changed")
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(body.Messages[2].Content, &parts); err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "что на экране?" || parts[1].Type != "image_url" {
		t.Fatalf("wrong content parts: %#v", parts)
	}
	const prefix = "data:image/jpeg;base64,"
	if !strings.HasPrefix(parts[1].ImageURL.URL, prefix) {
		t.Fatal("JPEG data URL missing")
	}
	got, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(parts[1].ImageURL.URL, prefix))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("JPEG bytes changed")
	}
	if len(history[2].Image) != 0 {
		t.Fatal("image retained in conversation history")
	}
	if _, err := c.complete(context.Background(), "fake", history); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rec.body, []byte("image_url")) {
		t.Fatal("removed screen was sent again")
	}
}

func TestScreenPreviewAndRemove(t *testing.T) {
	var c chatWindow
	if err := c.setScreen(testScreenJPEG(t)); err != nil {
		t.Fatal(err)
	}
	if len(c.pendingJPEG()) == 0 || c.screenPreview == nil || c.screenPreview.W != 240 || c.screenPreview.H != 160 {
		t.Fatal("missing thumbnail")
	}
	c.clearScreen()
	if c.pendingJPEG() != nil || c.screenPreview != nil {
		t.Fatal("screen was not cleared")
	}
	if err := c.setScreen([]byte("not a jpeg")); err == nil {
		t.Fatal("accepted invalid JPEG")
	}
}

func TestBubbleFileFilter(t *testing.T) {
	f := bubbleFileFilter()
	if len(f) < 2 || f[len(f)-1] != 0 || f[len(f)-2] != 0 {
		t.Fatal("filter lacks double terminator")
	}
	count := 0
	for _, c := range f {
		if c == 0 {
			count++
		}
	}
	if count != 5 {
		t.Fatalf("filter contains %d terminated entries, want 4 and a final terminator", count)
	}
}
