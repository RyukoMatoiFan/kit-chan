//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeDeepSeek records the request and replies with a canned success.
type recordedReq struct {
	method      string
	path        string
	auth        string
	contentType string
	body        []byte
	n           atomic.Int32
}

func newFakeAPI(t *testing.T, status int, respBody string, delay time.Duration) (*httptest.Server, *recordedReq) {
	t.Helper()
	rec := &recordedReq{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.n.Add(1)
		rec.method = r.Method
		rec.path = r.URL.Path
		rec.auth = r.Header.Get("Authorization")
		rec.contentType = r.Header.Get("Content-Type")
		rec.body, _ = io.ReadAll(r.Body)
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func okReply(content string) string {
	b, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{"message": map[string]string{"role": "assistant", "content": content}},
		},
	})
	return string(b)
}

func TestCompleteSuccessRequestShape(t *testing.T) {
	srv, rec := newFakeAPI(t, 200, okReply("готово — файл исправлен"), 0)
	c := &apiClient{endpoint: srv.URL, model: "deepseek-flash",
		timeout: 5 * time.Second, hc: srv.Client()}

	msgs := []chatMessage{
		{Role: "system", Content: fileSys},
		{Role: "user", Content: "<<FILE name=\"заметки.md\">>\nПривет мир\n<<END FILE>>\n\nRequest: сделай громче"},
	}
	got, err := c.complete(context.Background(), "sk-test-key", msgs)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if got != "готово — файл исправлен" {
		t.Fatalf("reply = %q", got)
	}
	if rec.method != http.MethodPost {
		t.Fatalf("method = %s", rec.method)
	}
	if rec.auth != "Bearer sk-test-key" {
		t.Fatalf("auth header = %q", rec.auth)
	}
	if !strings.HasPrefix(rec.contentType, "application/json") {
		t.Fatalf("content-type = %q", rec.contentType)
	}

	var req chatRequest
	if err := json.Unmarshal(rec.body, &req); err != nil {
		t.Fatalf("request body not JSON: %v\n%s", err, rec.body)
	}
	if req.Model != "deepseek-flash" {
		t.Fatalf("model = %q", req.Model)
	}
	if req.Stream {
		t.Fatal("stream = true, want false")
	}
	if req.Thinking["type"] != "disabled" {
		t.Fatalf("thinking = %v, want disabled", req.Thinking)
	}
	if req.MaxTokens <= 0 {
		t.Fatalf("max_tokens = %d", req.MaxTokens)
	}
	if len(req.Messages) != 2 {
		t.Fatalf("messages = %d", len(req.Messages))
	}
	if !strings.Contains(req.Messages[1].Content, "Привет мир") ||
		!strings.Contains(req.Messages[1].Content, "<<FILE") {
		t.Fatalf("file block missing from user message: %q", req.Messages[1].Content)
	}
}

func TestCompleteHTTPErrorWithBody(t *testing.T) {
	body := `{"error":{"message":"Authentication Fails, Your api key: ****xxxx is invalid","type":"authentication_error","code":"invalid_request_error"}}`
	srv, _ := newFakeAPI(t, 401, body, 0)
	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	_, err := c.complete(context.Background(), "bad", nil)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "key") {
		t.Fatalf("error should guide to the key: %v", err)
	}
	// The API key itself must never appear in the error text.
	if strings.Contains(err.Error(), "sk-") || strings.Contains(err.Error(), "bad") {
		t.Fatalf("error leaks credentials: %v", err)
	}
}

