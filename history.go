package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const historyFileVersion = 3
const maxSavedHistory = 30

type chatSession struct {
	IsTopic           bool          `json:"is_topic,omitempty"`
	Pinned            bool          `json:"pinned,omitempty"`
	Icon              string        `json:"icon,omitempty"`
	Instructions      string        `json:"instructions,omitempty"`
	Notebook          string        `json:"notebook,omitempty"`
	NotebookMsgCount  int           `json:"notebook_msg_count,omitempty"`
	NotebookUpdatedAt time.Time     `json:"notebook_updated_at,omitempty"`
	EnabledPlugins    []string      `json:"enabled_plugins,omitempty"`
	Dates             []time.Time   `json:"dates,omitempty"`
	ID                string        `json:"id"`
	Title             string        `json:"title"`
	UpdatedAt         time.Time     `json:"updated_at"`
	Messages          []chatMessage `json:"messages"`
}

// Go 1.22 does not omit zero struct values with omitempty.
func (a chatSession) MarshalJSON() ([]byte, error) {
	type session chatSession
	var updated *time.Time
	if !a.NotebookUpdatedAt.IsZero() {
		updated = &a.NotebookUpdatedAt
	}
	return json.Marshal(struct {
		session
		Updated *time.Time `json:"notebook_updated_at,omitempty"`
	}{session(a), updated})
}

var historyLocks sync.Map

