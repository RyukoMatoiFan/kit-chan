package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestDraftAfter401(t *testing.T) {
	for _, mode := range []string{"text", "erased", "attachments", "after401", "untouched"} {
		t.Run(mode, func(t *testing.T) {
			c := hiddenChat(t)
			c.ks = &keyStore{path: filepath.Join(t.TempDir(), "test.dat")}
			c.busy = true
			c.lastDraft = "A"
			a := &attachment{name: "A.txt"}
			r := apiResult{err: &apiError{Status: 401, Kind: errKindInvalidKey}, sentAttachments: []*attachment{a}, attachmentGen: c.attachmentGen, inputGen: c.inputGen}
			want := ""
			switch mode {
			case "text":
				want = "B"
				c.setInputText(want)
			case "erased":
				c.setInputText("B")
				c.setInputText("")
			case "attachments":
				c.attachmentGen++
			}
			c.applyResult(r)
			if !c.keyOpen {
				t.Fatal("missing key panel")
			}
			if mode == "untouched" || mode == "after401" {
				if !c.pendingSend || getWindowText(c.hInput) != "A" || len(c.pendingAttachments) != 1 || c.pendingAttachments[0] != a {
					t.Fatal("retry lost")
				}
				if mode == "untouched" {
					return
				}
				want = "B"
				c.setInputText(want)
			} else if c.pendingSend || len(c.pendingAttachments) != 0 {
				t.Fatal("restored stale draft")
			}
			setWindowText(c.hKeyEdit, "fixture")
			c.keyPanelSave()
			if c.keyOpen || c.busy || c.reqSeq != 0 || getWindowText(c.hInput) != want {
				t.Fatal("draft sent or overwritten")
			}
		})
	}
}

func TestReplyCopyPreservesContent(t *testing.T) {
	c := hiddenChat(t)
	const want = "key,value\nx,__ID__"
	a := &attachment{name: "a.csv", textFormat: textFormat{encoding: "utf8"}}
	c.onResult(apiResult{reply: "```csv\n" + want + "\n```\n[[CHOICE:Next]][[ACTION:help]]", sentAttachments: []*attachment{a}})
	e := c.entries[c.latestKit()]
	path := filepath.Join(t.TempDir(), "b.csv")
	mustOK(t, e.copySource.writeCopy(path, e.copyText))
	got, err := os.ReadFile(path)
	mustOK(t, err)
	if string(got) != want {
		t.Fatalf("%q", got)
	}
	const md = "  # Heading\n**bold** and `code`\n```go\nx\n```\n"
	const blocks = "```go\r\nx\r\n```\r\n\r\n```go\r\ny\r\n```"
	if replyCopyText(md) != md || replyCopyText(blocks) != blocks {
		t.Fatal("modified Markdown")
	}
}

func TestAbandonedFolderTurn(t *testing.T) {
	for _, mode := range []string{"decline", "dismiss", "send"} {
		t.Run(mode, func(t *testing.T) {
			c, path := folderChat(t)
			c.history = []chatMessage{{Role: "user", Content: "old"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "abandoned"}}
			c.modelHistory = append([]chatMessage(nil), c.history...)
			i := len(c.entries)
			c.appendYouHistory("abandoned", 2, "abandoned")
			c.offerFolder(path, &agentRequest{UserText: "abandoned"})
			switch mode {
			case "decline":
				e := c.entries[c.choiceOwner()]
				c.onChoiceClick(e.choices[len(e.choices)-1])
			case "dismiss":
				c.dismissFolderGrant()
			case "send":
				client := safetyModel(t, "done")
				client.provider = "custom"
				c.client = client
				c.runner = newFSAgentRunner(client, c.runner.engine)
				c.setInputText("unrelated question")
				c.doSend()
				pumpUntilTimeout(t, 5*time.Second, func() bool { return !c.busy })
			}
			if c.pendingFolderContinuation != nil || c.entries[i].hasHistory {
				t.Fatal("dangling grant or history index")
			}
			for _, h := range [][]chatMessage{c.history, c.modelHistory} {
				if len(h) < 2 || h[1].Content != "done" || h[len(h)-1].Role != "assistant" {
					t.Fatal("incorrect history", h)
				}
				if mode == "send" {
					if len(h) != 4 || h[2].Content != "unrelated question" {
						t.Fatal("new query lost", h)
					}
				} else if len(h) != 2 {
					t.Fatal("abandoned query", h)
				}
			}
		})
	}
}

