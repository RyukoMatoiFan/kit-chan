//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testCard = "4111111111111111"

var probeTools = []toolDef{{Type: "function", Function: toolFunction{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}}}

func localModel(t *testing.T, reply func(int) (int, string)) (*apiClient, chan string) {
	t.Helper()
	requests := make(chan string, 16)
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		select {
		case requests <- string(b):
		default:
			t.Error("excess requests")
			w.WriteHeader(400)
			return
		}
		status, s := reply(int(n.Add(1)))
		ct := "application/json"
		if strings.HasPrefix(s, "data:") {
			ct = "text/event-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(status)
		io.WriteString(w, s)
	}))
	t.Cleanup(server.Close)
	return &apiClient{endpoint: server.URL, model: "deepseek-reasoner", timeout: 2 * time.Second, retryDelay: time.Millisecond, hc: server.Client()}, requests
}

type wireMessage struct {
	Role      string
	Content   json.RawMessage
	Reasoning string     `json:"reasoning_content"`
	Calls     []toolCall `json:"tool_calls"`
	ID        string     `json:"tool_call_id"`
	Name      string
}
type wireRequest struct {
	ToolChoice string `json:"tool_choice"`
	Messages   []wireMessage
	Tools      []toolDef
	Stream     bool
	Thinking   map[string]string
}

func decodeRequest(t *testing.T, requests chan string, redacted bool) wireRequest {
	t.Helper()
	var w wireRequest
	select {
	case body := <-requests:
		if redacted && (strings.Contains(body, testCard) || !strings.Contains(body, "[redacted]")) {
			t.Fatal("missing HTTP privacy gate")
		}
		mustOK(t, json.Unmarshal([]byte(body), &w))
	default:
		t.Fatal("missing HTTP request")
	}
	return w
}

func TestAgentHTTPPrivacy(t *testing.T) {
	for _, mode := range []string{"complete", "streamComplete", "completeWithTools"} {
		t.Run(mode, func(t *testing.T) {
			c, requests := localModel(t, func(i int) (int, string) {
				if i == 1 && mode == "streamComplete" {
					return 503, "{}"
				}
				return 200, okReply("ok")
			})
			msgs := []chatMessage{{Role: "user", Content: "card " + testCard}}
			ctx := context.Background()
			var err error
			switch mode {
			case "complete":
				_, err = c.complete(ctx, "fixture", msgs)
			case "streamComplete":
				_, err = c.streamComplete(ctx, "fixture", msgs, func(string) {})
			default:
				_, err = c.completeWithTools(ctx, "fixture", msgs, probeTools, nil)
			}
			mustOK(t, err)
			attempts := 1
			if mode == "streamComplete" {
				attempts = 2
			}
			for i := 0; i < attempts; i++ {
				w := decodeRequest(t, requests, true)
				if len(w.Messages) != 1 || string(w.Messages[0].Content) != `"card [redacted]"` {
					t.Fatal("wrong sanitized message")
				}
			}
		})
	}
}

const pairJSON = `{"choices":[{"message":{"role":"assistant","content":null,"reasoning_content":"think","tool_calls":[{"id":"a","type":"function","function":{"name":"lookup","arguments":"{\"n\":1}"}},{"id":"b","type":"function","function":{"name":"lookup","arguments":"{\"n\":2}"}}]}}]}`
const pairStream = `data: {"choices":[{"delta":{"role":"assistant","reasoning_content":"th","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup","arguments":"{\"n\":"}},{"index":1,"id":"b","type":"function","function":{"name":"lookup","arguments":"{"}}]}}]}

data: {"choices":[{"delta":{"reasoning_content":"ink","tool_calls":[{"index":1,"function":{"arguments":"\"n\":2}"}},{"index":0,"function":{"arguments":"1}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`

