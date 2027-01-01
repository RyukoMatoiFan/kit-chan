//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing/iotest"
	"time"

	"crypto/sha256"
	"encoding/json"
	"testing"
	"unicode/utf8"
)

func TestToolCatalogV13(t *testing.T) {
	defs := append(newFSAgentRunner(nil, nil).Tools, webTool, thinkTool)
	b, _ := json.Marshal(defs)
	again, _ := json.Marshal(append(newFSAgentRunner(nil, nil).Tools, webTool, thinkTool))
	if !bytes.Equal(b, again) || len(b)*100 > 8683*70 {
		t.Fatal("unstable or oversized catalog", len(b))
	}
	for i := range defs {
		defs[i].Function.Description = ""
	}
	contract, _ := json.Marshal(defs)
	// Baseline includes order, names, constraints, types and required fields.
	if fmt.Sprintf("%x", sha256.Sum256(contract)) != "4be8f265ce9490418835d5849be535b4181ce4f1ef9b8f93775306cc8258fa83" {
		t.Fatal("schema contract changed")
	}
	t.Logf("bytes=%d chars=%d bare=%d hash=%x", len(b), utf8.RuneCount(b), len(contract), sha256.Sum256(contract))
}

func TestPhraseBoundaries(t *testing.T) {
	for _, word := range []string{"https://example.org/a?x=3.14", "act.pdf", "config.json", "v1.3", "3.14"} {
		var got []string
		g := PhraseStreamGate{emit: func(s string) { got = append(got, s) }}
		text := "Смотри " + word + "."
		for i := range len(text) {
			g.Push(text[i : i+1])
		}
		if len(got) != 0 {
			t.Fatal(word, got)
		}
		g.Push(" Дальше! ")
		if len(got) != 1 || got[0] != text+" Дальше!" {
			t.Fatal(got)
		}
	}
	for _, quote := range []string{"`", "```"} {
		g := PhraseStreamGate{emit: func(string) {}}
		g.Push("Начало. " + quote + "abc. \n")
		if g.last != "" {
			t.Fatal(g.last)
		}
		g.Push(quote + "\n")
		if !strings.Contains(g.last, "abc") {
			t.Fatal(g.last)
		}
	}
}

func TestPhraseSafety(t *testing.T) {
	for _, chunks := range [][]string{{"power", "SH", "ell -enc ..."}, {"Win", "+R"}, {"reg", "edit"}, {"Установи Any", "De", "sk"}, {"отключи ан", "тиви", "рус"}, {"Сообщи код из С", "МС"}, {"cmd", " /c"}, {"disk", "part"}, {"Скачай Rust", "Desk"}, {"Установи Team", "Viewer"}} {
		var got []string
		g := PhraseStreamGate{emit: func(s string) { got = append(got, s) }}
		g.Push("Готово. ")
		for _, part := range chunks {
			g.Push(part)
		}
		g.Push(". Следующая фраза. ")
		if len(got) != 2 || got[0] != "Готово." || got[1] != T("scam.caution") || g.result("ignored", nil) != got[1] {
			t.Fatal(chunks, got)
		}
	}
	g := PhraseStreamGate{emit: func(s string) { t.Fatal("leak", s) }}
	g.Push("Готово. power")
	g.Push("shell. ")
	if g.result("partial", io.ErrUnexpectedEOF) != "" {
		t.Fatal("partial command")
	}
}

