package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &parsed); err != nil {
		return p
	}
	return normalizeProfile(parsed)
}

func normalizeProfile(p userProfile) userProfile {
	p.UserName = strings.TrimSpace(p.UserName)
	p.AddressForm = normalizeAddressForm(p.AddressForm)
	p.Birthday, _ = parseBirthdayInput(p.Birthday)
	p.UserNotes = strings.TrimSpace(trimRunes(strings.TrimSpace(p.UserNotes), maxProfileNotesRunes))
	p.HelperLabel = strings.TrimSpace(p.HelperLabel)
	p.Language = strings.TrimSpace(p.Language)
	if p.Language != "" {
		p.Language = normalizeLangCode(p.Language)
	}
	return p
}

func saveUserProfile(path string, p userProfile) error {
	if _, ok := parseBirthdayInput(p.Birthday); !ok {
		return fmt.Errorf("invalid birthday")
	}
	data, err := json.MarshalIndent(normalizeProfile(p), "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".profile-*.tmp") // 0600, same volume as destination
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func parseBirthdayInput(raw string) (string, bool) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if v == "" {
		return "", true
	}
	if strings.Contains(v, "-") {
		d := normalizeBirthday(v)
		return d, d != ""
	}
	number := func(s string) int {
		if len(s) < 1 || len(s) > 2 || strings.Trim(s, "0123456789") != "" {
			return 0
		}
		n, _ := strconv.Atoi(s)
		return n
	}
	var day, month int
	if a, b, ok := strings.Cut(v, "."); ok {
		day, month = number(a), number(b)
	} else if a, b, ok := strings.Cut(v, "/"); ok {
		day, month = number(a), number(b)
	} else if fields := strings.Fields(v); len(fields) == 2 {
		a, b := fields[0], fields[1]
		if number(a) == 0 {
			a, b = b, a
		}
		day = number(a)
		for i, names := range []string{
			"января январь january", "февраля февраль february", "марта март march",
			"апреля апрель april", "мая май may", "июня июнь june",
			"июля июль july", "августа август august", "сентября сентябрь september",
			"октября октябрь october", "ноября ноябрь november", "декабря декабрь december",
		} {
			for _, name := range strings.Fields(names) {
				if name == b {
					month = i + 1
				}
			}
		}
	}
	d := normalizeBirthday(fmt.Sprintf("%02d-%02d", month, day))
	return d, d != ""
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
	if p.AddressForm == "informal" {
		b.WriteString("\nAddress the user informally and friendly (e.g. 'ты' in Russian), without pet names or endearments (e.g. no 'дорогой/дорогая', 'милый/милая').")
	} else {
		b.WriteString("\nAddress the user politely and respectfully (e.g. 'Вы' in Russian), without pet names or endearments.")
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