func (hs *historyStore) lock() func() {
	path, err := filepath.Abs(hs.path)
	if err != nil {
		path = filepath.Clean(hs.path)
	}
	v, _ := historyLocks.LoadOrStore(strings.ToLower(path), new(sync.Mutex))
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

type historyStore struct {
	path string
}

func defaultHistoryStore() *historyStore {
	return &historyStore{path: filepath.Join(appDataDir(), "history.json")}
}

type sessionFile struct {
	Version     int           `json:"version"`
	Active      string        `json:"active_id"`
	Sessions    []chatSession `json:"sessions"`
	Legacy      []chatMessage `json:"messages,omitempty"`
	LegacyDates []time.Time   `json:"dates,omitempty"`
}

func (d *sessionFile) active() *chatSession {
	return d.byID(d.Active)
}
func (d *sessionFile) byID(id string) *chatSession {
	if id == "" {
		return nil
	}
	for i := range d.Sessions {
		if d.Sessions[i].ID == id {
			return &d.Sessions[i]
		}
	}
	return nil
}
func (d *sessionFile) add() {
	now := time.Now()
	d.Active = strconv.FormatInt(now.UnixNano(), 36)
	for d.active() != nil {
		d.Active += "a"
	}
	d.Sessions = append(d.Sessions, chatSession{ID: d.Active, UpdatedAt: now})
}

func (hs *historyStore) read() (sessionFile, error) {
	defer hs.lock()()
	return hs.readLocked()
}

func (hs *historyStore) readLocked() (sessionFile, error) {
	var d sessionFile
	raw, err := os.ReadFile(hs.path)
	if os.IsNotExist(err) {
		d.Version = historyFileVersion
		return d, nil
	}
	if err != nil {
		return d, err
	}
	if err = json.Unmarshal(raw, &d); err != nil {
		return sessionFile{}, err
	}
	if d.Version > historyFileVersion {
		return sessionFile{}, os.ErrInvalid
	}
	if d.Version < 2 && len(d.Sessions) == 0 {
		d.add()
		d.active().Messages = d.Legacy
		d.active().Dates = d.LegacyDates
		if info, e := os.Stat(hs.path); e == nil {
			d.active().UpdatedAt = info.ModTime()
		}
	}
	if d.active() == nil {
		return sessionFile{}, os.ErrInvalid
	}
	// Treat legacy or imported files as display history only.
	for i := range d.Sessions {
		clearReasoning(d.Sessions[i].Messages)
	}
	if d.Version < historyFileVersion {
		for i, a := range d.Sessions {
			d.Sessions[i] = chatSession{ID: a.ID, Title: a.Title, UpdatedAt: a.UpdatedAt, Messages: a.Messages, Dates: a.Dates}
		}
		d.Version = historyFileVersion
		err = hs.writeLocked(&d)
	}
	return d, err
}

func (hs *historyStore) current() chatSession {
	if hs != nil && hs.path != "" {
		d, _ := hs.read()
		if a := d.active(); a != nil {
			return *a
		}
	}
	return chatSession{}
}
func (hs *historyStore) load() []chatMessage {
	msgs := hs.current().Messages
	return msgs[max(0, len(msgs)-maxSavedHistory):]
}
func (hs *historyStore) listSessions() []chatSession {
	if hs == nil || hs.path == "" {
		return nil
	}
	d, _ := hs.read()
	sort.SliceStable(d.Sessions, func(i, j int) bool { return d.Sessions[i].UpdatedAt.After(d.Sessions[j].UpdatedAt) })
	return d.Sessions
}
func (hs *historyStore) switchSession(id string) []chatMessage {
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return nil
	}
	d.Active = id
	if d.active() == nil || hs.writeLocked(&d) != nil {
		return nil
	}
	return d.active().Messages
}
func (hs *historyStore) startNewSession() string {
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return ""
	}
	if a := d.active(); a != nil && !a.IsTopic && len(a.Messages) == 0 {
		return a.ID
	}
	d.add()
	if hs.writeLocked(&d) != nil {
		return ""
	}
	return d.Active
}
func (hs *historyStore) forkSession(prefix []chatMessage, dates []time.Time) (string, error) {
	if hs == nil || hs.path == "" {
		return "", nil
	}
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return "", err
	}
	if len(prefix) == 0 {
		if a := d.active(); a != nil && !a.IsTopic && len(a.Messages) == 0 {
			return a.ID, nil
		}
		d.add()
		if err := hs.writeLocked(&d); err != nil {
			return "", err
		}
		return d.Active, nil
	}
	d.add()
	a := d.active()
	a.Messages = slices.Clone(prefix)
	if len(dates) > 0 {
		a.Dates = slices.Clone(dates[:min(len(dates), len(prefix))])
	}
	a.UpdatedAt = time.Now()
	if err := hs.writeLocked(&d); err != nil {
		return "", err
	}
	return d.Active, nil
}
func (hs *historyStore) save(msgs []chatMessage) error {
	if hs == nil || hs.path == "" {
		return nil
	}
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return err
	}
	if d.active() == nil {
		d.add()
	}
	a := d.active()
	// A caller can keep extending the same loaded window across saves.
	if n := archiveOverlap(a.Messages, msgs); n > 0 {
		if n == len(msgs) {
			return nil
		}
		a.Messages = append(a.Messages, msgs[n:]...)
	} else {
		// Keep dates only for the unchanged prefix of an explicit replacement.
		i := 0
		for i < min(len(a.Messages), len(msgs)) && sameHistoryMessage(a.Messages[i], msgs[i]) {
			i++
		}
		a.Dates = a.Dates[:min(i, len(a.Dates))]
		a.Messages = msgs
	}
	a.UpdatedAt = time.Now()
	return hs.writeLocked(&d)
}

func sameHistoryMessage(a, b chatMessage) bool {
	return a.Role == b.Role && (a.Content == b.Content || RedactOutgoingText(a.Content) == RedactOutgoingText(b.Content))
}

