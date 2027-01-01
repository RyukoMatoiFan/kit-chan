package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDetectiveLinks(t *testing.T) {
	le := binary.LittleEndian
	header := func(flags uint32) []byte { b := linkFixture("x")[:76:76]; le.PutUint32(b[20:], flags); return b }
	info := make([]byte, 28)
	le.PutUint32(info[4:], 28)
	le.PutUint32(info[8:], 1)
	le.PutUint32(info[16:], 28)
	info = append(info, "C:\\work\\\x00"...)
	le.PutUint32(info[24:], uint32(len(info)))
	info = append(info, "item.pdf\x00"...)
	le.PutUint32(info, uint32(len(info)))
	ansiRaw := []byte("C:\\work\\\xee\xf2\xf7\xe5\xf2.txt")
	if decoded, ok := decodeANSI(ansiRaw); ok && strings.HasPrefix(decoded, `C:\work\`) {
		ansiInfo := make([]byte, 28)
		le.PutUint32(ansiInfo[4:], 28)
		le.PutUint32(ansiInfo[8:], 1)
		le.PutUint32(ansiInfo[16:], 28)
		ansiInfo = append(ansiInfo, ansiRaw...)
		ansiInfo = append(ansiInfo, 0)
		le.PutUint32(ansiInfo[24:], uint32(len(ansiInfo)))
		ansiInfo = append(ansiInfo, 0)
		le.PutUint32(ansiInfo, uint32(len(ansiInfo)))
		if got := linkTarget(append(header(2), ansiInfo...)); got != decoded {
			t.Fatalf("ANSI LinkInfo = %q, want %q", got, decoded)
		}
	}
	relative := append(header(12), 1, 0, 'x', 5, 0, 'a', '.', 'p', 'd', 'f')
	for want, b := range map[string][]byte{`C:\work\item.pdf`: append(header(2), info...), `C:\папка\отчёт.pdf`: linkFixture(`C:\папка\отчёт.pdf`), "a.pdf": relative} {
		if got := linkTarget(b); got != want {
			t.Error(got, want)
		}
		for i := range b {
			if linkTarget(b[:i]) != "" {
				t.Fatal(i)
			}
		}
		for i := range b {
			b[i] ^= 255
			_ = linkTarget(b)
			b[i] ^= 255
		}
	}
	e, d, ops := newLedger(t)
	commitOps(t, e, ops[:1])
	links := t.TempDir()
	existing := filepath.Join(d, "отчёт.pdf")
	putFile(t, existing, "file")
	for _, file := range []string{"отчёт.pdf", "отчёт2.pdf", "q.txt", "password.txt", "договор.pdf"} {
		putFile(t, filepath.Join(links, file+".lnk"), string(linkFixture(filepath.Join(d, file))))
	}
	for q, n := range map[string]int{"привет": 0, "«где файл»": 0, "потерял otchet": 2, "я потеряла отчёты": 2, "потерял dogovor": 0, "куда делся": 3} {
		hints := investigateRecent(context.Background(), e, q, []string{links})
		if len(hints) != n {
			t.Fatal(q, hints)
		}
		for _, hint := range hints {
			if hint.Status != map[string]string{"отчёт.pdf": "exists", "отчёт2.pdf": "missing", "q.txt": "staged_or_recycled"}[filepath.Base(hint.Path)] {
				t.Fatal(hint)
			}
		}
	}
}

func TestCoverageAndLeafPins(t *testing.T) {
	p, d := fixture(t)
	e := &undoEngine{Policy: p}
	putFile(t, filepath.Join(d, "nested", "отчёт.pdf"), "hit")
	for _, name := range []string{"other.pdf", "other.txt", "a.png", "b.xls"} {
		putFile(t, filepath.Join(d, name), "x")
	}
	for _, recent := range []bool{false, true} {
		scan := func(full bool) ([]string, int) {
			pins := 0
			a := fsArguments{Path: d, Query: "otchet", Depth: 4, Pattern: "*otchet*", hooks: &searchHooks{fullScan: full, beforePin: func(string) { pins++ }}}
			if recent {
				files, complete, err := findRecentFiles(context.Background(), e, a, "", time.Now())
				mustOK(t, err)
				if !complete || len(files) != 1 {
					t.Fatal(files, complete)
				}
				return []string{files[0].path}, pins
			}
			raw, err := searchAllowed(context.Background(), p, a)
			mustOK(t, err)
			var data struct {
				SearchCoverage
				Paths []string
			}
			mustOK(t, json.Unmarshal([]byte(raw), &data))
			if !data.Complete || len(data.Paths) != 1 {
				t.Fatal(raw)
			}
			return data.Paths, pins
		}
		full, before := scan(true)
		fast, after := scan(false)
		if !reflect.DeepEqual(full, fast) || after >= before {
			t.Fatal(full, fast, after, before)
		}
	}
	e.Policy.AllowedFolders = []string{filepath.Join(d, "unavailable")}
	for _, q := range []string{"nothing", "отчет"} {
		var c SearchCoverage
		text, _, err := recentReport(context.Background(), e, fsArguments{Query: q}, &c)
		mustOK(t, err)
		if c.Complete || !strings.Contains(text, "unavailable") || !strings.Contains(text, T("recent.partial")) || strings.Contains(text, T("recent.empty")) {
			t.Fatal(c, text)
		}
	}
	var c SearchCoverage
	_, err := scanRecent(context.Background(), e, fsArguments{}, time.Now(), func(string) (*os.File, error) { return nil, os.ErrPermission }, &c)
	mustOK(t, err)
	if c.Complete || len(c.SkippedRoots) != 2 {
		t.Fatal(c)
	}
}

func TestCycleBranches(t *testing.T) {
	var c toolCycles
	for i, k := range "ABABABAB" {
		if c.allow(string(k)) != (i < 4) {
			t.Fatal(i)
		}
	}
	c.advance()
	for _, k := range "ABAC" {
		if !c.allow(string(k)) {
			t.Fatal(k)
		}
	}
	if !c.allow("A:cursor2") {
		t.Fatal("cursor")
	}
	a := safetyCall(t, "lookup", map[string]string{"query": "a", "cursor": "1"})
	var pages toolCycles
	same := a
	same.Function.Arguments = `{ "query":"a","cursor":"1" }`
	next := safetyCall(t, "lookup", map[string]string{"query": "a", "cursor": "2"})
	if !pages.allow(actionKey(a)) || !pages.allow(actionKey(same)) || pages.allow(actionKey(a)) || !pages.allow(actionKey(next)) {
		t.Fatal("canonical cursor key")
	}
	b := safetyCall(t, "lookup", map[string]string{"query": "b"})
	client, _ := localModel(t, func(i int) (int, string) {
		if i > 8 {
			return 200, okReply("done")
		}
		if i%2 == 1 {
			return 200, evalCall(a)
		}
		return 200, evalCall(b)
	})
	calls := 0
	r := agentRunner{Client: client, Tools: probeTools, Execute: func(context.Context, toolCall) (chatMessage, error) {
		calls++
		return chatMessage{Content: "observed"}, nil
	}}
	out, err := r.Run(context.Background(), evalRequest("hi"))
	mustOK(t, err)
	if calls != 4 || out.Reply != "done" {
		t.Fatal(calls, out.Reply)
	}
}
func TestUniqueLocalAnswer(t *testing.T) {
	p, d := fixture(t)
	putFile(t, filepath.Join(d, "отчёт.pdf"), "fixture")
	client, requests := localModel(t, func(int) (int, string) { return 200, okReply("fallback") })
	r := newFSAgentRunner(client, &undoEngine{Policy: p})
	q := "найди файл otchet"
	start := time.Now()
	out, err := r.Run(context.Background(), evalRequest(q))
	mustOK(t, err)
	t.Log("unique", time.Since(start))
	if len(requests) != 0 || out.Budget.ModelCalls != 0 || len(out.localActions) != 2 || !strings.Contains(out.Reply, "отчёт.pdf") {
		t.Fatal(out.Reply, out.Budget, len(out.localActions))
	}
	for _, complex := range []string{"найди файл otchet и открой", "найди файл «otchet» и объясни что внутри"} {
		out, err = r.Run(context.Background(), evalRequest(complex))
		mustOK(t, err)
		if out.Reply != "fallback" {
			t.Fatal(complex)
		}
	}
	putFile(t, filepath.Join(d, "отчёт2.pdf"), "fixture")
	out, err = r.Run(context.Background(), evalRequest(q))
	mustOK(t, err)
	if out.Reply != "fallback" || len(requests) != 3 {
		t.Fatal(out.Reply)
	}
}

func TestDatedRecentHints(t *testing.T) {
	e, d, ops := newLedger(t)
	now := time.Now()
	yesterday := time.Date(now.Year(), now.Month(), now.Day()-1, 12, 0, 0, 0, now.Location())
	links := t.TempDir()
	stage := filepath.Join(d, "Отчёт1.txt")
	putFile(t, stage, "data")
	mustOK(t, os.Chtimes(stage, yesterday, yesterday))
	ops[0].SrcPath = stage
	commitOps(t, e, ops[:1])
	for _, base := range []string{"ОТЧЁТ1.txt", "отчёт2.txt", "отчёт3.txt", "отчёт4.txt"} {
		target := filepath.Join(d, base)
		if base == "отчёт4.txt" {
			putFile(t, target, "today")
		}
		link := filepath.Join(links, base+".lnk")
		putFile(t, link, string(linkFixture(target)))
		if base != "отчёт3.txt" {
			mustOK(t, os.Chtimes(link, yesterday, yesterday))
		}
	}
	hints := investigateRecent(context.Background(), e, "куда делся вчерашний отчёт", []string{links})
	got := map[string]string{}
	for _, h := range hints {
		got[strings.ToLower(filepath.Base(h.Path))] = h.Status
	}
	if len(hints) != 2 || got["отчёт1.txt"] != "staged_or_recycled" || got["отчёт2.txt"] != "missing" {
		t.Fatal(hints)
	}
}
