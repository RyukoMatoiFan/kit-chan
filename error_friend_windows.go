package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	errCodeKey401  = "K-KEY-401"
	errCodeKey402  = "K-KEY-402"
	errCodeAPI429  = "K-API-429"
	errCodeAPI500  = "K-API-500"
	errCodeNet01   = "K-NET-01"
	errCodeUpd01   = "K-UPD-01"
	errCodeStore01 = "K-STORE-01"
	errCodeUIA01   = "K-UIA-01"
	errCodeSys01   = "K-SYS-01"
	errCodeCrash01 = "K-CRASH-01"
	friendTime     = "2006-01-02 15:04"
	mbYesNo        = 4
	idYes          = 6
)

var friendComponents = map[string]string{
	errCodeKey401: "key", errCodeKey402: "key", errCodeAPI429: "api", errCodeAPI500: "api",
	errCodeNet01: "network", errCodeUpd01: "updater", errCodeStore01: "store",
	errCodeUIA01: "uia", errCodeSys01: "windows", errCodeCrash01: "crash",
}

var (
	errUpdateFailed   = errors.New("update failed")
	errRecoveredPanic = errors.New("recovered panic")
)

type inputError string

func (e inputError) Error() string { return string(e) }

func classifyFriendError(err error) (code string, sad bool) {
	if err == nil {
		return "", false
	}
	var locked lockedFileError
	var input inputError
	if errors.As(err, &input) || errors.As(err, &locked) {
		return "", false
	}
	for _, expected := range []error{
		context.Canceled, errDangerousControl, errRemote, errPrivacyBlocked,
		errPolicyDenied, errSyncRootBlocked, errHardLinkBlocked, errReparseBlocked, errCrossVolume,
		errWindowGone, errNoTargetWindow, errHighlightUnverified, errUIPI,
		errChanged, errBatchLimit, errToolArgs, errEpochStale, errUndoConflict, os.ErrExist,
	} {
		if errors.Is(err, expected) {
			return "", false
		}
	}
	var ae *apiError
	if errors.As(err, &ae) {
		switch {
		case ae.Kind == errKindCancelled:
			return "", false
		case ae.Kind == errKindInvalidKey || ae.Status == 401:
			return errCodeKey401, true
		case ae.Kind == errKindNoBalance || ae.Status == 402:
			return errCodeKey402, true
		case ae.Kind == errKindRateLimit || ae.Status == 429:
			return errCodeAPI429, true
		case ae.Status >= 500:
			return errCodeAPI500, true
		case ae.IsNetworkRelated():
			return errCodeNet01, true
		default:
			return errCodeAPI500, true
		}
	}
	switch {
	case errors.Is(err, errNoKey):
		return errCodeKey401, true
	case errors.Is(err, errNoUndoStore), errors.Is(err, errStoreReadOnly), errors.Is(err, errManifestTampered):
		return errCodeStore01, true
	case errors.Is(err, errUIAUnavailable):
		return errCodeUIA01, true
	case errors.Is(err, errUpdateFailed):
		return errCodeUpd01, true
	case errors.Is(err, errRecoveredPanic):
		return errCodeCrash01, true
	case errors.Is(err, context.DeadlineExceeded):
		return errCodeNet01, true
	}
	return errCodeSys01, true
}

type friendNoteInfo struct {
	code, component string
	now             time.Time
	store           *settingsStore
}

// Never interpolate an error, a panic value, a user profile or a custom locale into an export.
var friendLocales = func() map[string]map[string]string {
	out := map[string]map[string]string{}
	for lang := range builtinLangNames {
		m := loadEmbeddedLocale(lang)
		out[lang] = map[string]string{"title": m["sad.note_title"], "filename": m["sad.note_filename"]}
	}
	return out
}()

func friendLocale() map[string]string {
	if m := friendLocales[i18n.Language()]; m != nil {
		return m
	}
	return friendLocales["en"]
}

func buildFriendNote(info friendNoteInfo) string {
	if info.now.IsZero() {
		info.now = time.Now()
	}
	if friendComponents[info.code] == "" {
		info.code = errCodeSys01
	}
	component := friendComponents[info.code]
	if safeComponent(info.component) {
		component = info.component
	}
	lines := []string{friendLocale()["title"], info.code, "Kit-chan " + appVersion, info.now.Format(friendTime), component, runtime.GOOS + "/" + runtime.GOARCH}
	if info.store != nil {
		if events := info.store.recentEvents(); events != "" {
			lines = append(lines, events)
		}
	}
	return sanitizeFriendNote(strings.Join(lines, "\n"))
}
func safeComponent(s string) bool {
	switch s {
	case "api", "key", "network", "updater", "store", "uia", "windows", "crash", "coach", "local", "autostart", "main":
		return true
	}
	return false
}

var friendPath = regexp.MustCompile("(?i)[a-z]:[\\\\/]users[\\\\/][^\r\n]*")
var friendVersion = regexp.MustCompile("^v?[0-9]+[.][0-9]+[.][0-9]+([+-][A-Za-z0-9.-]+)?$")

