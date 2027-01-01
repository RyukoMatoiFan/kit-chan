package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

//go:embed locales/*.json
var embeddedLocales embed.FS

type langInfo struct {
	Code string
	Name string
}

var builtinLangNames = map[string]string{
	"en": "English",
	"ru": "Русский",
	"zh": "简体中文",
	"ja": "日本語",
	"es": "Español",
	"de": "Deutsch",
	"fr": "Français",
	"pt": "Português",
	"ko": "한국어",
}

type i18nStore struct {
	mu        sync.RWMutex
	lang      string
	setting   string // "auto" or explicit language code
	fallback  map[string]string
	active    map[string]string
	customDir string
}

var i18n = newI18nStore("")

func appDataDir() string {
	if p := os.Getenv("KITCHAN_DATA_DIR"); p != "" {
		return p
	}
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		dir = os.Getenv("LOCALAPPDATA")
	}
	if dir == "" {
		if home, herr := os.UserHomeDir(); herr == nil && home != "" {
			dir = home
		}
	}
	if dir == "" {
		return "Kit-chan"
	}
	return filepath.Join(dir, "Kit-chan")
}

func newI18nStore(customDir string) *i18nStore {
	s := &i18nStore{
		lang:      "en",
		setting:   "en",
		fallback:  loadEmbeddedLocale("en"),
		customDir: customDir,
	}
	s.active = cloneMap(s.fallback)
	return s
}

func cloneMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func loadEmbeddedLocale(code string) map[string]string {
	raw, err := embeddedLocales.ReadFile("locales/" + code + ".json")
	if err != nil {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func loadExternalLocale(dir, code string) map[string]string {
	if dir == "" || !isValidLangCode(code) {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dir, code+".json"))
	if err != nil {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func isValidLangCode(code string) bool {
	if len(code) < 2 || len(code) > 16 {
		return false
	}
	for _, r := range code {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func normalizeLangCode(code string) string {
	c := strings.ToLower(strings.TrimSpace(code))
	c = strings.ReplaceAll(c, "_", "-")
	if c == "" || c == "auto" {
		return "auto"
	}
	if idx := strings.IndexByte(c, '-'); idx > 0 {
		// Check if exact code exists; if not, keep base language if supported.
		if loadEmbeddedLocale(c) != nil {
			return c
		}
		base := c[:idx]
		if isValidLangCode(base) {
			return base
		}
	}
	return c
}

// langFromWinLangID maps a Windows LANGID (from GetUserDefaultUILanguage)
// to one of our built-in language codes, falling back to "en".
func langFromWinLangID(langID uint16) string {
	primary := langID & 0x03FF
	switch primary {
	case 0x09:
		return "en"
	case 0x19:
		return "ru"
	case 0x04:
		return "zh"
	case 0x11:
		return "ja"
	case 0x0A:
		return "es"
	case 0x07:
		return "de"
	case 0x0C:
		return "fr"
	case 0x16:
		return "pt"
	case 0x12:
		return "ko"
	default:
		return "en"
	}
}

func (s *i18nStore) SetCustomDir(dir string) {
	s.mu.Lock()
	s.customDir = dir
	setting := s.setting
	s.mu.Unlock()
	s.SetLanguage(setting)
}

// SetLanguage applies "auto" or an explicit locale code. Returns the resolved code.
func (s *i18nStore) SetLanguage(code string) string {
	norm := normalizeLangCode(code)
	resolved := norm
	if norm == "auto" {
		resolved = detectSystemLanguage()
	}
	if !isValidLangCode(resolved) {
		resolved = "en"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.setting = norm

	merged := cloneMap(s.fallback)
	if emb := loadEmbeddedLocale(resolved); emb != nil {
		for k, v := range emb {
			if v != "" {
				merged[k] = v
			}
		}
	}
	extDir := s.customDir
	if extDir == "" {
		extDir = filepath.Join(appDataDir(), "locales")
	}
	ext := loadExternalLocale(extDir, resolved)
	if ext != nil {
		for k, v := range ext {
			if v != "" {
				merged[k] = v
			}
		}
	}
	if resolved != "en" && loadEmbeddedLocale(resolved) == nil && ext == nil {
		resolved = "en"
	}
	s.lang = resolved
	s.active = merged
	return resolved
}

func (s *i18nStore) Language() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lang
}

func (s *i18nStore) Setting() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.setting
}

func (s *i18nStore) T(key string, args ...any) string {
	s.mu.RLock()
	tmpl, ok := s.active[key]
	if !ok || tmpl == "" {
		tmpl, ok = s.fallback[key]
	}
	s.mu.RUnlock()
	if !ok || tmpl == "" {
		tmpl = key
	}
	if len(args) == 0 {
		return tmpl
	}
	return fmt.Sprintf(tmpl, args...)
}

func (s *i18nStore) AvailableLanguages() []langInfo {
	seen := map[string]string{}
	entries, err := fs.ReadDir(embeddedLocales, "locales")
	if err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			code := strings.TrimSuffix(e.Name(), ".json")
			if !isValidLangCode(code) {
				continue
			}
			name := builtinLangNames[code]
			if m := loadEmbeddedLocale(code); m != nil && m["meta.language_name"] != "" {
				name = m["meta.language_name"]
			}
			if name == "" {
				name = strings.ToUpper(code)
			}
			seen[code] = name
		}
	}
	s.mu.RLock()
	extDir := s.customDir
	s.mu.RUnlock()
	if extDir == "" {
		extDir = filepath.Join(appDataDir(), "locales")
	}
	if extEntries, err := os.ReadDir(extDir); err == nil {
		for _, e := range extEntries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			code := strings.TrimSuffix(e.Name(), ".json")
			if !isValidLangCode(code) {
				continue
			}
			m := loadExternalLocale(extDir, code)
			if m == nil {
				continue
			}
			name := m["meta.language_name"]
			if name == "" {
				if existing, ok := seen[code]; ok {
					name = existing
				} else {
					name = strings.ToUpper(code)
				}
			}
			seen[code] = name
		}
	}

	order := []string{"en", "ru", "zh", "ja", "es", "de", "fr", "pt", "ko"}
	var out []langInfo
	added := map[string]bool{}
	for _, c := range order {
		if name, ok := seen[c]; ok {
			out = append(out, langInfo{Code: c, Name: name})
			added[c] = true
		}
	}
	var extra []string
	for c := range seen {
		if !added[c] {
			extra = append(extra, c)
		}
	}
	sort.Strings(extra)
	for _, c := range extra {
		out = append(out, langInfo{Code: c, Name: seen[c]})
	}
	return out
}

func T(key string, args ...any) string {
	return i18n.T(key, args...)
}

func (m agentModes) labels() (string, string, string) {
	web, pc := "mode.web", "mode.pc"
	if m.web == "off" {
		web = "mode.web_off"
	}
	if m.pcDisabled {
		pc = "mode.chat"
	}
	return T("mode." + m.thinkingMode()), T(web), T(pc)
}
