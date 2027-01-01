package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalSearchCommands(t *testing.T) {
	c := chatWindow{runner: &agentRunner{}}
	for _, cancel := range []string{"Отмена", "не надо!", "передумала", "Я передумал"} {
		c.refineSearch = true
		if !c.routeLocal(cancel) || c.refineSearch || c.busy {
			t.Fatal(cancel)
		}
	}
	for _, topic := range []string{"нет звука", "смени тему", "как открыть настройки?", "другой вопрос"} {
		if searchRefinement(topic) {
			t.Fatal(topic)
		}
	}
	c.refineSearch = true
	for _, pair := range []string{"«»", "\"\"", "''", "„“", "“”"} {
		q := []rune(pair)
		for _, name := range []string{"Отмена", "Нет звука", "смени тему", "не надо"} {
			quoted := string(q[0]) + name + string(q[1])
			s := "Найди файл " + quoted
			if cancelCommand(s) || !c.localRequest(s) || localTask(s) != "files" || localFileQuery(s) != name || !searchRefinement(quoted) || searchRefinement(s) {
				t.Fatal(s)
			}
		}
	}
	if !searchRefinement("файл.pdf") {
		t.Fatal("filename refinement lost")
	}
	if !c.localRequest("нет звука") || localTask("нет звука") != "no_sound" {
		t.Fatal("lost playbook")
	}
}

func TestDownloadsExplicitOnly(t *testing.T) {
	e, d, _ := newLedger(t)
	folder := filepath.Join(d, "Downloads")
	mustOK(t, os.Mkdir(folder, 0700))
	e.Policy.KnownFolders = []string{folder}
	putFile(t, filepath.Join(folder, "unrelated.txt"), "hidden")
	c, w := localModel(t, func(int) (int, string) { return 200, okReply("done") })
	r := newFSAgentRunner(c, e)
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Найди файл отчёт", false}, {"Найди файл „Downloads“", false}, {"последний скачанный файл", true}, {"что в загрузках", true},
	} {
		_, err := r.Run(context.Background(), evalRequest(tc.text))
		mustOK(t, err)
		if strings.Contains(<-w, "unrelated.txt") != tc.want {
			t.Fatal(tc.text)
		}
	}
}

func TestWarmTLS(t *testing.T) {
	var heads atomic.Int32
	var peer atomic.Value
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat" {
			t.Error("redirect followed")
			return
		}
		if r.Method == "HEAD" {
			if r.Header.Get("Authorization") != "" {
				t.Error("credential on warmup")
			}
			if heads.Add(1) == 1 {
				peer.Store(r.RemoteAddr)
			}
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(302)
			return
		}
		if r.RemoteAddr != peer.Load() {
			t.Error("connection not reused")
		}
		w.Write([]byte(okReply("ok")))
	}))
	defer s.Close()
	c := &apiClient{hc: s.Client(), warm: &warmGate{}}
	ctx := context.Background()
	c.prewarm(ctx, "key", true)
	c.endpoint = s.URL + "/chat"
	c.prewarm(ctx, " ", true)
	c.prewarm(ctx, "key", false)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	c.prewarm(cancelled, "key", true)
	if heads.Load() != 0 || !c.warm.last.IsZero() {
		t.Fatal("unexpected warmup")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.withThinking(true).prewarm(ctx, "key", true) }()
	}
	wg.Wait()
	if heads.Load() != 1 {
		t.Fatal(heads.Load())
	}
	_, err := c.complete(ctx, "key", nil)
	mustOK(t, err)
}

func TestWarmTimeout(t *testing.T) {
	started := make(chan struct{})
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer s.Close()
	c := &apiClient{hc: s.Client(), endpoint: s.URL, warm: &warmGate{}}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	c.prewarm(ctx, "key", true)
	select {
	case <-started:
	default:
		t.Fatal("no request")
	}
	if ctx.Err() != context.DeadlineExceeded {
		t.Fatal(ctx.Err())
	}
}

