//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNetDiagAllBranches(t *testing.T) {
	ctx := context.Background()

	r1 := runNetDiagWith(ctx, netDiagProbes{
		hasAdapter: func() bool { return false },
	})
	if r1.Stage != netStageNoAdapter || !r1.SuggestWiFi || r1.Message == "" {
		t.Fatalf("no_adapter branch = %+v", r1)
	}

	r2 := runNetDiagWith(ctx, netDiagProbes{
		hasAdapter:   func() bool { return true },
		gatewayReach: func(context.Context) bool { return false },
	})
	if r2.Stage != netStageNoGateway || r2.SuggestWiFi || r2.Message == "" {
		t.Fatalf("no_gateway branch = %+v", r2)
	}

	r3 := runNetDiagWith(ctx, netDiagProbes{
		hasAdapter:   func() bool { return true },
		gatewayReach: func(context.Context) bool { return true },
		dnsResolve:   func(context.Context) bool { return false },
	})
	if r3.Stage != netStageDNSFailed || r3.Message == "" {
		t.Fatalf("dns_failed branch = %+v", r3)
	}

	r4 := runNetDiagWith(ctx, netDiagProbes{
		hasAdapter:   func() bool { return true },
		gatewayReach: func(context.Context) bool { return true },
		dnsResolve:   func(context.Context) bool { return true },
		httpsReach:   func(context.Context) bool { return false },
	})
	if r4.Stage != netStageHTTPSFailed || r4.Message == "" {
		t.Fatalf("https_failed branch = %+v", r4)
	}

	r5 := runNetDiagWith(ctx, netDiagProbes{
		hasAdapter:   func() bool { return true },
		gatewayReach: func(context.Context) bool { return true },
		dnsResolve:   func(context.Context) bool { return true },
		httpsReach:   func(context.Context) bool { return true },
	})
	if r5.Stage != netStageAllOK || r5.Message == "" {
		t.Fatalf("all_ok branch = %+v", r5)
	}
}

func TestSafeActionWhitelistStrict(t *testing.T) {
	allowed := []string{
		actionOpenWiFi,
		actionOpenSound,
		actionOpenPrinters,
		actionOpenDisplay,
		actionOpenStorage,
		actionCheckNet,
		actionDownloads,
	}
	for _, id := range allowed {
		if !isAllowedAction(id) {
			t.Fatalf("expected %q to be allowed", id)
		}
		if actionLabel(id) == "" {
			t.Fatalf("missing label for %q", id)
		}
	}

	forbidden := []string{
		"open_explorer",
		"open_settings_windowsupdate",
		"run_cmd",
		"run_powershell",
		"ms-settings:windowsupdate",
		"",
		"../etc",
	}
	for _, id := range forbidden {
		if isAllowedAction(id) {
			t.Fatalf("forbidden action %q must NOT be allowed", id)
		}
		if err := executeWhitelistedSettingsAction(0, id); err == nil {
			t.Fatalf("executeWhitelistedSettingsAction should reject %q", id)
		}
	}
}

func TestExtractSafeAction(t *testing.T) {
	clean, act := extractSafeAction("Откройте настройки Wi-Fi.\n[[ACTION:open_settings_wifi]]")
	if act != actionOpenWiFi || strings.Contains(clean, "[[ACTION") {
		t.Fatalf("got clean=%q act=%q", clean, act)
	}

	// Disallowed action tag must still be stripped and return empty actionID.
	clean2, act2 := extractSafeAction("Попробуйте это.\n[[ACTION:run_powershell]]")
	if act2 != "" || strings.Contains(clean2, "[[ACTION") {
		t.Fatalf("disallowed action leaked: clean=%q act=%q", clean2, act2)
	}
}

func TestListRecentDownloads(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	files := []string{"old.pdf", "mid.jpg", "newest.docx", "desktop.ini", ".hidden"}
	for i, name := range files {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(time.Duration(i) * time.Minute)
		_ = os.Chtimes(p, ts, ts)
	}
	// Subdirectory must be skipped.
	_ = os.Mkdir(filepath.Join(dir, "subdir"), 0o755)

	got, err := listRecentDownloads(dir, 2)
	if err != nil {
		t.Fatalf("listRecentDownloads: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (%+v)", len(got), got)
	}
	if got[0].Name != "newest.docx" || got[1].Name != "mid.jpg" {
		t.Fatalf("unexpected order: %+v", got)
	}
}

func TestPCDiagAndSupportReport(t *testing.T) {
	s := collectPCDiag()
	formatted := s.Format()
	if !strings.Contains(formatted, "OS: Windows") {
		t.Fatalf("unexpected diag summary: %q", formatted)
	}
	if st := formatPrinterStatus(printerStatusOffline | printerStatusPaperOut); !strings.Contains(st, "offline") || !strings.Contains(st, "out of paper") {
		t.Fatalf("printer status = %q", st)
	}
	rep := buildSupportReport("Не печатает принтер", &s, "Проверьте кабель")
	if !strings.Contains(rep, "Не печатает принтер") || !strings.Contains(rep, "OS: Windows") || !strings.Contains(rep, "Проверьте кабель") {
		t.Fatalf("report missing sections: %q", rep)
	}
	if strings.Contains(rep, "sk-") {
		t.Fatal("report must never include keys")
	}
}
