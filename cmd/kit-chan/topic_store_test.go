package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func topicHistory(t *testing.T) *historyStore {
	return &historyStore{path: filepath.Join(t.TempDir(), "history.json")}
}

func topicBytes(t *testing.T, h *historyStore) []byte {
	t.Helper()
	b, err := os.ReadFile(h.path)
	mustOK(t, err)
	return b
}

func TestTopicMigration(t *testing.T) {
	const stamp = "2024-01-02T03:04:05Z"
	const fields = `"messages":[{"role":"user","content":"first"}],"dates":["` + stamp + `"]`
	for _, tc := range []struct {
		name, raw string
		count     int
	}{
		{"v1", `{"version":1,` + fields + `}`, 1},
		{"v2", `{"version":2,"active_id":"b","sessions":[{"id":"a","title":"A","updated_at":"` + stamp + `","pinned":true,"is_topic":true,` + fields + `},{"id":"b","messages":[{"role":"assistant","content":"second"}],"dates":["` + stamp + `"]}]}`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := topicHistory(t)
			putFile(t, h.path, tc.raw)
			d, err := h.read()
			mustOK(t, err)
			raw := topicBytes(t, h)
			var disk sessionFile
			mustOK(t, json.Unmarshal(raw, &disk))
			if disk.Version != 3 || len(disk.Sessions) != tc.count || disk.Active != d.Active || disk.active() == nil {
				t.Fatal("invalid migration")
			}
			for i, a := range disk.Sessions {
				if a.IsTopic || a.Pinned || len(a.Messages) != 1 || a.Messages[0].Content != []string{"first", "second"}[i] || len(a.Dates) != 1 || a.Dates[0].Format(time.RFC3339) != stamp {
					t.Fatalf("session %d changed", i)
				}
			}
			if tc.count == 2 && (disk.Active != "b" || disk.Sessions[0].ID != "a" || disk.Sessions[0].Title != "A" || disk.Sessions[0].UpdatedAt.Format(time.RFC3339) != stamp) {
				t.Fatal("lost v2 metadata")
			}
			for _, key := range []string{"is_topic", "pinned", "icon", "instructions", "notebook", "notebook_msg_count", "notebook_updated_at", "enabled_plugins"} {
				if bytes.Contains(raw, []byte(`"`+key+`"`)) {
					t.Errorf("unexpected %s", key)
				}
			}
			again, err := h.read()
			mustOK(t, err)
			if !reflect.DeepEqual(disk, again) || !bytes.Equal(raw, topicBytes(t, h)) {
				t.Fatal("migration repeated")
			}
		})
	}
	for _, raw := range []string{`{"version":4,"active_id":"a","sessions":[{"id":"a"}]}`, `{"version":2,"active_id":"missing","sessions":[{"id":"a"}]}`, `{"version":3,"sessions":[{}]}`} {
		h := topicHistory(t)
		putFile(t, h.path, raw)
		if _, err := h.read(); err != os.ErrInvalid || string(topicBytes(t, h)) != raw {
			t.Fatal("invalid input accepted or rewritten")
		}
	}
}

func TestTopicArchive(t *testing.T) {
	h := topicHistory(t)
	var msgs []chatMessage
	var dates []time.Time
	for i := 0; i < maxSavedHistory+5; i++ {
		msgs = append(msgs, chatMessage{Role: "user", Content: fmt.Sprint(i)})
		dates = append(dates, time.Unix(int64(i), 0).UTC())
	}
	id, err := h.forkSession(msgs, dates)
	mustOK(t, err)
	window := h.load()
	if !reflect.DeepEqual(window, msgs[5:]) {
		t.Fatal("wrong window")
	}
	mustOK(t, h.save(window))
	start := time.Now()
	for _, s := range []string{"one", "two", "three"} {
		msg := chatMessage{Role: "assistant", Content: s}
		msgs = append(msgs, msg)
		window = append(window, msg)
		if s != "one" {
			mustOK(t, h.save(window))
		}
	}
	last := chatMessage{Role: "user", Content: "four"}
	mustOK(t, h.appendSessionMessage(id, last))
	a, ok := h.sessionByID(id)
	if !ok || !reflect.DeepEqual(a.Messages, append(msgs, last)) || len(a.Dates) != len(a.Messages) || !slices.Equal(a.Dates[:len(dates)], dates) {
		t.Fatal("archive or dates lost")
	}
	for _, at := range a.Dates[len(dates):] {
		if at.Before(start) || at.After(time.Now()) {
			t.Fatal("bad append date")
		}
	}
	for _, replacement := range [][]chatMessage{msgs[:2], {{Role: "user", Content: "edited"}}, nil} {
		mustOK(t, h.save(replacement))
		if got := h.current(); !reflect.DeepEqual(got.Messages, replacement) || len(got.Dates) != len(replacement) {
			t.Fatal("replacement failed")
		}
	}
}

