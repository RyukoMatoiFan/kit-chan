package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func offlineSearch(t *testing.T, handler http.HandlerFunc) webSearch {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return webSearch{client: srv.Client(), ddg: srv.URL + "/html", wiki: srv.URL + "/wiki"}
}

const ddgFixture = `<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fexample.org%2Fhelp&amp;ref=1">Help &amp; <b>Tips</b></a>
<a class="result__snippet">Use <b>Settings</b> &amp; try again</a>`

func TestWebSearch(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		s := offlineSearch(t, func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			if strings.Contains(q.Encode(), testCard) || q.Get("q")+q.Get("search") != "check Windows" {
				t.Error("search privacy")
			}
			if r.URL.Path == "/html" {
				if fallback {
					io.WriteString(w, strings.Repeat("x", 128<<10)+ddgFixture)
					return
				}
				io.WriteString(w, ddgFixture)
				return
			}
			if !fallback || q.Get("action") != "opensearch" {
				t.Error("unexpected fallback")
			}
			io.WriteString(w, `["check",["Help &amp; Tips"],["Use Settings &amp; try again"],["https://example.org/help"]]`)
		})
		got, err := s.search(context.Background(), "check Windows")
		mustOK(t, err)
		if got != "Help & Tips\nhttps://example.org/help\nUse Settings & try again" {
			t.Fatal(got)
		}
	}
	lite := `<a href='https://example.org' class='result-link'>Title</a><td class='result-snippet'>` + strings.Repeat("я", 600) + `</td>`
	hits := parseDDG(strings.Repeat(lite, 8))
	joined := strings.Join(hits, "\n")
	if len(hits) != 5 || utf8.RuneCountInString(joined) > 2500 || !utf8.ValidString(joined) || !strings.Contains(joined, "яя") {
		t.Fatal("lite limit")
	}
}
func TestWebSearchErrors(t *testing.T) {
	s := offlineSearch(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
	if _, err := s.search(context.Background(), "test"); err == nil {
		t.Fatal("HTTP failure ignored")
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := s.search(ctx, "test"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	s = offlineSearch(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `["x",[],[],[]]`) })
	if _, err := s.search(context.Background(), "x"); !errors.Is(err, errNoSearchResults) {
		t.Fatal(err)
	}
}