func TestAgentTools(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "JSON"
		if stream {
			name = "SSE"
		}
		t.Run(name, func(t *testing.T) {
			c, requests := localModel(t, func(int) (int, string) {
				if stream {
					return 200, pairStream
				}
				return 200, pairJSON
			})
			var history []chatMessage
			mustOK(t, json.Unmarshal([]byte(`[{"role":"user","content":"start"},{"role":"assistant","content":"answer","reasoning_content":"first"},{"role":"user","content":"again"},{"role":"assistant","content":"","reasoning_content":"second","tool_calls":[{"id":"z","type":"function","function":{"name":"lookup","arguments":"{\"n\":\"4111111111111111\"}"}}]},{"role":"tool","tool_call_id":"z","name":"lookup","content":"result 4111111111111111"}]`), &history))
			history[4].Image = []byte{1, 2, 3}
			var delta func(string)
			if stream {
				delta = func(string) {}
			}
			got, err := c.completeWithTools(context.Background(), "fixture", history, probeTools, delta)
			mustOK(t, err)
			b, err := json.Marshal(got)
			mustOK(t, err)
			var m wireMessage
			mustOK(t, json.Unmarshal(b, &m))
			if m.Role != "assistant" || got.Content != "" || m.Reasoning != "think" || len(m.Calls) != 2 {
				t.Fatal("incomplete tool-only turn")
			}
			for i, id := range []string{"a", "b"} {
				call := m.Calls[i]
				if call.ID != id || call.Type != "function" || call.Function.Name != "lookup" || call.Function.Arguments != []string{`{"n":1}`, `{"n":2}`}[i] {
					t.Fatal("incorrect assembly at index", i)
				}
			}
			w := decodeRequest(t, requests, true)
			if w.Stream != stream || w.Thinking["type"] != "enabled" || !reflect.DeepEqual(w.Tools, probeTools) || len(w.Messages) != 5 {
				t.Fatal("wrong tool request")
			}
			ms := w.Messages
			if ms[1].Reasoning != "" || ms[3].Reasoning != "second" || len(ms[3].Calls) != 1 || ms[3].Calls[0].Function.Arguments != `{"n":"[redacted]"}` {
				t.Fatal("lost assistant history or unsanitized arguments")
			}
			last := ms[4]
			var parts []struct {
				Type, Text string
				Image      struct{ URL string } `json:"image_url"`
			}
			mustOK(t, json.Unmarshal(last.Content, &parts))
			if last.Role != "tool" || last.ID != "z" || last.Name != "lookup" || len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "result [redacted]" || parts[1].Type != "image_url" || parts[1].Image.URL != "data:image/jpeg;base64,AQID" {
				t.Fatal("invalid multimodal tool result")
			}
		})
	}
}

func TestAgentRun(t *testing.T) {
	for _, failure := range []error{errPolicyDenied, context.DeadlineExceeded, errors.New("tool failure")} {
		t.Run(failure.Error(), func(t *testing.T) {
			c, requests := localModel(t, func(i int) (int, string) {
				if i == 1 {
					return 200, pairJSON
				}
				return 200, okReply("done")
			})
			runner := agentRunner{Client: c, Tools: probeTools, Execute: func(ctx context.Context, call toolCall) (chatMessage, error) {
				if call.ID == "b" {
					return chatMessage{}, failure
				}
				return chatMessage{Role: "tool", Content: "result " + testCard}, nil
			}}
			out, err := runner.Run(context.Background(), agentRequest{APIKey: "fixture", Modes: agentModes{thinking: "deep"}, UserText: "check " + testCard, MaxSteps: 8, Timeout: 3 * time.Second})
			mustOK(t, err)
			if out.Reply != "done" || len(requests) != 2 {
				t.Fatal("expected tool step and final response")
			}
			decodeRequest(t, requests, true)
			m := decodeRequest(t, requests, true).Messages
			n := len(m)
			if n < 4 || m[n-3].Role != "assistant" || len(m[n-3].Calls) != 2 || m[n-3].Reasoning != "think" {
				t.Fatal("missing assistant calls")
			}
			seen := map[string]int{}
			for _, v := range m[n-2:] {
				if v.Role != "tool" || len(v.Content) == 0 || string(v.Content) == `""` || string(v.Content) == "null" {
					t.Fatal("missing tool result")
				}
				seen[v.ID]++
				if v.ID == "a" && !strings.Contains(string(v.Content), "result [redacted]") {
					t.Fatal("tool result unsanitized")
				}
			}
			if seen["a"] != 1 || seen["b"] != 1 {
				t.Fatal("unpaired tool IDs")
			}
		})
	}
}