func TestTopicRedactedArchive(t *testing.T) {
	h := topicHistory(t)
	msgs := make([]chatMessage, maxSavedHistory+5)
	for i := range msgs {
		msgs[i] = chatMessage{Role: "user", Content: fmt.Sprint(i)}
	}
	mustOK(t, h.save(msgs))
	window := append(h.load(), chatMessage{Role: "assistant", Content: "password=example"})
	mustOK(t, h.save(window))
	before := h.current()
	if len(before.Messages) != len(msgs)+1 || before.Messages[len(msgs)].Content == window[maxSavedHistory].Content {
		t.Fatal("expected redacted assistant message")
	}
	mustOK(t, h.save(append(window, chatMessage{Role: "user", Content: "next"})))
	after := h.current()
	n := len(before.Messages)
	if len(after.Messages) != n+1 || len(after.Dates) != n+1 || !reflect.DeepEqual(after.Messages[:n], before.Messages) || !slices.Equal(after.Dates[:n], before.Dates) {
		t.Fatal("redaction lost archive or dates")
	}
}

func TestTopicRepeatedMessages(t *testing.T) {
	h := topicHistory(t)
	msg := chatMessage{Role: "user", Content: "again"}
	msgs := make([]chatMessage, maxSavedHistory+5)
	for i := range msgs {
		msgs[i] = msg
	}
	mustOK(t, h.save(msgs))
	mustOK(t, h.save(append(h.load(), msg, msg)))
	if got := len(h.current().Messages); got != len(msgs)+2 {
		t.Fatalf("repeated messages lost: got %d", got)
	}
}

func TestTopicMetadata(t *testing.T) {
	h := topicHistory(t)
	long := strings.Repeat("ж", 3600)
	input := "  password=example " + long
	want := "[redacted] " + long
	id, err := h.createTopic(input, "  🌱🌱🌱🌱X ", input, true)
	mustOK(t, err)
	a := h.current()
	if a.ID == "" || a.ID != id || !a.IsTopic || !a.Pinned || a.Title != string([]rune(want)[:64]) || a.Icon != "🌱🌱🌱🌱" || a.Instructions != string([]rune(want)[:1500]) {
		t.Fatal("create normalization")
	}
	plain := h.startNewSession()
	if plain == "" || plain == id || h.current().IsTopic || h.current().Pinned {
		t.Fatal("reused empty topic")
	}
	mustOK(t, h.save([]chatMessage{{Role: "user", Content: "msg"}}))
	yes := true
	names := []string{"alpha", "β", "alpha"}
	start := time.Now()
	mustOK(t, h.updateTopicMeta(plain, topicMetaPatch{Title: &long, Icon: &long, Instructions: &input, Notebook: &input, IsTopic: &yes, Pinned: &yes, EnabledPlugins: &names}))
	names[0] = "changed"
	a = h.current()
	if !a.IsTopic || !a.Pinned || a.Title != strings.Repeat("ж", 64) || a.Icon != "жжжж" || a.Instructions != string([]rune(want)[:1500]) || a.Notebook != string([]rune(want)[:3500]) || a.NotebookMsgCount != 1 || a.NotebookUpdatedAt.Before(start) {
		t.Fatal("manual metadata")
	}
	a.EnabledPlugins[1] = "changed"
	h.switchSession(id)
	saved, ok := h.sessionByID(plain)
	if !ok || !slices.Equal(saved.EnabledPlugins, []string{"alpha", "β", "alpha"}) {
		t.Fatal("plugin round trip")
	}
	if err := h.updateTopicMeta("missing", topicMetaPatch{}); err != os.ErrNotExist {
		t.Fatal(err)
	}
}