func archiveOverlap(saved, incoming []chatMessage) int {
	if len(saved) <= maxSavedHistory || len(incoming) < maxSavedHistory {
		return 0
	}
	// Prefer a complete transcript, then the exact load window. Repeated
	// messages can otherwise make new replies look like a longer overlap.
	if len(incoming) >= len(saved) && slices.EqualFunc(saved, incoming[:len(saved)], sameHistoryMessage) {
		return len(saved)
	}
	if slices.EqualFunc(saved[len(saved)-maxSavedHistory:], incoming[:maxSavedHistory], sameHistoryMessage) {
		return maxSavedHistory
	}
	for n := min(len(saved)-1, len(incoming)); n > maxSavedHistory; n-- {
		if slices.EqualFunc(saved[len(saved)-n:], incoming[:n], sameHistoryMessage) {
			return n
		}
	}
	return 0
}

func (hs *historyStore) appendSessionMessage(sessionID string, msg chatMessage) error {
	if hs == nil || hs.path == "" {
		return os.ErrNotExist
	}
	defer hs.lock()()
	d, err := hs.readLocked()
	if err != nil {
		return err
	}
	a := d.byID(sessionID)
	if a == nil {
		return os.ErrNotExist
	}
	a.Messages = append(a.Messages, msg)
	a.UpdatedAt = time.Now()
	return hs.writeLocked(&d)
}

func (hs *historyStore) writeLocked(d *sessionFile) error {
	d.LegacyDates = nil
	d.Legacy = nil
	for i := range d.Sessions {
		a := &d.Sessions[i]
		a.sanitizeTopicMeta()
		var clean []chatMessage
		var dates []time.Time
		for j, m := range a.Messages {
			if (m.Role != "user" && m.Role != "assistant") || m.Content == "" {
				continue
			}
			body := RedactOutgoingText(m.Content)
			clean = append(clean, chatMessage{Role: m.Role, Content: body})
			at := a.UpdatedAt
			if j < len(a.Dates) {
				at = a.Dates[j]
			}
			dates = append(dates, at)
			if a.Title == "" && m.Role == "user" {
				title, _, _ := strings.Cut(body, "\n")
				r := []rune(title)
				a.Title = string(r[:min(len(r), maxTopicTitleRunes)])
			}
		}
		a.Messages, a.Dates = clean, dates
	}
	if err := os.MkdirAll(filepath.Dir(hs.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(hs.path), filepath.Base(hs.path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), hs.path)
}

func (hs *historyStore) clear() error {
	if hs == nil || hs.path == "" {
		return nil
	}
	defer hs.lock()()
	err := os.Remove(hs.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Only evict whole turns. Soft budgets are applied after idle expiry or
// when the hard byte budget is reached, never on a warm continuation.
type sessionCache struct {
	topicID, overlay string
	returnAt         time.Time
	lastAPIAt        time.Time
	cacheTTL         time.Duration
	hardLimit        int
	system           string
}

func (c *sessionCache) selectHistory(h []chatMessage, now time.Time) []chatMessage {
	ttl, limit := c.cacheTTL, c.hardLimit
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if limit <= 0 {
		limit = 2 * maxHistoryChars
	}
	budget := min(maxHistoryChars, limit-1)
	if !c.lastAPIAt.IsZero() && now.Sub(c.lastAPIAt) <= ttl {
		for _, m := range h {
			limit -= len(m.Content) + len(m.ReasoningContent)
			for _, call := range m.ToolCalls {
				limit -= len(call.Function.Arguments)
			}
		}
		if limit > 0 {
			return h
		}
	}
	return trimTurns(h, budget)
}

func requestHistory(history []chatMessage) []chatMessage {
	return trimTurns(history, maxHistoryChars)
}

func trimTurns(history []chatMessage, budget int) []chatMessage {
	// Keep the newest request intact even when it alone exceeds the budget.
	start, total := len(history), 0
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		total += len(m.Content) + len(m.ReasoningContent)
		for _, call := range m.ToolCalls {
			total += len(call.Function.Arguments)
		}
		if m.Role != "user" {
			continue
		}
		if start < len(history) && (len(history)-i > maxHistoryMessages || total > budget) {
			break
		}
		start = i
	}
	return history[start:]
}