func TestAgentLoopGuard(t *testing.T) {
	c, requests := localModel(t, func(i int) (int, string) {
		id := "a"
		if i > 1 {
			id = "b"
		}
		return 200, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"` + id + `","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`
	})
	var count atomic.Int32
	runner := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
		count.Add(1)
		return chatMessage{Content: "ok"}, nil
	}}
	out, err := runner.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "go", MaxSteps: 8, Timeout: 3 * time.Second})
	mustOK(t, err)
	if len(requests) != 3 || count.Load() != 1 || strings.TrimSpace(out.Reply) == "" {
		t.Fatal("repeated name+arguments did not stop with explanation")
	}
}

func TestAgentMultipleEmptyResultsAndRepeatSynthesis(t *testing.T) {
	t.Run("multiple_empty_results_do_not_abort", func(t *testing.T) {
		c, _ := localModel(t, func(i int) (int, string) {
			switch i {
			case 1:
				return 200, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup","arguments":"{\"pattern\":\"*.pdf\"}"}}]}}]}`
			case 2:
				return 200, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c2","type":"function","function":{"name":"lookup","arguments":"{\"pattern\":\"*.docx\"}"}}]}}]}`
			case 3:
				return 200, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c3","type":"function","function":{"name":"lookup","arguments":"{\"pattern\":\"*.zip\"}"}}]}}]}`
			default:
				return 200, okReply("В папке нет PDF, DOCX и ZIP.")
			}
		})
		runner := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
			return chatMessage{Content: `{"Paths":[],"Truncated":false}`}, nil
		}}
		out, err := runner.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "check", MaxSteps: 8, Timeout: 3 * time.Second})
		mustOK(t, err)
		if out.Reply != "В папке нет PDF, DOCX и ZIP." {
			t.Fatalf("reply = %q, expected final answer without agent.repeat", out.Reply)
		}
	})

	t.Run("repeat_triggers_toolless_final_answer", func(t *testing.T) {
		c, requests := localModel(t, func(i int) (int, string) {
			if i <= 2 {
				return 200, `{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[{"id":"c` + fmt.Sprint(i) + `","type":"function","function":{"name":"lookup","arguments":"{}"}}]}}]}`
			}
			return 200, okReply("Вот порядок для Загрузок.")
		})
		runner := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
			return chatMessage{Content: `{"Paths":["Downloads\\a.zip"]}`}, nil
		}}
		out, err := runner.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "sort", MaxSteps: 8, Timeout: 3 * time.Second})
		mustOK(t, err)
		if out.Reply != "Вот порядок для Загрузок." {
			t.Fatalf("reply = %q, expected synthesized answer", out.Reply)
		}
		_ = decodeRequest(t, requests, false)
		_ = decodeRequest(t, requests, false)
		if w := decodeRequest(t, requests, false); w.ToolChoice != "none" || len(w.Tools) == 0 {
			t.Fatal("expected toolless synthesis request after repeat")
		}
	})
}

func TestAgentRewind(t *testing.T) {
	for _, mode := range []string{"late", "repeat", "cancelled", "different"} {
		t.Run(mode, func(t *testing.T) {
			var mutations atomic.Int32
			r := agentRunner{currentEpoch: 5, Execute: func(context.Context, toolCall) (chatMessage, error) { mutations.Add(1); return chatMessage{}, nil }}
			call := toolCall{ID: "first", Type: "function", Function: toolFunction{Name: "quarantine_files", Arguments: `{"files":["a"]}`}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			epoch := uint64(5)
			if mode == "cancelled" {
				cancel()
			} else {
				mustOK(t, r.RewindOnUndo(call))
				r.stateMu.Lock()
				current := r.currentEpoch
				r.stateMu.Unlock()
				if current != 6 {
					t.Fatal("epoch not advanced")
				}
				if mode != "late" {
					epoch = current
				}
				call.ID = "different-id"
				if mode == "different" {
					call.Function.Arguments = `{"files":["b"]}`
				}
			}
			err := r.executeMutation(ctx, epoch, call)
			if mode == "different" {
				mustOK(t, err)
				if mutations.Load() != 1 {
					t.Fatal("unrelated action blocked")
				}
				return
			}
			wantError(t, err, errEpochStale)
			if mutations.Load() != 0 {
				t.Fatal("mutation ran after cancellation or rewind")
			}
		})
	}
}

func TestDynamicThinking(t *testing.T) {
	for _, kind := range []string{"think_deeper", "error", "empty", "missing", "coach", "chat"} {
		t.Run(kind, func(t *testing.T) {
			name := "lookup"
			if kind == "think_deeper" {
				name = kind
			}
			call := safetyCall(t, name, map[string]string{"reason": "complex"})
			c, requests := localModel(t, func(i int) (int, string) {
				if i == 1 {
					b, _ := json.Marshal(chatMessage{Role: "assistant", ToolCalls: []toolCall{call}})
					return 200, `{"choices":[{"message":` + string(b) + `}]}`
				}
				return 200, okReply("done")
			})
			r := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
				switch kind {
				case "error":
					return chatMessage{}, errors.New("failure")
				case "empty":
					return chatMessage{}, nil
				case "missing":
					return chatMessage{Content: "Not found"}, nil
				case "coach":
					return chatMessage{Content: "done"}, nil
				}
				t.Fatal("incorrect PC execution")
				return chatMessage{}, nil
			}}
			modes := agentModes{}
			if kind == "chat" {
				modes = agentModes{pcDisabled: true, web: "off"}
			}
			_, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "hi", Modes: modes, CoachDifferent: kind == "coach"})
			mustOK(t, err)
			a, b := decodeRequest(t, requests, false), decodeRequest(t, requests, false)
			if a.Thinking["type"] != "disabled" || b.Thinking["type"] != "enabled" {
				t.Fatal(a.Thinking, b.Thinking)
			}
			if kind == "chat" {
				if len(a.Tools) != 1 || a.Tools[0].Function.Name != "think_deeper" || len(b.Tools) != 1 || strings.Contains(string(b.Messages[0].Content), "web_search") {
					t.Fatal("disabled tools")
				}
			} else if len(b.Tools) != 3 || b.Tools[1].Function.Name != "web_search" {
				t.Fatal(b.Tools)
			}
			if kind != "think_deeper" && !strings.Contains(string(b.Messages[len(b.Messages)-1].Content), "different solution") {
				t.Fatal("missing recovery hint")
			}
			for _, m := range b.Messages {
				if m.Role == "assistant" && len(m.Calls) > 0 {
					if kind == "think_deeper" {
						t.Fatalf("pure think_deeper should not pollute escalated history: %+v", m)
					}
					if m.Reasoning != "" {
						t.Fatalf("invented reasoning_content: %+v", m)
					}
				}
			}
		})
	}
}

func TestThinkingReasoningContent400Fallback(t *testing.T) {
	call := safetyCall(t, "lookup", map[string]string{"reason": "check"})
	c, requests := localModel(t, func(i int) (int, string) {
		switch i {
		case 1:
			b, _ := json.Marshal(chatMessage{Role: "assistant", ToolCalls: []toolCall{call}})
			return 200, `{"choices":[{"message":` + string(b) + `}]}`
		case 2:
			return 400, `{"error":{"message":"The ` + "`reasoning_content`" + ` in the thinking mode must be passed back to the API."}}`
		default:
			return 200, okReply("recovered")
		}
	})
	r := agentRunner{Client: c, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
		return chatMessage{}, nil
	}}
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "hi", Modes: agentModes{thinking: "deep"}})
	mustOK(t, err)
	if out.Reply != "recovered" {
		t.Fatalf("reply = %q, want recovered", out.Reply)
	}
	r1, r2, r3 := decodeRequest(t, requests, false), decodeRequest(t, requests, false), decodeRequest(t, requests, false)
	if r1.Thinking["type"] != "enabled" || r2.Thinking["type"] != "enabled" || r3.Thinking["type"] != "disabled" {
		t.Fatalf("thinking sequence = %v -> %v -> %v", r1.Thinking, r2.Thinking, r3.Thinking)
	}
}

func TestWebTaint(t *testing.T) {
	engine, dir, _ := newLedger(t)
	search := safetyCall(t, "web_search", map[string]string{"query": "help"})
	create := safetyCall(t, "create_folder", map[string]string{"path": dir + "\\unauthorized"})
	r := newFSAgentRunner(safetyModel(t, "done", []toolCall{search}, []toolCall{create}), engine)
	r.search = offlineSearch(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, ddgFixture) })
	var statuses []string
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "help", OnStepStatus: func(s string) { statuses = append(statuses, s) }})
	mustOK(t, err)
	if !untrustedTool("web_search") || out.ConfirmationID != "" || r.pending != nil || out.Reply != T("guard.scope") || out.LastTx != nil || len(statuses) == 0 || statuses[0] != T("status.web") {
		t.Fatal("web result escaped taint guard")
	}
}

func TestNavigationTurn(t *testing.T) {
	e, d, _ := newLedger(t)
	orig := shellOpenSettings
	defer func() { shellOpenSettings = orig }()
	var calls []string
	shellOpenSettings = func(_ uintptr, uri string) error { calls = append(calls, uri); return nil }
	suggest := func(action, label string, direct bool) toolCall {
		return safetyCall(t, "suggest_safe_action", map[string]any{"action": action, "label": label, "execute": direct})
	}
	sound := suggest(actionOpenSound, "", true)
	wifi := suggest(actionOpenWiFi, "", true)
	list := safetyCall(t, "list_open_windows", map[string]any{})
	folder := safetyCall(t, "list_folder", map[string]string{"path": d})
	for _, tc := range []struct {
		name   string
		steps  [][]toolCall
		direct bool
		button string
	}{
		{"cap", [][]toolCall{{sound}, {wifi}}, true, actionOpenWiFi},
		{"windows", [][]toolCall{{list}, {sound}}, false, actionOpenSound},
		{"web", [][]toolCall{{safetyCall(t, "web_search", map[string]string{"query": "help"})}, {sound}}, false, actionOpenSound},
		{"same batch", [][]toolCall{{sound, folder}}, false, actionOpenSound},
		{"folder", [][]toolCall{{folder}, {sound}}, false, actionOpenSound},
		{"choice", [][]toolCall{{sound}}, false, actionOpenSound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls = nil
			r := newFSAgentRunner(safetyModel(t, "done", tc.steps...), e)
			if tc.name == "web" {
				r.search = offlineSearch(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, ddgFixture) })
			}
			r.ui.pool = &uiaWorkerPool{Hooks: uiaHooks{EnumWindows: func() []uintptr { return nil }}}
			out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "Open sound", ChoiceOrigin: tc.name == "choice"})
			mustOK(t, err)
			if out.directExecuted != tc.direct || len(calls) > 1 || (len(calls) == 1) != tc.direct || len(out.localActions) != 1 || out.localActions[0].text != tc.button {
				t.Fatal(calls, out.localActions, out.Reply)
			}
			found := false
			for _, m := range out.UpdatedHistory {
				if m.Role == "tool" && strings.Contains(m.Content, "confirmation_required") && strings.Contains(m.Content, "\"queued_button\":true") {
					found = true
				}
			}
			if !found {
				t.Fatal("missing downgrade")
			}
		})
	}
	calls = nil
	mixed := newFSAgentRunner(safetyModel(t, "done", []toolCall{sound, suggest(actionOpenWiFi, "2. Wi-Fi", false)}), e)
	result, err := mixed.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "Help"})
	mustOK(t, err)
	if len(calls) != 0 || len(result.localActions) != 2 {
		t.Fatal("walkthrough ran automatically")
	}
	first := suggest(actionOpenSound, " [1.]\n Sound ", false)
	steps := []toolCall{first, first, suggest(actionOpenSound, "duplicate", false), suggest(actionOpenWiFi, "2. "+strings.Repeat("я", 60), false), suggest(actionCheckNet, "3. Network", true), suggest(actionDownloads, "4. Downloads", true), suggest(actionOpenStorage, "5", false)}
	r := newFSAgentRunner(safetyModel(t, "done", steps), e)
	out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "Help"})
	mustOK(t, err)
	a := out.localActions
	if len(calls) != 0 || len(a) != 4 || a[0].label != actionLabel(actionOpenSound) || a[1].label != actionLabel(actionOpenWiFi) || a[2].kind != "net" || a[3].kind != "downloads" {
		t.Fatal(calls, a)
	}
	if strings.Contains(cleanButtonLabel(testCard), testCard) {
		t.Fatal("unredacted label")
	}
}

func TestAgentGracefulSynthesisOnStepAndToolLimit(t *testing.T) {
	checkSynthesis := func(t *testing.T, ch chan string) {
		t.Helper()
		if len(ch) != 3 {
			t.Fatal("request count", len(ch))
		}
		first, second, final := decodeRequest(t, ch, false), decodeRequest(t, ch, false), decodeRequest(t, ch, false)
		if len(first.Tools) == 0 || !reflect.DeepEqual(first.Tools, second.Tools) || !reflect.DeepEqual(first.Tools, final.Tools) || first.ToolChoice != "" || second.ToolChoice != "" || final.ToolChoice != "none" {
			t.Fatal("expected stable catalog and tool_choice=none only on final")
		}
	}

	t.Run("model_step_limit_synthesizes", func(t *testing.T) {
		client, requests := localModel(t, func(n int) (int, string) {
			if n < 3 {
				call := toolCall{ID: fmt.Sprintf("c%d", n), Type: "function", Function: toolFunction{Name: "lookup", Arguments: fmt.Sprintf(`{"n":%d}`, n)}}
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", ToolCalls: []toolCall{call}}}}})
				return 200, string(b)
			}
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", Content: "Итог по найденным файлам"}}}})
			return 200, string(b)
		})
		r := agentRunner{Client: client, Tools: probeTools, Execute: func(_ context.Context, call toolCall) (chatMessage, error) {
			return chatMessage{Content: "ok " + call.ID}, nil
		}}
		out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "найди фото", MaxSteps: 3, Timeout: 3 * time.Second})
		mustOK(t, err)
		if out.Reply != "Итог по найденным файлам" {
			t.Fatalf("expected synthesized summary, got %q", out.Reply)
		}
		checkSynthesis(t, requests)
	})

	t.Run("tool_call_cap_synthesizes", func(t *testing.T) {
		client, requests := localModel(t, func(n int) (int, string) {
			switch n {
			case 1:
				var batch []toolCall
				for i := 0; i < 10; i++ {
					batch = append(batch, toolCall{ID: fmt.Sprintf("a%d", i), Type: "function", Function: toolFunction{Name: "lookup", Arguments: fmt.Sprintf(`{"i":%d}`, i)}})
				}
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", ToolCalls: batch}}}})
				return 200, string(b)
			case 2:
				var batch []toolCall
				for i := 0; i < 8; i++ {
					batch = append(batch, toolCall{ID: fmt.Sprintf("b%d", i), Type: "function", Function: toolFunction{Name: "lookup", Arguments: fmt.Sprintf(`{"j":%d}`, i)}})
				}
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", ToolCalls: batch}}}})
				return 200, string(b)
			default:
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": chatMessage{Role: "assistant", Content: "Сводка после 10 проверок"}}}})
				return 200, string(b)
			}
		})
		r := agentRunner{Client: client, Tools: probeTools, Execute: func(_ context.Context, call toolCall) (chatMessage, error) {
			return chatMessage{Content: "found " + call.ID}, nil
		}}
		out, err := r.Run(context.Background(), agentRequest{APIKey: "fixture", UserText: "поищи шире", MaxSteps: 8, Timeout: 3 * time.Second})
		mustOK(t, err)
		if out.Reply != "Сводка после 10 проверок" {
			t.Fatalf("expected synthesized summary after tool cap, got %q", out.Reply)
		}
		checkSynthesis(t, requests)
	})
}

func TestTurnSearchCoverage(t *testing.T) {
	const empty = `{"Complete":false,"SkippedRoots":["D"],"Paths":[]}`
	const first = `{"Complete":false,"SkippedRoots":["D"],"Paths":["A.txt"]}`
	const full = `{"Complete":true,"Paths":["A.txt"]}`
	for _, tc := range []struct{ name, tool, one, two, answer, want string }{
		{"partials", "find_files", first, `{"Complete":false,"SkippedRoots":["E"],"Paths":["a.txt","B.txt"]}`, "это все файлы", "B.txt"},
		{"complete", "find_files", empty, full, "Нашёл A.txt", "Нашёл A.txt"},
		{"read", "read_text_file", empty, "сводка", "A.txt содержит сводку. Других нет.", "содержит сводку"},
		{"narrow", "find_files", first, `{"Complete":true,"Paths":["B.txt"]}`, "Это все файлы, других нет", "B.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := safetyCall(t, "find_files", map[string]string{"pattern": "*"})
			b := safetyCall(t, tc.tool, map[string]string{"path": "A.txt"})
			client := safetyModel(t, tc.answer, []toolCall{a}, []toolCall{b})
			results := []string{tc.one, tc.two}
			r := agentRunner{Client: client, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
				content := results[0]
				results = results[1:]
				return chatMessage{Content: content}, nil
			}}
			req := evalRequest("проверь")
			var previews []string
			req.OnDelta = func(s string) { previews = append(previews, s) }
			out, err := r.Run(context.Background(), req)
			mustOK(t, err)
			if !strings.Contains(out.Reply, T("recent.partial")) || !strings.Contains(out.Reply, "D") || !strings.Contains(out.Reply, tc.want) || strings.Count(strings.ToLower(out.Reply), "a.txt") != 1 || containsCue(out.Reply, "это все", "других нет") {
				t.Fatal(out.Reply)
			}
			if len(previews) != 2 || !strings.Contains(previews[0], T("recent.partial")) {
				t.Fatal(previews)
			}
			if tc.name == "partials" {
				if !strings.Contains(out.Reply, "E") || strings.Contains(strings.ToLower(previews[1]), "a.txt") || !strings.Contains(previews[1], "B.txt") {
					t.Fatal(previews, out.Reply)
				}
			} else if previews[1] != localFact(tc.tool, chatMessage{Content: tc.two}) {
				t.Fatal(previews)
			}
		})
	}
}

func TestUnsupportedAutoThinking(t *testing.T) {
	call := safetyCall(t, "think_deeper", map[string]string{"reason": "plan"})
	client, requests := localModel(t, func(i int) (int, string) {
		if i == 1 {
			return 200, evalCall(call)
		}
		return 200, okReply("done")
	})
	client.model = "local"
	r := agentRunner{Client: client, Tools: probeTools}
	req := evalRequest("hello")
	req.Modes.thinking = "auto"
	req.OnStepEvent = func(e stepEvent) {
		if e.Phase == "thinking" {
			t.Error("unexpected escalation")
		}
	}
	out, err := r.Run(context.Background(), req)
	mustOK(t, err)
	for range 2 {
		w := decodeRequest(t, requests, false)
		if w.Thinking["type"] == "enabled" {
			t.Fatal(w.Thinking)
		}
		for _, tool := range w.Tools {
			if tool.Function.Name == "think_deeper" {
				t.Fatal("unsupported tool offered")
			}
		}
	}
	for _, m := range out.UpdatedHistory {
		if m.Role == "tool" && m.Name == "think_deeper" {
			if m.Content != "Tool denied by policy." {
				t.Fatal(m.Content)
			}
			return
		}
	}
	t.Fatal("missing tool denial")
}
