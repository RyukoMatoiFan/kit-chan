package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestLoadUserProfileDefaultsAndEdgeCases(t *testing.T) {
	// Missing file -> neutral defaults.
	p := loadUserProfile(filepath.Join(t.TempDir(), "missing.json"))
	if p.AddressForm != "formal" || p.UserName != "" || p.HelperLabel != "" {
		t.Fatalf("unexpected defaults: %+v", p)
	}

	// Corrupt JSON -> neutral defaults without error.
	corrupt := filepath.Join(t.TempDir(), "profile.json")
	if err := os.WriteFile(corrupt, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	p = loadUserProfile(corrupt)
	if p.AddressForm != "formal" || p.UserName != "" {
		t.Fatalf("corrupt profile did not fall back: %+v", p)
	}

	// Valid profile with >500 rune notes and Russian informal address.
	longNotes := strings.Repeat("а", 650)
	valid := filepath.Join(t.TempDir(), "valid.json")
	raw := `{"user_name":"Alex","address_form":"ты","birthday":"05-14","user_notes":"` + longNotes + `","helper_label":"support","language":"ru"}`
	if err := os.WriteFile(valid, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	p = loadUserProfile(valid)
	if p.UserName != "Alex" || p.AddressForm != "informal" || p.Birthday != "05-14" || p.HelperLabel != "support" || p.Language != "ru" {
		t.Fatalf("parsed profile mismatch: %+v", p)
	}
	if len([]rune(p.UserNotes)) != maxProfileNotesRunes {
		t.Fatalf("notes rune len = %d, want %d", len([]rune(p.UserNotes)), maxProfileNotesRunes)
	}
}

func TestProfileGreetingAndPrompt(t *testing.T) {
	i18n.SetLanguage("en")
	p := userProfile{UserName: "Sam", AddressForm: "formal", Birthday: "03-15", UserNotes: "Prefers short steps."}

	bday := time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC)
	if got := p.greetingFor(bday); !strings.Contains(got, "Happy birthday, Sam") {
		t.Fatalf("birthday greeting = %q", got)
	}

	ny := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	if got := p.greetingFor(ny); !strings.Contains(got, "New Year") {
		t.Fatalf("new year greeting = %q", got)
	}

	plain := time.Date(2026, 6, 10, 10, 0, 0, 0, time.UTC)
	if got := p.greetingFor(plain); !strings.Contains(got, "Sam") {
		t.Fatalf("named greeting = %q", got)
	}

	sys := buildChatSystemPrompt(p, "Extra rule.")
	if !strings.Contains(sys, "Sam") || !strings.Contains(sys, "Prefers short steps.") || !strings.Contains(sys, "Extra rule.") {
		t.Fatalf("system prompt missing fields: %q", sys)
	}
	if !strings.Contains(strings.ToLower(sys), "scam") {
		t.Fatalf("system prompt missing scam protection block: %q", sys)
	}
	if strings.Contains(sys, "warmly") || !strings.Contains(sys, "Never guess or assume the user's gender") || !strings.Contains(sys, "without pet names or endearments") {
		t.Fatalf("system prompt missing gender-neutral / no-endearment guard: %q", sys)
	}

	i18n.SetLanguage("ru")
	sysRU := buildChatSystemPrompt(userProfile{AddressForm: "informal"}, "")
	if strings.Contains(sysRU, "warmly") || !strings.Contains(sysRU, "Never guess or assume the user's gender") || !strings.Contains(sysRU, "дорогой/дорогая") {
		t.Fatalf("RU system prompt missing gender-neutral / no-endearment guard: %q", sysRU)
	}
}

func TestTopicPrompt(t *testing.T) {
	now := time.Now()
	a := chatSession{ID: "a", Title: "project password=example", Instructions: "be brief password=example", Notebook: "prior password=example", Messages: []chatMessage{{Role: "user"}}, UpdatedAt: now.Add(-13 * time.Hour)}
	if buildTopicPromptOverlay(a, now) != "" || isTopicReturnAfterGap(a, now) {
		t.Fatal("plain chat")
	}
	a.IsTopic = true
	got := buildTopicPromptOverlay(a, now)
	for _, part := range []string{"project", "be brief", "prior", "13 hours"} {
		if !strings.Contains(got, part) {
			t.Fatal(part)
		}
	}
	if strings.Count(got, "[redacted]") != 3 || strings.Contains(got, "example") {
		t.Fatal("secret")
	}
	for _, h := range []int{-1, 11, 12, 13} {
		a.Dates = []time.Time{now.Add(-time.Duration(h) * time.Hour), {}}
		if isTopicReturnAfterGap(a, now) != (h > 12) {
			t.Fatal(h)
		}
	}
	c := sessionCache{system: "plain"}
	if c.topicContext(a, now) == "" || c.system != "" || strings.Contains(c.overlay, "13 hours") {
		t.Fatal("transient hint")
	}
	c.system = "cached"
	if c.topicContext(a, now) != "" || c.system != "cached" {
		t.Fatal("cache miss or repeated hint")
	}
	a.Notebook = "changed"
	if c.topicContext(a, now) != "" {
		t.Fatal("hint repeated on edit")
	}
	if c.system != "" || !strings.Contains(c.overlay, "changed") {
		t.Fatal("stale notebook")
	}
	a.Dates = nil
	a.UpdatedAt = time.Time{}
	if isTopicReturnAfterGap(a, now) {
		t.Fatal("zero date")
	}
	a.UpdatedAt = now.Add(-13 * time.Hour)
	a.Messages = nil
	if isTopicReturnAfterGap(a, now) {
		t.Fatal("empty topic")
	}
}
func TestSaveAndReloadUserProfile(t *testing.T) {
	t.Setenv("KITCHAN_DATA_DIR", t.TempDir())
	defer i18n.SetLanguage(i18n.Setting())
	i18n.SetLanguage("ru")
	path := filepath.Join(t.TempDir(), "nested", "profile.json")
	for in, want := range map[string]string{"": "", "05-14": "05-14", "14.05": "05-14", "8.11": "11-08", "14/05": "05-14", "14 мая": "05-14", "8 Ноября": "11-08", "May 14": "05-14", "14 May": "05-14", "29.02": "02-29"} {
		if got, ok := parseBirthdayInput(in); !ok || got != want {
			t.Errorf("%q => %q %v", in, got, ok)
		}
		p := userProfile{" Test ", " ты ", in, strings.Repeat("🐱", 501), " Help ", " RU "}
		mustOK(t, saveUserProfile(path, p))
		data, err := os.ReadFile(path)
		mustOK(t, err)
		if len(data) == 0 || data[0] != '{' || !utf8.Valid(data) {
			t.Fatal("not plain UTF-8")
		}
		expected := userProfile{"Test", "informal", want, strings.Repeat("🐱", 500), "Help", "ru"}
		if loadUserProfile(path) != expected {
			t.Fatal("round trip", in)
		}
		mustOK(t, os.WriteFile(path, append([]byte{0xef, 0xbb, 0xbf}, data...), 0600))
		if loadUserProfile(path) != expected {
			t.Fatal("BOM", in)
		}
	}
	before := loadUserProfile(path)
	for _, bad := range []string{"abc", "31.02", "31/04", "11-31", "05-1", "1 2", "May May", "May 14 2020", "00.10"} {
		if _, ok := parseBirthdayInput(bad); ok || saveUserProfile(path, userProfile{Birthday: bad}) == nil || loadUserProfile(path) != before {
			t.Fatal("accepted", bad)
		}
	}
	files, err := os.ReadDir(filepath.Dir(path))
	mustOK(t, err)
	if len(files) != 1 {
		t.Fatal("leftover temp file")
	}
	formal := buildChatSystemPrompt(userProfile{AddressForm: "formal"}, "")
	informal := buildChatSystemPrompt(before, "")
	if !strings.Contains(formal, "'Вы'") || strings.Contains(formal, "на «ты»") || strings.Contains(formal, "informally") || !strings.Contains(informal, "'ты'") || !strings.Contains(informal, "Test") {
		t.Fatal("Russian address form")
	}
}
