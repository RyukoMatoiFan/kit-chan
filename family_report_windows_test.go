package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFamilyLocalReport(t *testing.T) {
	p, d := fixture(t)
	desktop := filepath.Join(d, "Desktop")
	mustOK(t, os.Mkdir(desktop, 0700))
	p.KnownFolders = []string{desktop}
	diag := pcDiagSummary{OSLabel: "Windows 11", Uptime: 2 * time.Hour, DiskFreeGB: 41, DiskTotalGB: 120, MemoryLoadPct: 53, PrinterName: "LocalPrint", NetworkUp: true}
	s := familySummary("нет звука\nпароль: magic\nsk-test-123\n+7 999 111 22 33\nИНН 1234567890\nпаспорт 45 12 345678\n123-456-789 01\n4111 1111 1111 1111", []string{"громкость"}, diag)
	for _, want := range []string{"нет звука", "громкость", "Windows 11", "2h", "41.0", "53%", "LocalPrint", T("pc.connected")} {
		if !strings.Contains(s, want) {
			t.Fatal(want, s)
		}
	}
	for _, bad := range []string{"magic", "sk-test", "999", "123456", "345678", "123-", "4111"} {
		if strings.Contains(s, bad) {
			t.Fatal(bad)
		}
	}
	now := time.Now()
	a, err := saveFamilyReport(p, s, now)
	mustOK(t, err)
	b, err := saveFamilyReport(p, "second", now)
	mustOK(t, err)
	data, err := os.ReadFile(a)
	mustOK(t, err)
	if a == b || filepath.Dir(a) != desktop || !strings.Contains(string(data), "Windows 11") {
		t.Fatal(a, b)
	}
	for _, name := range []string{"family_report_windows.go", "diag_windows.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		mustOK(t, err)
		for _, i := range f.Imports {
			if strings.HasPrefix(i.Path.Value, "\"net") {
				t.Fatal("network dependency", name)
			}
		}
	}
}

func TestFamilyOfflineStarter(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	c, err := newChatWindow(&mascot{}, &keyStore{}, nil)
	mustOK(t, err)
	defer unregisterTestClass(t, chatClass)
	defer procDestroyWindow.Call(c.hwnd)
	e, _, _ := newLedger(t)
	c.runner = newFSAgentRunner(nil, e)
	c.openKeyPanel(false)
	c.onWelcomeClick(welcomeStarterMore)
	c.lastQuickClick = time.Time{}
	c.onWelcomeClick(welcomeStarterFamily)
	testPumpUntil(t, func() bool { return c.latestKit() >= 0 })
	i := c.latestKit()
	if c.busy || len(c.history) != 0 || len(c.modelHistory) != 0 || i < 0 || len(c.entries[i].choices) != 3 {
		t.Fatal("offline preview missing", i)
	}
	for j, ch := range c.entries[i].choices {
		a, ok := c.consumeLocal(ch.Action)
		if !ok || a.kind != []string{"copy", "save", "snapshot"}[j] || !strings.Contains(a.text, T("family.intro")) {
			t.Fatal(j)
		}
	}
}