func TestCompleteHTTPErrorNonJSON(t *testing.T) {
	srv, _ := newFakeAPI(t, 502, "<html>Bad Gateway</html>", 0)
	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	_, err := c.complete(context.Background(), "k", nil)
	if err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompleteMalformedJSON(t *testing.T) {
	srv, _ := newFakeAPI(t, 200, "not json", 0)
	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	_, err := c.complete(context.Background(), "k", nil)
	if err == nil || !strings.Contains(err.Error(), "parse") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompleteEmptyChoices(t *testing.T) {
	srv, _ := newFakeAPI(t, 200, `{"choices":[]}`, 0)
	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	_, err := c.complete(context.Background(), "k", nil)
	if err == nil || !strings.Contains(err.Error(), "no choices") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompleteTimeout(t *testing.T) {
	srv, _ := newFakeAPI(t, 200, okReply("late"), 2*time.Second)
	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 300 * time.Millisecond, hc: srv.Client()}
	_, err := c.complete(context.Background(), "k", nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompleteConnRefused(t *testing.T) {
	// Closed local listener guarantees connection refused without hardcoding a port.
	srv := httptest.NewServer(http.NotFoundHandler())
	closedURL := srv.URL
	srv.Close()
	c := &apiClient{endpoint: closedURL, model: "m",
		timeout: 2 * time.Second, hc: http.DefaultClient}
	_, err := c.complete(context.Background(), "k", nil)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "panic") {
		t.Fatalf("ugly error: %v", err)
	}
}

func TestStreamCompleteSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"choices":[{"delta":{"content":"Привет"}}]}`,
			`data: {"choices":[{"delta":{"content":", мир!"}}]}`,
			`data: [DONE]`,
		}
		for _, ch := range chunks {
			io.WriteString(w, ch+"\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	t.Cleanup(srv.Close)

	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, retryDelay: time.Millisecond, hc: srv.Client()}
	var deltas []string
	got, err := c.streamComplete(context.Background(), "k", []chatMessage{{Role: "user", Content: "hi"}}, func(d string) {
		deltas = append(deltas, d)
	})
	if err != nil {
		t.Fatalf("streamComplete: %v", err)
	}
	if got != "Привет, мир!" {
		t.Fatalf("got %q", got)
	}
	if len(deltas) != 2 || deltas[0] != "Привет" || deltas[1] != ", мир!" {
		t.Fatalf("deltas = %#v", deltas)
	}
}

func TestStreamCompleteRetry429And503(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"rate limit"}}`)
			return
		}
		if n == 2 {
			w.WriteHeader(503)
			io.WriteString(w, `{"error":{"message":"overloaded"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok after retry\"}}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)

	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, retryDelay: 5 * time.Millisecond, hc: srv.Client()}
	got, err := c.streamComplete(context.Background(), "k", []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("streamComplete retry failed: %v", err)
	}
	if got != "ok after retry" || attempts.Load() != 3 {
		t.Fatalf("got=%q attempts=%d", got, attempts.Load())
	}
}

func TestStreamCompleteCancel(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	_, err := c.streamComplete(ctx, "k", []chatMessage{{Role: "user", Content: "hi"}}, nil)
	ae, ok := err.(*apiError)
	if !ok || ae.Kind != errKindCancelled {
		t.Fatalf("expected errKindCancelled, got %#v", err)
	}
}

func TestStreamCompleteBrokenStreamPartial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("hijacker unsupported")
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			return
		}
		buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
		chunk := "data: {\"choices\":[{\"delta\":{\"content\":\"partial text\"}}]}\n\n"
		buf.WriteString(fmt.Sprintf("%x\r\n%s\r\n", len(chunk), chunk))
		buf.Flush()
		conn.Close() // abruptly terminate chunked stream without 0\r\n\r\n
	}))
	t.Cleanup(srv.Close)

	c := &apiClient{endpoint: srv.URL, model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	partial, err := c.streamComplete(context.Background(), "k", []chatMessage{{Role: "user", Content: "hi"}}, nil)
	ae, ok := err.(*apiError)
	if !ok || ae.Kind != errKindStreamBroken {
		t.Fatalf("expected errKindStreamBroken, got %#v (partial=%q)", err, partial)
	}
	if partial != "partial text" {
		t.Fatalf("partial = %q, want %q", partial, "partial text")
	}
}

func TestStreamCompleteEOFWithoutDoneAndInlineError(t *testing.T) {
	// Clean EOF without [DONE] must be treated as broken partial stream.
	srvEOF := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"truncated\"}}]}\n\n")
	}))
	t.Cleanup(srvEOF.Close)
	c1 := &apiClient{endpoint: srvEOF.URL, model: "m", timeout: 5 * time.Second, hc: srvEOF.Client()}
	part, err := c1.streamComplete(context.Background(), "k", []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if ae, ok := err.(*apiError); !ok || ae.Kind != errKindStreamBroken || part != "truncated" {
		t.Fatalf("EOF without DONE: part=%q err=%#v", part, err)
	}

	// Inline SSE error object must fail instead of returning silent success.
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"A\"}}]}\n\n")
		io.WriteString(w, "data: {\"error\":{\"message\":\"backend failed\"}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srvErr.Close)
	c2 := &apiClient{endpoint: srvErr.URL, model: "m", timeout: 5 * time.Second, hc: srvErr.Client()}
	part2, err2 := c2.streamComplete(context.Background(), "k", []chatMessage{{Role: "user", Content: "hi"}}, nil)
	if ae, ok := err2.(*apiError); !ok || ae.Kind != errKindStreamBroken || part2 != "A" {
		t.Fatalf("inline SSE error: part=%q err=%#v", part2, err2)
	}
}

func TestCheckBalance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user/balance" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") == "Bearer bad" {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"4.50"}]}`)
	}))
	t.Cleanup(srv.Close)

	c := &apiClient{endpoint: srv.URL + "/chat/completions", model: "m", timeout: 5 * time.Second, hc: srv.Client()}
	info, err := c.checkBalance(context.Background(), "good")
	if err != nil {
		t.Fatalf("checkBalance: %v", err)
	}
	if !info.IsAvailable || info.Currency != "USD" || info.Total != "4.50" || info.Amount != 4.50 {
		t.Fatalf("unexpected balance info: %+v", info)
	}
	if _, err := c.checkBalance(context.Background(), "bad"); err == nil {
		t.Fatal("expected 401 error for bad key")
	}
}

