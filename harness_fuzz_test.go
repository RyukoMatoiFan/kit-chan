package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func FuzzToolResultRoundTrip(f *testing.F) {
	f.Add("lookup", "ok", testCard)
	f.Fuzz(func(t *testing.T, name, id, s string) {
		if !utf8.ValidString(name+id+s) || !utf8.ValidString(name) || !utf8.ValidString(id) || !utf8.ValidString(s) {
			return
		}
		m := toolResult(toolCall{ID: id, Function: toolFunction{Name: name}}, chatMessage{Content: s}, nil)
		b, err := json.Marshal(m)
		mustOK(t, err)
		var got chatMessage
		mustOK(t, json.Unmarshal(b, &got))
		if got.Role != "tool" || got.Name != name || got.ToolCallID != id || got.Content != m.Content || got.Content == "" {
			t.Fatal("wire mismatch")
		}
	})
}
func FuzzObservationProjection(f *testing.F) {
	f.Add("window " + testCard)
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 32768 {
			return
		}
		o := observe("inspect_active_window", s, nil)
		if !o.Label.Tainted || o.Text != RedactOutgoingText(s) {
			t.Fatal("projection")
		}
		if _, err := (DataPolicy{}).Project(SinkWebSearch, o.Label, "private-"+s+"@"); err == nil {
			t.Fatal("private query")
		}
	})
}
func FuzzHistoryCompaction(f *testing.F) {
	f.Add("one", "two", uint8(40))
	f.Fuzz(func(t *testing.T, a, b string, n uint8) {
		if len(a)+len(b) > 65536 {
			return
		}
		var h []chatMessage
		for i := 0; i <= int(n); i++ {
			h = append(h, chatMessage{Role: "user", Content: a}, chatMessage{Role: "assistant", Content: b})
		}
		x := requestHistory(h)
		if len(x) < 2 || len(x)%2 != 0 || x[0].Role != "user" || x[len(x)-1].Content != b || len(requestHistory(x)) != len(x) || len(x) > maxHistoryMessages {
			t.Fatal("lost turn boundary")
		}
	})
}
func FuzzUTF8Truncation(f *testing.F) {
	f.Add("Я🙂中文", uint16(4))
	f.Fuzz(func(t *testing.T, s string, n uint16) {
		if !utf8.ValidString(s) {
			return
		}
		got := boundedText(s, int(n))
		if !strings.HasPrefix(s, got) || !utf8.ValidString(got) || len(got) > int(n) || min(len(s), int(n))-len(got) > 3 {
			t.Fatal("rune boundary")
		}
	})
}
func FuzzStreamAssembly(f *testing.F) {
	f.Add("тест", "好", "data: {}\n\n")
	f.Fuzz(func(t *testing.T, a, b, raw string) {
		if len(a)+len(b)+len(raw) > 65536 {
			return
		}
		_, _ = readCompletionStream(context.Background(), strings.NewReader(raw), "fixture", nil)
		if !utf8.ValidString(a) || !utf8.ValidString(b) {
			return
		}
		var buf strings.Builder
		for _, s := range []string{a, b} {
			q, _ := json.Marshal(s)
			buf.WriteString("data: {\"choices\":[{\"delta\":{\"content\":" + string(q) + "}}]}\n\n")
		}
		buf.WriteString("data: [DONE]\n\n")
		got, err := readCompletionStream(context.Background(), strings.NewReader(buf.String()), "fixture", nil)
		want := strings.TrimSpace(a + b)
		if want != "" {
			mustOK(t, err)
			if got.Content != want {
				t.Fatal("SSE mismatch")
			}
		}
	})
}
func FuzzBudgetAccounting(f *testing.F) {
	f.Add([]byte{0, 1, 1, 2, 2, 2, 3, 3})
	f.Fuzz(func(t *testing.T, ops []byte) {
		b := TurnBudget{maxModels: 8}
		for _, op := range ops {
			before := b
			var accepted bool
			switch op % 4 {
			case 0:
				accepted = b.model()
			case 1:
				accepted = b.tools([]toolCall{{}})
			case 2:
				accepted = b.tools([]toolCall{{Function: toolFunction{Name: "web_search"}}})
			case 3:
				accepted = b.repair()
			}
			if !accepted && before != b || b.ModelCalls > 8 || b.SearchCalls > 2 || b.SearchCalls > b.ToolCalls || b.ToolCalls > 16 || b.Repairs > 1 {
				t.Fatal(b)
			}
		}
	})
}
func FuzzLogicalPathRoundTrip(f *testing.F) {
	f.Add("Документ.txt")
	f.Add("..\\escape")
	root := "C:" + "\\Example\\Downloads"
	p := policyOptions{KnownFolders: []string{root}}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 512 || !utf8.ValidString(s) {
			return
		}
		logical := "Downloads\\" + s
		abs := resolveUserPath(p, logical)
		if filepath.IsAbs(abs) {
			if !insidePath(abs, root) || !strings.EqualFold(filepath.Clean(resolveUserPath(p, displayLogicalPath(p, abs))), filepath.Clean(abs)) {
				t.Fatal("path escaped or failed round trip", logical, abs)
			}
		}
	})
}
