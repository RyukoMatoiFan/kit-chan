package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var reportSecret = regexp.MustCompile("(?i)(?:парол[ья]|ключ|код из смс|password|passphrase|api[ _-]?key|token|secret|pin|токен)[ \t:=№-]+[^\r\n]*")

func redactReport(text string) string {
	text = RedactOutgoingText(text)
	text = reportSecret.ReplaceAllString(text, "[redacted]")
	return contactPattern.ReplaceAllString(text, "[redacted]")
}
func familySummary(problem string, tried []string, d pcDiagSummary) string {
	if strings.TrimSpace(problem) == "" {
		problem = T("start.help")
	}
	problem = redactReport(problem)
	if r := []rune(problem); len(r) > 500 {
		problem = string(r[:500]) + "…"
	}
	lines := []string{T("family.intro"), problem}
	if len(tried) > 0 {
		lines = append(lines, T("family.tried")+" "+strings.Join(tried[max(0, len(tried)-6):], " · "))
	}
	net := T("pc.offline")
	if d.NetworkUp {
		net = T("pc.connected")
	}
	printer := strings.TrimSpace(d.PrinterName + " " + d.PrinterStatus)
	if printer == "" {
		printer = "—"
	}
	lines = append(lines, d.OSLabel, fmt.Sprintf("%s %dh %dm", T("pc.uptime"), int(d.Uptime.Hours()), int(d.Uptime.Minutes())%60),
		fmt.Sprintf("%s %.1f / %.1f GB", T("pc.free"), d.DiskFreeGB, d.DiskTotalGB),
		fmt.Sprintf("%s %d%%", T("pc.memory"), d.MemoryLoadPct), net, T("pc.printer")+" "+printer)
	return redactReport(strings.Join(lines, "\n"))
}
func saveFamilyReport(p policyOptions, text string, now time.Time) (string, error) {
	p = p.resolved()
	for _, alias := range []string{"Desktop", "Documents"} {
		dir := resolveUserPath(p, alias)
		pin, err := p.pinUser(dir, opRead, false)
		if err != nil {
			continue
		}
		defer pin.close()
		if isInsideSyncRoot(p, dir, pin.attrs) {
			continue
		}
		for i := 1; i <= 100; i++ {
			path := filepath.Join(dir, fmt.Sprintf("Kit-chan-%s-%d.txt", now.Format("20060102-150405"), i))
			if !p.allowed(path) || !validLocalPath(path) {
				break
			}
			f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if os.IsExist(err) {
				continue
			}
			if err != nil {
				break
			}
			_, err = f.WriteString(crlf(redactReport(text)))
			closeErr := f.Close()
			if err != nil {
				return "", err
			}
			return path, closeErr
		}
	}
	return "", errPolicyDenied
}
func (c *chatWindow) familyReport(problem string) {
	c.localSeq++
	if problem == "" {
		problem = c.localProblem
	}
	if user := c.lastUserQuestion(); user != "" && user != problem {
		problem = strings.TrimSpace(problem + "\n" + user)
	}
	tried := append([]string{}, c.attempted...)
	if c.activeTurn != nil {
		tried = append(tried, turnDescription(c.activeTurn))
	}
	c.backgroundLocal("status.think", func() func() {
		report := familySummary(problem, tried, collectPCDiag())
		return func() { c.localReply(report, reportButtons(report)) }
	})
}
func reportButtons(report string) []localAction {
	return []localAction{{label: T("family.copy"), text: report, kind: "copy"}, {label: T("family.save"), text: report, kind: "save"}, {label: T("family.snapshot"), text: report, kind: "snapshot"}}
}
func (c *chatWindow) reportAction(a localAction) error {
	// Keep the remaining options available with newly issued IDs.
	defer func() {
		i := c.latestKit()
		if i < 0 {
			return
		}
		for _, act := range reportButtons(a.text) {
			c.entries[i].choices = append(c.entries[i].choices, c.issueLocal(act))
		}
		c.transcript.update(i)
	}()
	switch a.kind {
	case "copy":
		if !copyTextToClipboard(c.hwnd, redactReport(a.text)) {
			return errToolArgs
		}
		c.appendMeta(T("pchelp.report_copied"))
	case "save":
		path, err := saveFamilyReport(c.localPolicy(), a.text, time.Now())
		if err != nil {
			return err
		}
		c.appendMeta(displayLiteral(path))
	case "snapshot":
		h := coachTargetHWND()
		snap, err := screenWorkers.SnapshotForScreen(context.Background(), h)
		if err != nil {
			return err
		}
		b, err := captureSafeWindowScreen(h, snap, false)
		if err != nil {
			return err
		}
		img, err := jpeg.Decode(bytes.NewReader(b))
		if err != nil {
			return err
		}
		// Capture returns a scaled monitor. Restrict the preview to the target.
		mr := targetMonitorRect(h)
		if mr.w() <= 0 || mr.h() <= 0 || guardSnapshot(snap, mr) != nil {
			return errUIAUnavailable
		}
		wr := snap.WindowRect
		x := func(v int32) int { return int(v-mr.Left) * img.Bounds().Dx() / int(mr.w()) }
		y := func(v int32) int { return int(v-mr.Top) * img.Bounds().Dy() / int(mr.h()) }
		area := image.Rect(x(wr.Left), y(wr.Top), x(wr.Right), y(wr.Bottom)).Intersect(img.Bounds())
		sub, ok := img.(interface {
			SubImage(image.Rectangle) image.Image
		})
		if !ok || area.Empty() {
			return errUIAUnavailable
		}
		return c.preview([]*dib{decodePremultipliedRawDIB(sub.SubImage(area))})
	}
	return nil
}