func TestTopicNotebookExpected(t *testing.T) {
	h := topicHistory(t)
	plain := h.startNewSession()
	id, err := h.createTopic("A", "", "", false)
	mustOK(t, err)
	add := func() { mustOK(t, h.appendSessionMessage(id, chatMessage{Role: "user", Content: "msg"})) }
	add()
	ok, err := h.updateTopicNotebookIfExpected(id, 0, "password=example "+strings.Repeat("я", 3600), 1)
	mustOK(t, err)
	a := h.current()
	if !ok || a.NotebookMsgCount != 1 || a.NotebookUpdatedAt.IsZero() || a.Notebook != "[redacted] "+strings.Repeat("я", 3489) {
		t.Fatal("conditional update failed")
	}
	add()
	manual := "manual"
	mustOK(t, h.updateTopicMeta(id, topicMetaPatch{Notebook: &manual}))
	before := topicBytes(t, h)
	for _, tc := range []struct {
		id        string
		old, next int
	}{{id, 1, 2}, {id, 2, 1}, {plain, 0, 1}, {"missing", 0, 1}} {
		ok, err = h.updateTopicNotebookIfExpected(tc.id, tc.old, "stale", tc.next)
		mustOK(t, err)
		if ok || !bytes.Equal(before, topicBytes(t, h)) {
			t.Fatal("unexpected write")
		}
	}
	if a = h.current(); a.Notebook != manual || a.NotebookMsgCount != 2 {
		t.Fatal("manual edit lost")
	}
}

func TestTopicListsAndDelete(t *testing.T) {
	h := topicHistory(t)
	putFile(t, h.path, `{"version":3,"active_id":"a","sessions":[
 {"id":"a","is_topic":true,"pinned":true},
 {"id":"plain","pinned":true},
 {"id":"b","is_topic":true,"pinned":true,"updated_at":"2025-01-01T00:00:00Z"},
 {"id":"c","is_topic":true,"pinned":true,"updated_at":"2025-01-01T00:00:00Z"},
 {"id":"d","is_topic":true,"updated_at":"2024-01-01T00:00:00Z"}]}`)
	ids := func(list []chatSession) string {
		var s string
		for _, a := range list {
			s += a.ID
		}
		return s
	}
	if ids(h.listPinnedTopics()) != "bca" || ids(h.listTopics()) != "bcda" {
		t.Fatal("sorting or filtering")
	}
	if err := h.deleteTopic("missing"); err != os.ErrNotExist {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{"c", "a"}, {"a", "b"}, {"b", "d"}, {"d", "plain"}} {
		mustOK(t, h.deleteTopic(step[0]))
		if _, ok := h.sessionByID(step[0]); ok || h.current().ID != step[1] {
			t.Fatal(step)
		}
	}
	if err := h.deleteTopic("plain"); err != os.ErrNotExist || h.current().ID != "plain" {
		t.Fatal("ordinary chat must survive", err)
	}
	isTopic := true
	mustOK(t, h.updateTopicMeta("plain", topicMetaPatch{IsTopic: &isTopic}))
	mustOK(t, h.deleteTopic("plain"))
	if a := h.current(); a.ID == "" || a.ID == "plain" || a.IsTopic || a.Pinned || len(a.Messages) != 0 || len(h.listSessions()) != 1 {
		t.Fatal("missing fresh session")
	}
}

func TestTopicConcurrentStores(t *testing.T) {
	h := topicHistory(t)
	id, err := h.createTopic("A", "", "", true)
	mustOK(t, err)
	plain := h.startNewSession()
	const n = 12
	var wg sync.WaitGroup
	for op := 0; op < 3; op++ {
		wg.Add(1)
		go func(store historyStore, op int) {
			defer wg.Done()
			for i := 0; i < n; i++ {
				msg := chatMessage{Role: "user", Content: fmt.Sprint(i)}
				var err error
				switch op {
				case 0:
					err = store.save([]chatMessage{msg})
				case 1:
					err = store.appendSessionMessage(id, msg)
				case 2:
					var ok bool
					ok, err = store.updateTopicNotebookIfExpected(id, i, msg.Content, i+1)
					if !ok {
						t.Error("unexpected conflict")
					}
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		}(*h, op)
	}
	wg.Wait()
	a, ok := h.sessionByID(id)
	if !ok || len(a.Messages) != n || len(a.Dates) != n || a.NotebookMsgCount != n || a.Notebook != fmt.Sprint(n-1) || h.current().ID != plain || h.load()[0].Content != fmt.Sprint(n-1) {
		t.Fatal("lost concurrent write")
	}
}
