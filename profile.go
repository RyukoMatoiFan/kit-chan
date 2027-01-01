package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxProfileNotesRunes = 500

// userProfile holds optional local personalization loaded from
// %LocalAppData%\Kit-chan\profile.json. Absent or invalid files always fall
// back to neutral, universal defaults.
type userProfile struct {
	UserName    string `json:"user_name"`
	AddressForm string `json:"address_form"` // "formal"/"вы" (default) or "informal"/"ты"
	Birthday    string `json:"birthday"`     // optional "MM-DD"
	UserNotes   string `json:"user_notes"`   // optional, capped at 500 runes
	HelperLabel string `json:"helper_label"` // optional contact label in error hints
	Language    string `json:"language"`     // optional "auto" or locale code
}

func defaultProfilePath() string {
	return filepath.Join(appDataDir(), "profile.json")
}

func loadUserProfile(path string) userProfile {
	p := userProfile{AddressForm: "formal"}
	if path == "" {
		return p
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return p
	}
	var parsed userProfile
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return p
	}
	p.UserName = strings.TrimSpace(parsed.UserName)
	p.AddressForm = normalizeAddressForm(parsed.AddressForm)
	p.Birthday = normalizeBirthday(parsed.Birthday)
	p.UserNotes = trimRunes(strings.TrimSpace(parsed.UserNotes), maxProfileNotesRunes)
	p.HelperLabel = strings.TrimSpace(parsed.HelperLabel)
	p.Language = strings.TrimSpace(parsed.Language)
	return p
}

func normalizeAddressForm(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "informal", "ты", "ty":
		return "informal"
	default:
		return "formal"
	}
}

func normalizeBirthday(v string) string {
	v = strings.TrimSpace(v)
	if len(v) != 5 || v[2] != '-' {
		return ""
	}
	if _, err := time.Parse("01-02", v); err != nil {
		return ""
	}
	return v
}

func trimRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func (p userProfile) helperOrDefault() string {
	if p.HelperLabel != "" {
		return p.HelperLabel
	}
	return T("err.default_helper")
}

func (p userProfile) isBirthday(now time.Time) bool {
	return p.Birthday != "" && now.Format("01-02") == p.Birthday
}

func isNewYearWindow(now time.Time) bool {
	m, d := now.Month(), now.Day()
	return (m == time.December && d >= 20) || (m == time.January && d <= 10)
}

func isWomensDay(now time.Time) bool {
	return now.Month() == time.March && now.Day() == 8
}

func (p userProfile) greetingFor(now time.Time) string {
	if p.isBirthday(now) {
		if p.UserName != "" {
			return T("chat.greeting_birthday_named", p.UserName)
		}
		return T("chat.greeting_birthday")
	}
	if isNewYearWindow(now) {
		return T("chat.greeting_newyear")
	}
	if p.UserName != "" {
		return T("chat.greeting_named", p.UserName)
	}
	return T("chat.greeting")
}

func buildChatSystemPrompt(p userProfile, extraMode string) string {
	var b strings.Builder
	b.WriteString(T("prompt.chat_system"))
	if i18n.Language() == "ru" || p.AddressForm == "informal" {
		b.WriteString("\nAddress the user informally and friendly (e.g. 'ты' in Russian), without pet names or endearments (e.g. no 'дорогой/дорогая', 'милый/милая').")
	} else {
		b.WriteString("\nAddress the user politely and respectfully (e.g. 'вы' in Russian), without pet names or endearments.")
	}
	b.WriteString("\nNever guess or assume the user's gender: unless clearly stated by the user or profile, use gender-neutral phrasing.")
	if p.UserName != "" {
		b.WriteString("\nUser's name: ")
		b.WriteString(p.UserName)
		b.WriteByte('.')
	}
	if p.UserNotes != "" {
		b.WriteString("\nHelpful context about the user: ")
		b.WriteString(p.UserNotes)
	}
	if strings.TrimSpace(extraMode) != "" {
		b.WriteByte('\n')
		b.WriteString(strings.TrimSpace(extraMode))
	}
	return b.String()
}