func TestHiddenBusyTimers(t *testing.T) {
	c := hiddenChat(t)
	c.busy = true
	start := time.Now()
	c.startThinking(start, false)
	sendMsg(c.hwnd, wmClose, 0, 0)
	c.onThinkTimer(timerSlowThink, start.Add(10*time.Second))
	if c.progress != T("chat.thinking_slow") {
		t.Fatal("lost 10s deadline")
	}
	c.onThinkTimer(timerDelayedThink, start.Add(40*time.Second))
	sendMsg(c.hwnd, wmClose, 0, 0)
	if !c.delayed || c.progress != T("chat.thinking_delayed") {
		t.Fatal("lost delayed state")
	}
}

func TestTranscriptPastedImage(t *testing.T) {
	c := hiddenChat(t)
	c.entries = []entry{{kind: eYou, attachments: []entryAttachment{{kind: "image", screenRaw: testScreenJPEG(t)}}}}
	c.openEntryAttachment(0, 0)
	if activeLightbox == nil {
		t.Fatal("image did not open")
	}
}

func TestDroppedFolderQueue(t *testing.T) {
	c, first := folderChat(t)
	second := t.TempDir()
	c.attachPaths([]string{first, second})
	for n, path := range []string{first, second} {
		i := c.choiceOwner()
		if i < 0 || c.entries[i].folderGrant == nil || c.entries[i].folderGrant.path != path {
			t.Fatal("wrong active folder", n)
		}
		for j, e := range c.entries {
			if j != i && e.folderGrant != nil {
				t.Fatal("two grants")
			}
		}
		action := "folder:allow"
		if n == 1 {
			action = "folder:decline"
		}
		c.decideFolder(i, c.entries[i].folderGrant, action)
	}
	if c.pendingFolderContinuation != nil || !c.localPolicy().allowed(first) || c.localPolicy().allowed(second) {
		t.Fatal("wrong grants")
	}
	c.startNewChat()
	c.attachPaths([]string{first, second})
	c.resetConversation()
	if c.pendingFolderContinuation != nil {
		t.Fatal("queue survived reset")
	}
}

func TestWorkbookCellSeparators(t *testing.T) {
	rows := "<row><c><v>a&#9;b</v></c><c><v>c</v></c></row><row><c><v>a</v></c><c><v>b</v></c><c><v>c</v></c></row><row><c><v>x&#13;y&#10;z</v></c></row>"
	x, err := parseXLSX(workbookFixture(t, rows, sheetPath, false, false))
	mustOK(t, err)
	if x.Text != "[Бюджет]\na b\tc\na\tb\tc\nx y z\n" {
		t.Fatalf("%q", x.Text)
	}
}

func TestHistoryAttachmentLocales(t *testing.T) {
	for lang := range builtinLangNames {
		d := loadEmbeddedLocale(lang)
		s := fmt.Sprintf("ask  "+d["chat.tag_file"]+"  "+d["chat.tag_image"], "a.txt", "p.jpg")
		clean, a := parseHistoryAttachments(s)
		if clean != "ask" || len(a) != 2 || a[0].kind != "file" || a[0].label != "a.txt" || a[1].kind != "image" || a[1].label != "p.jpg" {
			t.Fatal(lang, clean, a)
		}
	}
	if _, a := parseHistoryAttachments("[file: a.txt]  [unknown p.jpg]"); len(a) != 0 {
		t.Fatal("merged tags")
	}
}

func TestExclusiveCopyFailure(t *testing.T) {
	p := filepath.Join(t.TempDir(), "copy.txt")
	err := writeExclusive(p, io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if _, err = os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("partial copy remains")
	}
	mustOK(t, os.WriteFile(p, []byte("original"), 0600))
	if !errors.Is(writeExclusive(p, strings.NewReader("new")), os.ErrExist) {
		t.Fatal("expected collision")
	}
	b, err := os.ReadFile(p)
	mustOK(t, err)
	if string(b) != "original" {
		t.Fatal("original lost")
	}
}