func TestUsageAccounting(t *testing.T) {
	const private = "PRIVATE_TEXT C:\\secret.txt https://private.invalid"
	for _, tc := range []struct{ usage, source string }{
		{"", "unknown"}, {`,"usage":{"prompt_tokens":0,"completion_tokens":0}`, "unknown"},
		{`,"usage":{"prompt_cache_hit_tokens":0}`, "prompt_cache_hit_tokens"},
		{`,"usage":{"prompt_tokens_details":{"cached_tokens":0}}`, "cached_tokens"},
	} {
		c, _ := localModel(t, func(i int) (int, string) {
			if i == 1 {
				return 503, "{}"
			}
			return 200, strings.TrimSuffix(okReply("done"), "}") + tc.usage + "}"
		})
		var st spendStats
		c.onUsage = func(_, _, _ string, u tokenUsage) { st.record(private, private, private, u, time.Now()) }
		_, err := c.streamComplete(context.Background(), "fixture", []chatMessage{{Role: "user", Content: private, Image: []byte("screenshot")}}, nil)
		mustOK(t, err)
		m := st.Last
		if m.UsageKnown != (tc.usage != "") || m.CacheHitSource != tc.source || m.Attempts != 2 || st.TotalRequests != 1 || m.TTFT == nil || m.Final == nil || *m.TTFT > *m.Final {
			t.Fatal(m)
		}
		data, err := json.Marshal(st)
		mustOK(t, err)
		for _, v := range []string{"PRIVATE_TEXT", "secret.txt", "https:", "private.invalid", "screenshot", "c2NyZWVuc2hvdA", "fixture"} {
			if strings.Contains(string(data), v) {
				t.Fatal("private usage")
			}
		}
	}
}

func TestInterruptedUsage(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		c, _ := localModel(t, func(int) (int, string) { return 200, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n" })
		var st spendStats
		c.onUsage = func(_, _, _ string, u tokenUsage) { st.record("deepseek", "", "", u, time.Now()) }
		reply, err := c.streamComplete(ctx, "fixture", nil, func(string) {
			if stop {
				cancel()
			}
		})
		cancel()
		m := st.Last
		ae, ok := err.(*apiError)
		if !ok || (stop && ae.Kind != errKindCancelled) || (!stop && ae.Kind != errKindStreamBroken) || st.InterruptedChunks != 1 || reply != "partial" || !m.Interrupted || m.OutputChunks != 1 || m.UsageKnown || m.TTFT == nil || m.Final != nil {
			t.Fatal(err, m)
		}
	}
}

func TestThinkingTurnContract(t *testing.T) {
	c, w := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 200, pairJSON
		}
		return 200, okReply("done")
	})
	var m usageRecord
	c.onUsage = func(_, _, _ string, u tokenUsage) { m = u.meta }
	r := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) { return chatMessage{Content: "observed"}, nil }}
	req := agentRequest{APIKey: "fixture", UserText: "start", Modes: agentModes{thinking: "deep"}, MaxSteps: 2}
	out, err := r.Run(context.Background(), req)
	mustOK(t, err)
	<-w
	final := decodeRequest(t, w, false)
	if final.ToolChoice != "none" || len(final.Tools) == 0 || len(final.Messages) != 4 || final.Messages[1].Reasoning != "think" || final.Messages[2].ID != "a" || final.Messages[3].ID != "b" {
		t.Fatal("forced final replay")
	}
	if m.TTFT == nil || m.Fact == nil || m.Final == nil || *m.TTFT > *m.Fact || *m.Fact > *m.Final {
		t.Fatal(m)
	}
	if out.UpdatedHistory[1].ReasoningContent != "think" {
		t.Fatal("early reset")
	}
	hs := historyStore{path: filepath.Join(t.TempDir(), "history.json")}
	mustOK(t, hs.save(out.UpdatedHistory))
	raw, err := os.ReadFile(hs.path)
	mustOK(t, err)
	if strings.Contains(string(raw), "reasoning_content") || strings.Contains(string(raw), "think") || !strings.Contains(string(raw), "start") {
		t.Fatal("disk history")
	}
	req.UserText = "next"
	req.History = out.UpdatedHistory
	next, err := r.Run(context.Background(), req)
	mustOK(t, err)
	for _, msg := range next.UpdatedHistory {
		if msg.ReasoningContent != "" {
			t.Fatal("stale reasoning")
		}
	}
	if strings.Contains(<-w, "reasoning_content") {
		t.Fatal("cross-turn replay")
	}
}