func TestSanitizePlainReply(t *testing.T) {
	in := "## Заголовок\nНажмите **Пуск**, затем __Настройки__ и откройте `Wi-Fi`.\n```powershell\nGet-FileHash Kit-chan.exe\n```"
	got := sanitizePlainReply(in)
	want := "Заголовок\nНажмите Пуск, затем Настройки и откройте Wi-Fi.\n\nGet-FileHash Kit-chan.exe"
	if got != want {
		t.Fatalf("sanitizePlainReply = %q, want %q", got, want)
	}
}

func TestCompleteToolsThinkingAndRetries(t *testing.T) {
	c, requests := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 502, "{}"
		}
		if i == 2 {
			return 504, "{}"
		}
		return 200, pairJSON
	})
	c.model = "deepseek-flash"
	history := []chatMessage{{Role: "assistant", ReasoningContent: testCard, Content: "ok"}}
	_, err := c.completeWithTools(context.Background(), "fixture", history, probeTools, nil)
	mustOK(t, err)
	for i := 0; i < 3; i++ {
		w := decodeRequest(t, requests, true)
		if w.Thinking["type"] != "enabled" || w.Messages[0].Reasoning != "[redacted]" || history[0].ReasoningContent != testCard {
			t.Fatal("reasoning lost, leaked, or modified in place")
		}
	}
	c.thinking = true
	_, err = c.completeWithTools(context.Background(), "fixture", nil, probeTools, nil)
	mustOK(t, err)
	if decodeRequest(t, requests, false).Thinking["type"] != "enabled" {
		t.Fatal("explicit thinking ignored")
	}

	toolHist := []chatMessage{
		{Role: "user", Content: "check"},
		{Role: "assistant", ToolCalls: []toolCall{{ID: "c1", Type: "function", Function: toolFunction{Name: "lookup", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "c1", Content: "ok"},
	}
	_, err = c.withThinking(true).completeWithTools(context.Background(), "fixture", toolHist, probeTools, nil)
	mustOK(t, err)
	wEnabled := decodeRequest(t, requests, false)
	if wEnabled.Thinking["type"] != "enabled" || wEnabled.Messages[1].Reasoning != "" || toolHist[1].ReasoningContent != "" {
		t.Fatalf("missing reasoning backfill or mutated input: %+v", wEnabled.Messages[1])
	}

	reasonHist := []chatMessage{{Role: "assistant", ReasoningContent: "secret thought", Content: "ok"}}
	_, err = c.withThinking(false).completeWithTools(context.Background(), "fixture", reasonHist, probeTools, nil)
	mustOK(t, err)
	wDisabled := decodeRequest(t, requests, false)
	if wDisabled.Thinking["type"] != "disabled" || wDisabled.Messages[0].Reasoning != "" || reasonHist[0].ReasoningContent != "secret thought" {
		t.Fatalf("stale reasoning sent in disabled mode or mutated input: %+v", wDisabled.Messages[0])
	}
}

func TestStreamToolFragments(t *testing.T) {
	const stream = `data: {"choices":[{"delta":{"content":"hi","reasoning_content":"r","tool_calls":[{"index":0,"id":"ca","type":"func","function":{"name":"look","arguments":"{"}}]}}]}

data: {"choices":[{"delta":{"content":"!","reasoning_content":"2","tool_calls":[{"index":0,"id":"ll","type":"tion","function":{"name":"up","arguments":"}"}}]}}]}

`
	c, requests := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 200, stream
		}
		return 200, stream + "data: [DONE]\n\n"
	})
	var text strings.Builder
	delta := func(s string) { text.WriteString(s) }
	m, err := c.completeWithTools(context.Background(), "fixture", nil, probeTools, delta)
	if ae, ok := err.(*apiError); !ok || ae.Kind != errKindStreamBroken || len(m.ToolCalls) != 0 || len(requests) != 1 {
		t.Fatal("broken stream retried or dispatched")
	}
	text.Reset()
	m, err = c.completeWithTools(context.Background(), "fixture", nil, probeTools, delta)
	mustOK(t, err)
	if m.Content != "hi!" || text.String() != m.Content || m.ReasoningContent != "r2" || len(m.ToolCalls) != 1 {
		t.Fatal("mixed stream fields")
	}
	f := m.ToolCalls[0]
	if f.ID != "call" || f.Type != "function" || f.Function.Name != "lookup" || f.Function.Arguments != "{}" {
		t.Fatal("lost tool fragments")
	}
}