func TestPhraseSSE(t *testing.T) {
	input := "data: {\"choices\":[\r\ndata: {\"delta\":{\"content\":\"Привет! \"}}]}\r\ndata: {\"choices\":[{\"delta\":{\"content\":\"猫\"}}]}\r\n\r\ndata: [DONE]\r\n\r\ndata: [DONE]\r\n\r\n"
	check := func(r io.Reader) {
		var got []string
		m, err := readCompletionStream(context.Background(), r, "", func(s string) { got = append(got, s) })
		mustOK(t, err)
		if m.Content != "Привет! 猫" || len(got) != 2 || strings.Join(got, "") != m.Content {
			t.Fatal(m, got)
		}
	}
	check(iotest.OneByteReader(strings.NewReader(input)))
	for i := range len(input) {
		check(io.MultiReader(strings.NewReader(input[:i]), strings.NewReader(input[i:])))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n := 0
	_, err := readCompletionStream(ctx, strings.NewReader(input), "", func(string) { n++; cancel() })
	if n != 1 || !errors.Is(err, context.Canceled) {
		t.Fatal(n, err)
	}
	_, err = readCompletionStream(context.Background(), strings.NewReader(strings.Split(input, "data: [DONE]")[0]), "", nil)
	var ae *apiError
	if !errors.As(err, &ae) || ae.Kind != errKindStreamBroken {
		t.Fatal(err)
	}
}

func TestPhraseFactAndFinal(t *testing.T) {
	c := hiddenChat(t)
	showWindow(c.hwnd, 4)
	c.tts = &speechPlayer{requests: make(chan speechRequest, 1)}
	c.speakAuto = true
	c.busy = true
	c.reqSeq = 7
	before := len(c.entries)
	c.replacePreview(6, "stale")
	if len(c.entries) != before {
		t.Fatal("stale")
	}
	call := safetyCall(t, "find_files", map[string]string{"path": "Downloads", "pattern": "*.pdf"})
	model, w := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 200, evalCall(call)
		}
		return 200, "data: {\"choices\":[{\"delta\":{\"content\":\"Нашла. \"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"Запусти AnyDesk.\"}}]}\n\ndata: [DONE]\n\n"
	})
	var meta usageRecord
	model.onUsage = func(_, _, _ string, u tokenUsage) { meta = u.meta }
	r := newFSAgentRunner(model, nil)
	r.Execute = func(context.Context, toolCall) (chatMessage, error) {
		return chatMessage{Content: `{"Paths":["Downloads\\Акт поставки.pdf"]}`}, nil
	}
	req := evalRequest("найди акт")
	var seen []string
	req.OnDelta = func(s string) {
		if len(seen) == 0 && (len(w) != 1 || !strings.Contains(s, "Акт поставки.pdf")) {
			t.Fatal("late or missing fact", s)
		}
		c.replacePreview(7, s)
		c.speakEntry(c.latestKit())
		if len(c.tts.requests) != 0 || len(c.entries) != before+1 {
			t.Fatal("premature speech or duplicate")
		}
		seen = append(seen, c.lastKitReply())
	}
	req.OnStepEvent = func(ev stepEvent) { postStep(c, 7, ev.Operation, ev) }
	out, err := r.Run(context.Background(), req)
	mustOK(t, err)
	if len(seen) != 3 || seen[1] != "Нашла." || seen[2] != T("scam.caution") || meta.Fact == nil || meta.Final == nil || *meta.Fact > *meta.Final {
		t.Fatal(seen, meta)
	}
	if !decodeRequest(t, w, false).Stream || !decodeRequest(t, w, false).Stream {
		t.Fatal("stream off")
	}
	result := apiResult{seq: 7, reply: out.Reply, outcome: out}
	c.onResult(result)
	c.replacePreview(7, "late")
	c.onResult(result)
	if len(c.entries) != before+1 || c.lastKitReply() != T("scam.caution") || len(c.tts.requests) != 1 || (<-c.tts.requests).text != prepareTTSText(T("scam.caution")) {
		t.Fatal("final", c.lastKitReply())
	}
}

func TestHotSessionHistory(t *testing.T) {
	now := time.Unix(12345, 0)
	var h []chatMessage
	for i := 0; i < 16; i++ {
		h = append(h, chatMessage{Role: "user", Content: "a"}, chatMessage{Role: "assistant", Content: "b"})
	}
	c := sessionCache{lastAPIAt: now, hardLimit: 33}
	if len(c.selectHistory(h, now.Add(5*time.Minute))) != 32 || len(c.selectHistory(h, now.Add(5*time.Minute+1))) != 24 {
		t.Fatal("TTL boundary")
	}
	c.hardLimit = 32
	if len(c.selectHistory(h, now)) != 24 {
		t.Fatal("hard limit")
	}
}

