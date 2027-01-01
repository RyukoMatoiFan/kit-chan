package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func notebookFixture(t *testing.T, n int, handler http.HandlerFunc) (*topicNotebookUpdater, string) {
	t.Helper()
	h := topicHistory(t)
	id, err := h.createTopic("topic", "", "", false)
	mustOK(t, err)
	old := "prior"
	mustOK(t, h.updateTopicMeta(id, topicMetaPatch{Notebook: &old}))
	for i := 0; i < n; i++ {
		mustOK(t, h.appendSessionMessage(id, chatMessage{Role: "user", Content: fmt.Sprintf("note%d password=example", i)}))
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c := &apiClient{provider: "deepseek", model: "deepseek-reasoner", thinking: true, endpoint: srv.URL, hc: srv.Client()}
	u := newTopicNotebookUpdater(h, c, func() (string, error) { return "fixture", nil }, nil, nil)
	t.Cleanup(func() { u.cancel(); u.wg.Wait() })
	return u, id
}

const notebookReply = `{"choices":[{"message":{"role":"assistant","content":"revised"}}]}`

func TestNotebookThresholds(t *testing.T) {
	for _, tc := range []struct {
		name string
		n    int
		want bool
	}{
		{"turn", 5, false}, {"turn", 6, true}, {"leave", 1, false}, {"leave", 2, true}, {"shutdown", 2, true}, {"manual", 1, true}, {"manual", 0, false},
	} {
		t.Run(fmt.Sprint(tc.name, tc.n), func(t *testing.T) {
			var calls, updates atomic.Int32
			u, id := notebookFixture(t, tc.n, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req chatRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Stream || req.MaxTokens != 650 || req.Thinking["type"] != "disabled" || req.Model != "deepseek-chat" || len(req.Messages) != 2 {
					t.Error("wrong request settings")
				} else if body := req.Messages[1].Content; strings.Contains(body, "example") || !strings.Contains(body, "prior") || !strings.Contains(body, "[redacted]") {
					t.Error("incorrect notebook input")
				}
				io.WriteString(w, notebookReply)
			})
			u.onUpdated = func(got notebookResult) {
				if got.id != id || !got.ok {
					t.Error("wrong id")
				}
				updates.Add(1)
			}
			switch tc.name {
			case "turn":
				u.afterTurn(id)
			case "leave":
				u.afterTurn(id)
				u.flush(id)
				u.store.startNewSession()
			case "shutdown":
				u.Shutdown(time.Second)
			case "manual":
				if (u.TriggerManual(id) != 0) != tc.want {
					t.Fatal("manual eligibility")
				}
			}
			u.wg.Wait()
			a, _ := u.store.sessionByID(id)
			if calls.Load() > 1 || calls.Load() != updates.Load() || (calls.Load() == 1) != tc.want || tc.want && (a.Notebook != "revised" || a.NotebookMsgCount != tc.n) || u.client.model != "deepseek-reasoner" || u.client.maxTokens != 0 {
				t.Fatal("threshold, write or client isolation")
			}
		})
	}
}

func TestNotebookManualRebuild(t *testing.T) {
	u, id := notebookFixture(t, 3, func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		var data struct{ Delta []struct{ Text string } }
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) != 2 ||
			json.Unmarshal([]byte(req.Messages[1].Content), &data) != nil || len(data.Delta) != 3 ||
			!strings.HasPrefix(data.Delta[0].Text, "note0") || !strings.HasPrefix(data.Delta[2].Text, "note2") {
			t.Error("missing or unordered history")
		}
		io.WriteString(w, notebookReply)
	})
	empty := ""
	mustOK(t, u.store.updateTopicMeta(id, topicMetaPatch{Notebook: &empty}))
	if u.store.current().NotebookMsgCount != 3 || u.TriggerManual(id) == 0 {
		t.Fatal("manual rebuild refused")
	}
	u.wg.Wait()
	if a := u.store.current(); a.Notebook != "revised" || a.NotebookMsgCount != 3 {
		t.Fatal("rebuild not saved")
	}
}

func TestNotebookPendingFlush(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	u, id := notebookFixture(t, 6, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-time.After(3 * time.Second):
				t.Error("flush timed out")
			}
		}
		io.WriteString(w, notebookReply)
	})
	u.afterTurn(id)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("missing initial update")
	}
	for _, text := range []string{"seven", "eight"} {
		mustOK(t, u.store.appendSessionMessage(id, chatMessage{Role: "user", Content: text}))
	}
	u.flush(id)
	u.afterTurn(id)
	close(release)
	u.wg.Wait()
	if calls.Load() != 2 || u.store.current().NotebookMsgCount != 8 {
		t.Fatal("pending flush lost")
	}
}

func TestNotebookConcurrentEdit(t *testing.T) {
	for _, caughtUp := range []bool{false, true} {
		started, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		u, id := notebookFixture(t, 6, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, notebookReply)
		})
		if caughtUp {
			v := "first edit"
			mustOK(t, u.store.updateTopicMeta(id, topicMetaPatch{Notebook: &v}))
		}
		if u.TriggerManual(id) == 0 {
			t.Fatal("manual update refused")
		}
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("missing request")
		}
		u.afterTurn(id)
		u.flush(id)
		if u.TriggerManual(id) != 0 {
			t.Error("duplicate")
		}
		v := "edited"
		mustOK(t, u.store.updateTopicMeta(id, topicMetaPatch{Notebook: &v}))
		close(release)
		u.wg.Wait()
		if calls.Load() != 1 || u.store.current().Notebook != v {
			t.Fatal("duplicate or lost edit")
		}
	}
}

func TestNotebookFailure(t *testing.T) {
	for _, code := range []int{429, 402, 500, 200, 0, -1, -2} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var calls atomic.Int32
			u, id := notebookFixture(t, 6, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(max(200, code))
				io.WriteString(w, strings.ReplaceAll(notebookReply, "revised", " "))
			})
			switch code {
			case 0:
				u.offlineFn = func() bool { return true }
			case -1:
				u.keyFn = func() (string, error) { return "", nil }
			case -2:
				u.keyFn = func() (string, error) { return "", errNoKey }
			}
			u.afterTurn(id)
			u.wg.Wait()
			if a := u.store.current(); a.Notebook != "prior" || a.NotebookMsgCount != 0 || calls.Load() > 1 || (calls.Load() > 0) != (code > 0) {
				t.Fatal("failed request changed state or retried")
			}
		})
	}
}

func TestNotebookCancel(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	u, id := notebookFixture(t, 2, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-time.After(3 * time.Second):
		}
	})
	u.flush(id)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("not started")
	}
	start := time.Now()
	u.Shutdown(150 * time.Millisecond)
	if elapsed := time.Since(start); elapsed > 350*time.Millisecond || elapsed < 130*time.Millisecond {
		t.Fatal(elapsed)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("not canceled")
	}
	u.wg.Wait()
	if u.TriggerManual(id) != 0 || u.store.current().Notebook != "prior" {
		t.Fatal("shutdown")
	}
}
