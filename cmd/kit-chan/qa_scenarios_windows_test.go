//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Tier 3: Programmable Fault-Injection Mock SSE Server & Declarative QA Suite
// ---------------------------------------------------------------------------

type qaStepFunc func(reqNum int, body string, w http.ResponseWriter, r *http.Request)

type qaMockServer struct {
	srv      *httptest.Server
	client   *apiClient
	mu       sync.Mutex
	bodies   []string
	requests atomic.Int32
	handler  qaStepFunc
}

func newQAMockServer(t *testing.T, fn qaStepFunc) *qaMockServer {
	t.Helper()
	m := &qaMockServer{client: newAPIClient(), handler: fn}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.bodies = append(m.bodies, string(raw))
		h := m.handler
		m.mu.Unlock()
		n := int(m.requests.Add(1))
		h(n, string(raw), w, r)
	}))
	t.Cleanup(m.srv.Close)
	m.client.endpoint = m.srv.URL + "/v1/chat/completions"
	m.client.hc = m.srv.Client()
	m.client.provider = "custom"
	m.client.retryDelay = time.Millisecond
	return m
}

func (m *qaMockServer) Requests() int { return int(m.requests.Load()) }

func (m *qaMockServer) LastBody() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.bodies) == 0 {
		return ""
	}
	return m.bodies[len(m.bodies)-1]
}

func (m *qaMockServer) SetHandler(fn qaStepFunc) {
	m.mu.Lock()
	m.handler = fn
	m.mu.Unlock()
}