// Revalidate the closed vocabulary even on clipboard/file export. Protect only
// a round-tripped timestamp from the phone-number filter in redactReport.
func sanitizeFriendNote(text string) string {
	var lines []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if t, err := time.Parse(friendTime, line); err == nil && t.Format(friendTime) == line {
			line = strings.ReplaceAll(line, "-", "|")
			lines = append(lines, strings.ReplaceAll(redactReport(line), "|", "-"))
			continue
		}
		line = redactReport(friendPath.ReplaceAllString(line, "[path]"))
		if line == "" {
			continue
		}
		ok := safeComponent(line) || line == runtime.GOOS+"/"+runtime.GOARCH || line == "Kit-chan "+appVersion && friendVersion.MatchString(appVersion)
		for _, m := range friendLocales {
			if line == m["title"] {
				ok = true
				break
			}
		}
		if !ok {
			events := strings.Split(line, ", ")
			ok = len(events) <= 8
			for _, e := range events {
				if !validEvent(e) {
					ok = false
					break
				}
			}
		}
		if ok {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func saveFriendNote(desktop, fallbackDir, text string, now time.Time) (string, error) {
	name := fmt.Sprintf(friendLocale()["filename"], now.Format("2006-01-02"))
	data := crlf(sanitizeFriendNote(text))
	var last error = os.ErrNotExist
	for _, dir := range []string{desktop, fallbackDir} {
		if dir == "" {
			continue
		}
		for n := 1; n <= 100; n++ {
			file := name
			if n > 1 {
				file = fmt.Sprintf("%s-%d.txt", strings.TrimSuffix(name, ".txt"), n)
			}
			path := filepath.Join(dir, file)
			f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				last = err
				if os.IsExist(err) {
					continue
				}
				break
			}
			_, err = f.WriteString(data)
			if err = errors.Join(err, f.Close()); err == nil {
				return path, nil
			}
			last = err
			break
		}
	}
	return "", last
}

func friendDocuments() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Documents")
}

func recoverPanic(store *settingsStore, component string, onRecovered func(code, note string)) {
	if recover() == nil {
		return
	}
	store.event(errCodeCrash01)
	if onRecovered != nil {
		onRecovered(errCodeCrash01, buildFriendNote(friendNoteInfo{code: errCodeCrash01, component: component, store: store}))
	}
}

func crashDialog(code, note, desktop, documents string, ask func(uintptr, string, string, uint32) uintptr, copyNote func(string) bool) {
	if ask(0, T("sad.message", code)+"\n"+T("sad.ask_save"), T("app.name"), mbYesNo|mbIconWarning) != idYes {
		return
	}
	_, err := saveFriendNote(desktop, documents, note, time.Now())
	copied := copyNote(sanitizeFriendNote(note))
	if err != nil {
		ask(0, T("sad.save_failed"), T("app.name"), mbOK|mbIconWarning)
	}
	if !copied {
		ask(0, T("sad.copy_failed"), T("app.name"), mbOK|mbIconWarning)
	}
}

func (c *chatWindow) friendStore() *settingsStore {
	if c.mascot != nil {
		return c.mascot.settings
	}
	return nil
}

func (c *chatWindow) showSadError(code, hint, component string) {
	st := c.friendStore()
	st.event(code)
	c.showFriendNote(code, hint, buildFriendNote(friendNoteInfo{code: code, component: component, store: st}))
}

func (c *chatWindow) showFriendNote(code, hint, note string) {
	c.clearChoices()
	if c.onAnimEvent != nil {
		c.onAnimEvent("sad")
	}
	msg := T("sad.message", code)
	if hint != "" {
		msg += "\n" + hint
	}
	c.appendError(msg)
	i := len(c.entries) - 1
	c.entries[i].choices = []replyChoice{
		c.issueLocal(localAction{kind: "friend_copy", label: T("sad.copy_note"), text: note}),
		c.issueLocal(localAction{kind: "friend_save", label: T("sad.save_note"), text: note}),
	}
	c.transcript.update(i)
	c.fitWindow()
}

func (c *chatWindow) clearSad() {
	if c.onAnimEvent != nil {
		c.onAnimEvent("clear_sad")
	}
}

func (c *chatWindow) friendAction(a localAction) {
	if a.kind == "friend_copy" {
		if copyTextToClipboard(c.hwnd, sanitizeFriendNote(a.text)) {
			c.appendMeta(T("sad.note_copied"))
		} else {
			c.appendMeta(T("sad.copy_failed"))
		}
		return
	}
	path, err := saveFriendNote(desktopDir(), friendDocuments(), a.text, time.Now())
	if err != nil {
		c.appendMeta(T("sad.save_failed"))
		return
	}
	c.appendMeta(T("sad.note_saved", displayLiteral(path)))
}

func (c *chatWindow) captureFailure(err error) {
	if _, sad := classifyFriendError(err); sad {
		c.showSadError(errCodeUIA01, T("sad.capture_failed"), "uia")
	} else if errors.Is(err, errPrivacyBlocked) {
		c.appendError(T(privacyReasonKey(err)))
	} else if msg := humanError(err); msg != "" {
		c.appendError(msg)
	} else {
		c.appendError(T("sad.capture_failed"))
	}
}