func TestHistoryDowngrade(t *testing.T) {
	for _, rejectAgain := range []bool{false, true} {
		c, w := localModel(t, func(i int) (int, string) {
			if i == 1 || rejectAgain {
				return 400, `{"error":{"message":"invalid tool_calls PRIVATE"}}`
			}
			return 200, okReply("done")
		})
		msgs := []chatMessage{{Role: "user", Content: "first"}, {Role: "assistant", ToolCalls: []toolCall{{ID: "a"}}}, {Role: "tool", ToolCallID: "a"}, {Role: "user", Content: "second"}}
		got, err := c.completeWithTools(context.Background(), "fixture", msgs, probeTools, nil)
		if (err != nil) != rejectAgain || err != nil && strings.Contains(err.Error(), "PRIVATE") || len(w) != 2 || !got.Usage.meta.HistoryFallback || got.Usage.meta.Attempts != 2 {
			t.Fatal("unbounded or unsafe fallback")
		}
		<-w
		req := decodeRequest(t, w, false)
		if len(req.Messages) != 2 || string(req.Messages[0].Content) != `"first"` || string(req.Messages[1].Content) != `"second"` || len(req.Tools) > 0 {
			t.Fatal("lost user messages")
		}
	}
}

func TestThinkingTimers(t *testing.T) {
	c := hiddenChat(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c.reqCancel = cancel
	c.busy = true
	c.fitWindow()
	start := time.Now()
	c.startThinking(start, false)
	check := func(key string, delayed bool) {
		t.Helper()
		if c.progress != T(key) || getWindowText(c.hProgress) != T(key) || c.delayed != delayed {
			t.Fatal(key, c.progress, c.delayed)
		}
		for _, h := range []uintptr{c.hWait, c.hStop} {
			if (getWindowLongPtr(h, gwlStyle)&wsVisible != 0) != delayed {
				t.Fatal("button visibility", key)
			}
		}
	}
	check("chat.thinking", false)
	c.onThinkTimer(timerSlowThink, start.Add(9*time.Second))
	check("chat.thinking", false)
	c.onThinkTimer(timerSlowThink, start.Add(10*time.Second))
	check("chat.thinking_slow", false)
	c.onThinkTimer(timerDelayedThink, start.Add(39*time.Second))
	check("chat.thinking_slow", false)
	c.onThinkTimer(timerDelayedThink, start.Add(40*time.Second))
	check("chat.thinking_delayed", true)
	before := time.Now()
	sendMsg(c.hwnd, wmCommand, idWait, 0)
	check("chat.thinking", false)
	if ctx.Err() != nil || !c.slowAt.IsZero() || c.delayAt.Before(before.Add(40*time.Second)) {
		t.Fatal("wait did not renew deadline")
	}
	c.onThinkTimer(timerDelayedThink, before)
	check("chat.thinking", false)
	c.onThinkTimer(timerDelayedThink, c.delayAt)
	check("chat.thinking_delayed", true)
	sendMsg(c.hwnd, wmCommand, idStop, 0)
	if ctx.Err() != context.Canceled || !c.reveal.cancelled || c.delayed || !c.delayAt.IsZero() || !c.slowAt.IsZero() {
		t.Fatal("stop")
	}
}

func TestFileProgress(t *testing.T) {
	for _, tc := range []struct{ op, path, phase, key string }{
		{"read_document", "book.XLSX", "started", "table"}, {"read_text_file", "table.csv", "started", "table"},
		{"read_document", "notes.pdf", "started", "read"}, {"edit_text_file", "note.txt", "succeeded", "saving"}, {"create_file", "note.txt", "succeeded", "saving"},
	} {
		ev := describeStep(safetyCall(t, tc.op, map[string]string{"path": tc.path}))
		ev.Phase = tc.phase
		if progressText(ev) != T("status."+tc.key) {
			t.Fatal(tc, ev)
		}
	}
}