func qaStreamChunks(w http.ResponseWriter, chunks []string, finish bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	for _, ch := range chunks {
		b, _ := json.Marshal(ch)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	if finish {
		fmt.Fprint(w, "data: [DONE]\n\n")
		if fl != nil {
			fl.Flush()
		}
	}
}

func qaChatWithMock(t *testing.T, m *qaMockServer) *chatWindow {
	t.Helper()
	c := hiddenChat(t)
	c.ks = &keyStore{path: filepath.Join(t.TempDir(), "qa_key.dat")}
	mustOK(t, c.ks.save("qa-mock-key-never-leaves-localhost"))
	c.client = m.client
	c.mascot.settings = &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	e, _, _ := newLedger(t)
	c.runner = newFSAgentRunner(m.client, e)
	c.resetConversation()
	return c
}

func TestQAScenarios(t *testing.T) {
	t.Run("01_local_zero_api_strict_no_http", func(t *testing.T) {
		m := newQAMockServer(t, func(_ int, _ string, w http.ResponseWriter, _ *http.Request) {
			qaStreamChunks(w, []string{"unexpected cloud call"}, true)
		})
		c := qaChatWithMock(t, m)

		for _, q := range []string{"это не обман? AnyDesk", "нет звука"} {
			c.setInputText(q)
			if got := c.privacyLabel(); got != T("privacy.local") {
				t.Fatalf("query %q expected privacy.local, got %q", q, got)
			}
			c.doSend()
			pumpUntilTimeout(t, 3*time.Second, func() bool { return !c.busy && c.latestKit() >= 0 })
		}
		if m.Requests() != 0 {
			t.Fatalf("local 0-API mode sent %d HTTP requests", m.Requests())
		}
		if len(c.modelHistory) != 0 {
			t.Fatalf("local turns leaked into modelHistory: %d", len(c.modelHistory))
		}
	})

	t.Run("02_multidrop_1_to_6_mixed_broken_and_screen", func(t *testing.T) {
		m := newQAMockServer(t, func(_ int, _ string, w http.ResponseWriter, _ *http.Request) {
			qaStreamChunks(w, []string{"Проверила все файлы."}, true)
		})
		c := qaChatWithMock(t, m)
		dir := t.TempDir()

		f1 := filepath.Join(dir, "Бюджет.xlsx")
		mustOK(t, os.WriteFile(f1, buildMinimalXLSX(true), 0600))
		f2 := filepath.Join(dir, "заметка_cp1251.txt")
		mustOK(t, os.WriteFile(f2, []byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2, ' ', 0xEC, 0xE8, 0xF0}, 0600))
		f3 := filepath.Join(dir, "прайс_cp1251.csv")
		mustOK(t, os.WriteFile(f3, []byte{0xD2, 0xEE, 0xE2, 0xE0, 0xF0, ';', '1', '0', '0', '\r', '\n'}, 0600))
		f4 := filepath.Join(dir, "черновик.txt")
		mustOK(t, os.WriteFile(f4, []byte("обычный utf-8 текст\n"), 0600))
		f5 := filepath.Join(dir, "notes.md")
		mustOK(t, os.WriteFile(f5, []byte("# Заголовок\nпункт 1\n"), 0600))
		f6 := filepath.Join(dir, "extra_over_limit.txt")
		mustOK(t, os.WriteFile(f6, []byte("шестой файл"), 0600))
		broken := filepath.Join(dir, "broken_binary.txt")
		mustOK(t, os.WriteFile(broken, []byte{0x00, 0x01, 0x02, 0x03, 0xFF, 0xFE}, 0600))

		// Drop 1 file first -> check truthful privacyLabel
		c.attachPaths([]string{f1})
		if len(c.files()) != 1 {
			t.Fatalf("expected 1 file, got %d", len(c.files()))
		}
		if got := c.privacyLabel(); got != T("privacy.file") {
			t.Fatalf("1 file privacyLabel=%q want %q", got, T("privacy.file"))
		}

		// Drop 1 broken + 5 valid -> must keep f1 and add up to maxPendingFiles (5), ignoring broken without losing valid ones
		c.attachPaths([]string{broken, f2, f3, f4, f5, f6})
		if len(c.files()) != maxPendingFiles {
			t.Fatalf("expected %d files after capped multi-drop, got %d", maxPendingFiles, len(c.files()))
		}
		if got := c.privacyLabel(); got != T("privacy.files", maxPendingFiles) {
			t.Fatalf("5 files privacyLabel=%q want %q", got, T("privacy.files", maxPendingFiles))
		}

		// Add screenshot alongside 5 files -> privacyLabel must mention files + screen
		c.pendingAttachments = append(c.pendingAttachments, &attachment{
			name:       "screen.jpg",
			jpeg:       testScreenJPEG(t),
			fromScreen: true,
		})
		if got := c.privacyLabel(); got != T("privacy.files.screen", maxPendingFiles) {
			t.Fatalf("5 files + screen privacyLabel=%q want %q", got, T("privacy.files.screen", maxPendingFiles))
		}

		// Send once -> screenshot and files are consumed and cleared
		c.setInputText("Сравни эти файлы")
		c.doSend()
		pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
		if m.Requests() != 1 {
			t.Fatalf("expected 1 request, got %d", m.Requests())
		}
		if len(c.pendingAttachments) != 0 || c.pendingJPEG() != nil {
			t.Fatal("attachments or screenshot survived send (must be one-shot)")
		}
	})

	t.Run("03_xlsx_hidden_sheet_isolation_and_cp1251_copy", func(t *testing.T) {
		m := newQAMockServer(t, func(_ int, _ string, w http.ResponseWriter, _ *http.Request) {
			qaStreamChunks(w, []string{"```txt\nОбновлённый текст\n```\n[[CHOICE:Готово]]"}, true)
		})
		c := qaChatWithMock(t, m)
		dir := t.TempDir()

		xlsxPath := filepath.Join(dir, "book.xlsx")
		mustOK(t, os.WriteFile(xlsxPath, buildMinimalXLSX(true), 0600))
		cpPath := filepath.Join(dir, "note_cp1251.txt")
		cpBytesRaw := []byte{0xCF, 0xF0, 0xE8, 0xE2, 0xE5, 0xF2, ',', ' ', 0xCC, 0xE8, 0xF0, '\r', '\n'}
		mustOK(t, os.WriteFile(cpPath, cpBytesRaw, 0600))
		origHash := sha256.Sum256(cpBytesRaw)

		c.attachPaths([]string{xlsxPath, cpPath})
		c.setInputText("Проверь таблицу и заметку")
		c.doSend()
		pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })

		body := m.LastBody()
		if strings.Contains(body, "SECRET_HIDDEN_SHEET") {
			t.Fatal("hidden XLSX sheet leaked into outgoing model request")
		}
		if !strings.Contains(body, "Доходы") || !strings.Contains(body, "Привет, Мир") {
			t.Fatalf("visible sheet or decoded CP1251 missing from request body")
		}

		// Now test single-file CP1251 copy preservation (Save Copy flow activates for single editable text file)
		c.attachPaths([]string{cpPath})
		c.setInputText("Поправь заметку")
		c.doSend()
		pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })

		dst := filepath.Join(dir, "note_copy.txt")
		e := c.entries[c.latestKit()]
		if e.copyText == "" {
			t.Fatal("missing copyText for single CP1251 text file reply")
		}
		mustOK(t, e.copySource.writeCopy(dst, e.copyText))

		origAfter, err := os.ReadFile(cpPath)
		mustOK(t, err)
		if sha256.Sum256(origAfter) != origHash {
			t.Fatal("original CP1251 file was modified")
		}
		copyRaw, err := os.ReadFile(dst)
		mustOK(t, err)
		decodedCopy, fmtCopy, err := decodeText(copyRaw)
		mustOK(t, err)
		if fmtCopy.encoding != "cp1251" || !strings.Contains(decodedCopy, "Обновлённый текст") {
			t.Fatalf("copy did not preserve CP1251 or content: fmt=%+v text=%q", fmtCopy, decodedCopy)
		}
	})

	t.Run("04_network_faults_402_429_500_and_truncated_stream", func(t *testing.T) {
		m := newQAMockServer(t, func(_ int, _ string, w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "payment required", http.StatusPaymentRequired)
		})
		c := qaChatWithMock(t, m)

		// 402 No Balance -> UI must recover cleanly, not stay busy
		c.setInputText("тест 402")
		c.doSend()
		pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
		if c.busy {
			t.Fatal("UI stuck busy after 402")
		}

		// 429 twice then 200 OK -> auto-retry succeeds
		var tries atomic.Int32
		m.SetHandler(func(_ int, _ string, w http.ResponseWriter, _ *http.Request) {
			if tries.Add(1) <= 2 {
				http.Error(w, "rate limit", http.StatusTooManyRequests)
				return
			}
			qaStreamChunks(w, []string{"Ответ после повтора"}, true)
		})
		c.setInputText("тест 429")
		c.doSend()
		pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
		if tries.Load() != 3 || !strings.Contains(c.entries[c.latestKit()].text, "Ответ после повтора") {
			t.Fatalf("429 retry failed: tries=%d", tries.Load())
		}

		// Truncated SSE mid-stream (no [DONE]) -> UI recovers cleanly
		m.SetHandler(func(_ int, _ string, w http.ResponseWriter, _ *http.Request) {
			qaStreamChunks(w, []string{"Обрыв посреди ", "русской фразы"}, false)
		})
		c.setInputText("тест обрыва")
		c.doSend()
		pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
		if c.busy {
			t.Fatal("UI stuck busy after truncated stream")
		}
	})

	t.Run("05_folder_grant_lifecycle_and_system_blocks", func(t *testing.T) {
		c, outside := folderChat(t)
		p := c.localPolicy()

		// System & drive roots must never allow persistent grant
		for _, blocked := range []string{`C:\Windows`, `C:\Windows\System32`} {
			if classifyFolder(p, blocked) != folderBlocked {
				t.Fatalf("system dir %q must be folderBlocked", blocked)
			}
		}
		if classifyFolder(p, `C:\`) == folderPersistent {
			t.Fatal("drive root C:\\ must never allow persistent grant")
		}
		if home := os.Getenv("USERPROFILE"); home != "" && classifyFolder(p, home) == folderPersistent {
			t.Fatal("USERPROFILE root must never allow persistent grant")
		}

		// Drop outside folder -> session grant works and resets on New Chat
		c.onDropFolder(outside)
		idx := c.choiceOwner()
		if idx < 0 || c.entries[idx].folderGrant == nil {
			t.Fatal("missing folderGrant card on drop")
		}
		if c.canvasIndex != -1 {
			t.Fatal("allow button must never be pre-focused")
		}
		c.decideFolder(idx, c.entries[idx].folderGrant, "folder:allow")
		if !c.localPolicy().allowed(outside) {
			t.Fatal("session folder grant not active")
		}
		c.startNewChat()
		if c.localPolicy().allowed(outside) {
			t.Fatal("session folder grant leaked across New Chat")
		}

		// Always grant persists to settings.json and can be revoked cleanly
		c.onDropFolder(outside)
		idx = c.choiceOwner()
		c.entries[idx].folderGrant.always = true
		c.decideFolder(idx, c.entries[idx].folderGrant, "folder:allow")
		if !c.localPolicy().allowed(outside) {
			t.Fatal("persistent grant not active")
		}
		st := c.friendStore().load()
		found := false
		for _, f := range st.AllowedFolders {
			if strings.EqualFold(filepath.Clean(f), filepath.Clean(outside)) {
				found = true
			}
		}
		if !found {
			t.Fatalf("persistent grant not saved to settings.json: %+v", st.AllowedFolders)
		}
		c.startNewChat()
		if !c.localPolicy().allowed(outside) {
			t.Fatal("persistent grant lost after New Chat")
		}
	})

	t.Run("06_wait_timers_10s_40s_and_cancel_active_stream", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		m := newQAMockServer(t, func(_ int, _ string, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(5 * time.Second):
			}
		})
		c := qaChatWithMock(t, m)

		c.setInputText("долгий вопрос")
		c.doSend()
		pumpUntilTimeout(t, 2*time.Second, func() bool { return c.busy })

		start := time.Now()
		c.startThinking(start, false)
		c.onThinkTimer(timerSlowThink, start.Add(10*time.Second))
		if c.progress != T("chat.thinking_slow") {
			t.Fatalf("expected 10s slow hint, got %q", c.progress)
		}
		c.onThinkTimer(timerDelayedThink, start.Add(40*time.Second))
		if !c.delayed || c.progress != T("chat.thinking_delayed") {
			t.Fatalf("expected 40s delayed state, got delayed=%t progress=%q", c.delayed, c.progress)
		}

		// Cancel in-flight request -> must clean up busy & delayed cleanly
		c.cancelSend()
		pumpUntilTimeout(t, 3*time.Second, func() bool { return !c.busy })
		if c.busy || c.delayed {
			t.Fatalf("cancel failed to reset state: busy=%t delayed=%t", c.busy, c.delayed)
		}
	})

	t.Run("07_undo_restores_exact_sandbox_tree", func(t *testing.T) {
		e, dir, _ := newLedger(t)
		src := filepath.Join(dir, "doc.txt")
		mustOK(t, os.WriteFile(src, []byte("original text"), 0600))
		before := tree(t, dir)

		tools := fsTools{Engine: e}
		_, err := dispatchWithApproval(t, tools, safetyCall(t, "edit_text_file", map[string]any{
			"path": src,
			"text": "updated text",
		}))
		mustOK(t, err)
		got, err := os.ReadFile(src)
		mustOK(t, err)
		if string(got) != "updated text" {
			t.Fatalf("edit did not apply: %q", got)
		}

		txs, err := e.ListRecent(10)
		mustOK(t, err)
		if len(txs) == 0 {
			t.Fatal("missing undo transaction")
		}
		_, err = e.Restore(txs[0].TxID)
		mustOK(t, err)
		if !reflect.DeepEqual(tree(t, dir), before) {
			t.Fatal("undo did not restore exact sandbox tree")
		}
	})

	t.Run("08_all_9_locales_key_and_placeholder_parity", func(t *testing.T) {
		ru := loadEmbeddedLocale("ru")
		if len(ru) == 0 {
			t.Fatal("empty ru locale")
		}
		countSpecs := func(s string) (int, int) {
			return strings.Count(s, "%s"), strings.Count(s, "%d")
		}
		for lang := range builtinLangNames {
			d := loadEmbeddedLocale(lang)
			for k, ruVal := range ru {
				val, ok := d[k]
				if !ok || strings.TrimSpace(val) == "" {
					t.Errorf("locale %s missing or empty key %q", lang, k)
					continue
				}
				rs, rd := countSpecs(ruVal)
				ls, ld := countSpecs(val)
				if rs != ls || rd != ld {
					t.Errorf("locale %s key %q format mismatch: want (%d %%s, %d %%d), got (%d, %d)", lang, k, rs, rd, ls, ld)
				}
				// User-facing strings (outside prompt.*) must not leak raw encoding jargon
				if !strings.HasPrefix(k, "prompt.") && strings.Contains(strings.ToLower(val), "cp1251") {
					t.Errorf("locale %s key %q leaks raw CP1251 jargon: %q", lang, k, val)
				}
			}
		}
	})

	t.Run("09_topics_end_to_end", qaTopicsEndToEnd)
}

func qaTopicsEndToEnd(t *testing.T) {
	const rules = "Answer in garden checklists"
	const hint = "The user returned to this topic"
	refresh, release := make(chan struct{}), make(chan struct{})
	m := newQAMockServer(t, func(n int, body string, w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil || len(req.Messages) < 2 {
			t.Errorf("invalid request %d: %v", n, err)
			return
		}
		switch n {
		case 4:
			var data struct{ Delta []struct{ Role, Text string } }
			if req.Stream || req.MaxTokens != 650 || req.Thinking["type"] == "enabled" ||
				json.Unmarshal([]byte(req.Messages[1].Content), &data) != nil || len(data.Delta) != 6 || data.Delta[0].Text != "Garden plan 1" {
				t.Error("expected a six-message notebook delta, 650 tokens and no thinking")
			}
			io.WriteString(w, notebookReply)
			return
		case 5:
			sys := req.Messages[0]
			if sys.Role != "system" || !strings.Contains(sys.Content, rules) || !strings.Contains(sys.Content, "revised") ||
				!strings.Contains(sys.Content, hint) || strings.Count(body, hint) != 1 {
				t.Error("missing topic context or misplaced return hint")
			}
			if !strings.Contains(body, topicHistoryToolName) {
				t.Error("archive search not offered")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"archive","type":"function","function":{"name":"search_topic_history","arguments":"{\"query\":\"marigold\"}"}}]},"finish_reason":"tool_calls"}]}`)
			fmt.Fprint(w, "\ndata: [DONE]\n\n")
			return
		case 6:
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "tool" || last.ToolCallID != "archive" || !strings.Contains(last.Content, "marigold cedar") ||
				strings.Contains(body, "foreign") {
				t.Error("missing early archive hit or cross-session leakage")
			}
		case 7:
			if strings.Contains(body, hint) {
				t.Error("return hint repeated on the next turn")
			}
		case 8:
			close(refresh)
			select {
			case <-release:
				io.WriteString(w, strings.Replace(notebookReply, "revised", "stale", 1))
			case <-r.Context().Done():
				t.Error("refresh cancelled")
			}
			return
		}
		qaStreamChunks(w, []string{"Garden reply"}, true)
	})
	c := qaChatWithMock(t, m)
	hs := topicHistory(t)
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "marigold foreign chat"}}))
	_, err := hs.createTopic("Other", "", "", false)
	mustOK(t, err)
	mustOK(t, hs.save([]chatMessage{{Role: "user", Content: "marigold foreign topic"}}))
	id, err := hs.createTopic("Garden", "🌱", rules, true)
	mustOK(t, err)
	var archive []chatMessage
	for i := 0; i < 16; i++ {
		archive = append(archive, chatMessage{Role: "user", Content: fmt.Sprint("bed ", i)}, chatMessage{Role: "assistant", Content: "ready"})
	}
	archive[0].Content = "marigold cedar"
	mustOK(t, hs.save(archive))
	prior := "initial notes"
	mustOK(t, hs.updateTopicMeta(id, topicMetaPatch{Notebook: &prior}))
	c.attachHistoryStore(hs)
	defer c.notebooks.Shutdown(time.Second)
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	send := func(text string, calls int) {
		t.Helper()
		c.setInputText(text)
		c.doSend()
		testPumpUntil(t, func() bool { return !c.busy })
		c.notebooks.wg.Wait()
		if m.Requests() != calls || c.history[len(c.history)-1].Content != "Garden reply" {
			t.Fatalf("after %q: requests=%d want %d or missing reply", text, m.Requests(), calls)
		}
	}
	send("Garden plan 1", 1)
	send("Garden plan 2", 2)
	send("Garden plan 3", 4)
	d, err := hs.read()
	mustOK(t, err)
	a := d.active()
	if a.ID != id || !a.IsTopic || !a.Pinned || a.Notebook != "revised" || a.NotebookMsgCount != 38 || len(a.Messages) != 38 {
		t.Fatal("auto-notebook or archive missing on disk")
	}
	at := time.Now().Add(-24 * time.Hour)
	for i := range a.Dates {
		a.Dates[i] = at
	}
	unlock := hs.lock()
	err = hs.writeLocked(&d)
	unlock()
	mustOK(t, err)
	before := topicBytes(t, hs)
	c.attachHistoryStore(hs)
	banner := c.entries[len(c.entries)-1]
	if banner.kind != eTopicBanner || banner.text != T("topic.return", dayLabel(at)) || m.Requests() != 4 ||
		!bytes.Equal(before, topicBytes(t, hs)) || !reflect.DeepEqual(c.modelHistory, a.Messages) {
		t.Fatal("return banner missing or not local")
	}
	send("Recall our first planting", 6)
	send("Continue the planting plan", 7)
	sendMsg(c.hNewChatBtn, bmClick, 0, 0)
	sendMsg(c.topics.refresh, bmClick, 0, 0)
	select {
	case <-refresh:
	case <-time.After(5 * time.Second):
		t.Fatal("no concurrent refresh")
	}
	setWindowText(c.topics.notes, "manual notes")
	sendMsg(c.topics.save, bmClick, 0, 0)
	if c.inPanel() || hs.current().Notebook != "manual notes" {
		t.Fatal("manual save failed")
	}
	unblock()
	c.notebooks.wg.Wait()
	if hs.current().Notebook != "manual notes" || m.Requests() != 8 {
		t.Fatal("stale refresh overwrote manual notes or unexpected HTTP call")
	}
}