func TestAgentStepBudgetAndHistory(t *testing.T) {
	c, requests := localModel(t, func(int) (int, string) { return 200, strings.Replace(pairJSON, "think", testCard, 1) })
	statuses := 0
	r := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
		return chatMessage{Content: testCard, Image: []byte{1}}, nil
	}}
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "start", ScreenJPEG: []byte{2}, MaxSteps: 1, OnStepStatus: func(string) { statuses++ }})
	mustOK(t, err)
	h := out.UpdatedHistory
	if statuses != 2 || len(requests) != 1 || out.StepsUsed != 1 || out.Reply == "" || len(h) != 5 || h[1].ReasoningContent != "" {
		t.Fatal("incorrect step limit or history")
	}
	for _, m := range h {
		if m.Image != nil || strings.Contains(m.Content, testCard) {
			t.Fatal("private data persisted")
		}
	}
}

func TestAgentUndoDuringCommit(t *testing.T) {
	for _, prior := range []bool{false, true} {
		t.Run(fmt.Sprintf("prior=%t", prior), func(t *testing.T) {
			engine, root, _ := newLedger(t)
			path := filepath.Join(root, "folder")
			priorPath := filepath.Join(root, "previous")
			args, err := json.Marshal(map[string]string{"path": path})
			mustOK(t, err)
			call := toolCall{ID: "create", Type: "function", Function: toolFunction{Name: "create_folder", Arguments: string(args)}}
			reply, err := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", ToolCalls: []toolCall{call}}}}})
			mustOK(t, err)
			c, requests := localModel(t, func(int) (int, string) { return 200, string(reply) })
			r := newFSAgentRunner(c, engine)
			r.currentEpoch = 7
			target := call
			if prior {
				target.ID = "prior"
				priorArgs, err := json.Marshal(map[string]string{"path": priorPath})
				mustOK(t, err)
				target.Function.Arguments = string(priorArgs)
				var priorCard agentOutcome
				mustOK(t, r.pauseMutation(&priorCard, target, undoStep{}, 7, nil))
				_, err = r.resolveConfirmation(context.Background(), priorCard.ConfirmationID, "", true)
				mustOK(t, err)
			}
			done := make(chan error, 1)
			engine.Hooks.CrashAfter = func(stage string, _ int) error {
				if stage == "before_commit" {
					cancelled := make(chan struct{})
					r.stateMu.Lock()
					cancel := r.activeCancel
					r.activeCancel = func() { cancel(); close(cancelled) }
					r.stateMu.Unlock()
					go func() { done <- r.RewindOnUndo(target) }()
					select {
					case <-cancelled:
					case <-time.After(5 * time.Second):
						t.Fatal("missing cancellation")
					}
				}
				return nil
			}
			out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "create", SessionEpoch: 7, Timeout: 5 * time.Second})
			mustOK(t, err)
			if out.ConfirmationID == "" || out.LastTx != nil {
				t.Fatal("mutation before approval")
			}
			approved, err := r.resolveConfirmation(context.Background(), out.ConfirmationID, "", true)
			wantError(t, err, errEpochStale)
			select {
			case err := <-done:
				mustOK(t, err)
			case <-time.After(5 * time.Second):
				t.Fatal("rewind blocked")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("late commit not restored")
			}
			h := out.UpdatedHistory
			if approved.LastTx != nil || len(requests) != 1 || len(h) != 4 || h[2].ToolCallID != call.ID || h[3].Role != "assistant" || r.pendingNotice != target.Function.Name || r.epoch() != 8 {
				t.Fatal("stale outcome or misplaced rewind notice")
			}
			call.Function.Arguments = "  " + strings.Replace(string(args), ":", ": ", 1)
			wantError(t, r.executeMutation(context.Background(), 8, call), errEpochStale)

			if prior {
				if _, err := os.Stat(priorPath); !os.IsNotExist(err) {
					t.Fatal("prior transaction not restored")
				}
			}
		})
	}
}