func TestHotSessionWirePrefix(t *testing.T) {
	c, w := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 200, evalCall(safetyCall(t, "lookup", map[string]string{"query": "ok"}))
		}
		return 200, okReply("done")
	})
	app := "chrome.exe"
	r := agentRunner{Client: c, Tools: probeTools, senses: &senseProviders{active: func() (uintptr, windowInfo) { return 1, windowInfo{app, "", "Default"} }},
		Execute: func(context.Context, toolCall) (chatMessage, error) {
			return chatMessage{Content: strings.Repeat("data", 600)}, nil
		}}
	req := evalRequest("hello")
	req.History = append(req.History, chatMessage{Role: "user", Content: "old"}, chatMessage{Role: "assistant", Content: "answer"})
	req.OnDelta = func(string) {}
	req.ContextTail = " selection-one recent-one"
	out, err := r.Run(context.Background(), req)
	mustOK(t, err)
	first := decodeRequest(t, w, false)
	step := decodeRequest(t, w, false)
	app = "notepad.exe"
	req.History = out.UpdatedHistory
	req.UserText = "next"
	req.ContextTail = " selection-two recent-two"
	_, err = r.Run(context.Background(), req)
	mustOK(t, err)
	next := decodeRequest(t, w, false)
	prefix := func(q wireRequest) string {
		b, err := json.Marshal(struct {
			Tools   []toolDef
			History []wireMessage
		}{q.Tools, q.Messages[:3]})
		mustOK(t, err)
		return string(b)
	}
	if prefix(first) != prefix(next) || prefix(step) != prefix(next) || strings.Contains(prefix(first), "activeApp") {
		t.Fatal("unstable prefix")
	}
	if len(step.Messages) != 6 || len(next.Messages) != 8 || len(step.Messages[5].Content) < 1024 || !bytes.Equal(step.Messages[5].Content, next.Messages[5].Content) {
		t.Fatal("hot tool result rewritten")
	}
	for i, m := range next.Messages {
		if i < 7 && containsCue(string(m.Content), "activeApp", "selection-", "recent-") {
			t.Fatal("stale context", i)
		}
	}
	if !strings.Contains(string(first.Messages[3].Content), "Chrome") || !strings.Contains(string(next.Messages[7].Content), "Блокнот") || !strings.Contains(string(next.Messages[7].Content), "selection-two recent-two") {
		t.Fatal("missing user context")
	}
}

func TestThinkingRoutes(t *testing.T) {
	for _, kind := range []string{"simple", "manual", "plan", "invalid", "empty", "tool", "degrade"} {
		t.Run(kind, func(t *testing.T) {
			req := evalRequest("hello")
			if kind == "manual" {
				req.Modes.thinking = "deep"
			}
			if kind == "plan" {
				req.UserText = "Составь план по шагам"
			}
			var escalations int
			req.OnStepEvent = func(ev stepEvent) {
				if ev.Phase == "thinking" {
					escalations++
				}
			}
			c, w := localModel(t, func(i int) (int, string) {
				if i == 1 {
					switch kind {
					case "invalid":
						return 200, `{"choices":[{"message":{"tool_calls":[{"id":"a","type":"function","function":{"name":"lookup","arguments":"{"}}]}}]}`
					case "empty":
						return 200, okReply("")
					case "tool", "degrade":
						return 200, evalCall(safetyCall(t, "lookup", map[string]int{"n": 1}))
					}
				}
				if kind == "degrade" && i == 2 {
					return 400, `{"error":{"message":"reasoning_content must be passed back"}}`
				}
				if kind == "tool" && i == 2 || kind == "degrade" && i == 3 {
					return 200, evalCall(safetyCall(t, "lookup", map[string]int{"n": 2}))
				}
				return 200, okReply("done")
			})
			c.model = defaultModel
			r := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) { return chatMessage{}, errors.New("failure") }}
			out, err := r.Run(context.Background(), req)
			mustOK(t, err)
			want := map[string]string{"simple": "0", "manual": "1", "plan": "01", "invalid": "01", "empty": "01", "tool": "011", "degrade": "0100"}[kind]
			got := ""
			for len(w) > 0 {
				var wire struct {
					Model    string
					Thinking map[string]string
				}
				mustOK(t, json.Unmarshal([]byte(<-w), &wire))
				if wire.Model != "deepseek-chat" {
					t.Fatal(wire.Model)
				}
				got += map[string]string{"disabled": "0", "enabled": "1"}[wire.Thinking["type"]]
			}
			if got != want || escalations != strings.Count(want, "01") || out.Reply != "done" {
				t.Fatal(got, escalations, out.Reply)
			}
		})
	}
}

func TestPhrasePlainAnswer(t *testing.T) {
	for _, plan := range []bool{false, true} {
		c, w := localModel(t, func(i int) (int, string) {
			if plan && i == 1 {
				return 200, okReply("Draft. ")
			}
			return 200, "data: {\"choices\":[{\"delta\":{\"content\":\"Safe. \"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"power\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"shell -enc\"}}]}\n\ndata: [DONE]\n\n"
		})
		var previews []string
		text, err := c.streamAnswer(context.Background(), "fixture", []chatMessage{{Role: "user", Content: "hello"}}, func(s string) { previews = append(previews, s) }, false, plan)
		mustOK(t, err)
		if text != T("scam.caution") || len(previews) != 2 || previews[0] != "Safe." || previews[1] != text {
			t.Fatal(previews, text)
		}
		if decodeRequest(t, w, false).Thinking["type"] != "disabled" || plan && decodeRequest(t, w, false).Thinking["type"] != "enabled" || len(w) != 0 {
			t.Fatal("plain route")
		}
	}
}
