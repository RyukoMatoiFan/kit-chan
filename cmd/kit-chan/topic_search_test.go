package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTopicSearchPrivacy(t *testing.T) {
	req := agentRequest{topic: chatSession{IsTopic: true, Notebook: "Plan for silver meadow", Instructions: "  "}}
	nav := req.navigation([]chatMessage{{Role: "system", Content: "Never claim absence, all matches or the latest file. Plan for silver meadow"}})
	if !nav.tainted || len(nav.policy.private) != 1 {
		t.Fatal("expected only the notebook as private context")
	}
	label := DataLabel{Source: SourceUser, Tainted: nav.tainted}
	if _, err := nav.policy.SanitizePublicSearchQuery(label, "latest file"); err != nil {
		t.Fatal(err)
	}
	if _, err := nav.policy.SanitizePublicSearchQuery(label, "silver meadow"); err != errPrivacyBlocked {
		t.Fatal("notebook fragment allowed", err)
	}
}

func TestTopicSearchArchive(t *testing.T) {
	h := topicHistory(t)
	for _, plain := range []bool{false, true} {
		id, err := h.createTopic("other", "", "", false)
		mustOK(t, err)
		if plain {
			id = h.startNewSession()
		}
		mustOK(t, h.appendSessionMessage(id, chatMessage{Role: "user", Content: "Маркер foreign"}))
	}
	id, err := h.createTopic("active", "", "", false)
	mustOK(t, err)
	msgs := []chatMessage{{Role: "user", Content: "Маркер: документы, CAFÉ 東京 Привет κόσμος"}}
	for i := 0; i < 35; i++ {
		msgs = append(msgs, chatMessage{Role: "assistant", Content: "later"})
	}
	mustOK(t, h.save(msgs))
	req := agentRequest{SessionID: id, topic: h.current()}
	now := time.Date(2026, 1, 7, 10, 0, 0, 0, time.Local)
	req.topic.Dates[0] = now.AddDate(0, 0, -1)
	for _, q := range []string{"маркер", "документами", "ghbdtn", "вчера документы", "café", "東京", "ΚΌΣΜΟΣ"} {
		got, err := req.searchTopic(`{"query":"`+q+`"}`, now)
		mustOK(t, err)
		if !strings.Contains(got, "Маркер") || !strings.Contains(got, "2026-01-06") || strings.Contains(got, "foreign") {
			t.Fatalf("%s: %s", q, got)
		}
	}
	if got, _ := req.searchTopic(`{"query":"сегодня документы"}`, now); strings.Contains(got, "Маркер") {
		t.Fatal("date filter")
	}
	req.SessionID = "other"
	if got, err := req.searchTopic(`{"query":"маркер"}`, now); err == nil || got != "" {
		t.Fatal("cross-topic search")
	}
}

func TestTopicSearchBounds(t *testing.T) {
	a := chatSession{ID: "a", IsTopic: true}
	for i := 0; i < 20; i++ {
		a.Messages = append(a.Messages, chatMessage{Role: "user", Content: strings.Repeat("界", 300) + " needle password=example " + strings.Repeat("界", 300)})
	}
	got := searchTopicHistory(a, "needle", time.Now())
	if !utf8.ValidString(got) || len(got) > 4000 || strings.Count(got, "needle") != 5 || strings.Contains(got, "example") || !strings.Contains(got, "[redacted]") {
		t.Fatal("result bounds or redaction")
	}
}

func TestTopicSearchAgent(t *testing.T) {
	if !untrustedTool(topicHistoryToolName) {
		t.Fatal("archive must taint turn")
	}
	for _, tc := range []struct {
		n           int
		topic, want bool
	}{{10, true, false}, {11, true, true}, {35, false, false}} {
		seen := make(chan string, 4)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			seen <- string(body)
			if len(seen) == 1 {
				io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"search_topic_history","arguments":"{\"query\":\"needle\"}"}}]}}]}`)
			} else {
				io.WriteString(w, notebookReply)
			}
		}))
		t.Cleanup(srv.Close)
		runner := agentRunner{Client: &apiClient{provider: "custom", endpoint: srv.URL, hc: srv.Client(), model: "mock"}}
		a := chatSession{ID: "one", IsTopic: tc.topic, Messages: make([]chatMessage, tc.n)}
		a.Messages[0] = chatMessage{Role: "user", Content: "needle archived"}
		_, err := runner.Run(context.Background(), agentRequest{SessionID: a.ID, topic: a, UserText: "look back", Modes: agentModes{pcDisabled: true}, Timeout: 3 * time.Second})
		mustOK(t, err)
		if len(seen) != 2 {
			t.Fatalf("requests %d", len(seen))
		}
		var first chatRequest
		mustOK(t, json.Unmarshal([]byte(<-seen), &first))
		enabled := false
		for _, tool := range first.Tools {
			enabled = enabled || tool.Function.Name == topicHistoryToolName
		}
		if enabled != tc.want || strings.Contains(<-seen, "archived") != tc.want {
			t.Fatalf("registration or execution %+v", tc)
		}
	}
}
