package main

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

var expectedBuiltinLocales = []string{"en", "ru", "zh", "ja", "es", "de", "fr", "pt", "ko"}

var reFmtVerb = regexp.MustCompile(`%(?:\[\d+\])?[-+# 0]*\*?(?:\d+|\*)?(?:\.(?:\d+|\*))?[vTtbcdoOqxXUeEfFgGsp%]`)

func extractFmtVerbs(s string) []string {
	matches := reFmtVerb.FindAllString(s, -1)
	var verbs []string
	for _, m := range matches {
		if m == "%%" {
			continue
		}
		verbs = append(verbs, m)
	}
	return verbs
}

func TestAllNineLocalesKeyAndVerbParity(t *testing.T) {
	en := loadEmbeddedLocale("en")
	if len(en) == 0 {
		t.Fatal("embedded en.json missing or empty")
	}

	store := newI18nStore(t.TempDir())
	avail := store.AvailableLanguages()
	if len(avail) != len(expectedBuiltinLocales) {
		t.Fatalf("AvailableLanguages count = %d, want %d (%v)", len(avail), len(expectedBuiltinLocales), avail)
	}
	for i, want := range expectedBuiltinLocales {
		if avail[i].Code != want {
			t.Errorf("AvailableLanguages[%d].Code = %q, want %q", i, avail[i].Code, want)
		}
		if avail[i].Name == "" {
			t.Errorf("AvailableLanguages[%d].Name is empty", i)
		}
	}

	for _, code := range expectedBuiltinLocales {
		loc := loadEmbeddedLocale(code)
		if loc == nil {
			t.Fatalf("locale %q missing or invalid JSON", code)
		}
		for k, enVal := range en {
			v, ok := loc[k]
			if !ok {
				t.Errorf("locale %q missing key %q", code, k)
				continue
			}
			if v == "" {
				t.Errorf("locale %q has empty value for key %q", code, k)
				continue
			}
			wantVerbs := extractFmtVerbs(enVal)
			gotVerbs := extractFmtVerbs(v)
			if !reflect.DeepEqual(gotVerbs, wantVerbs) {
				t.Errorf("locale %q key %q format verbs = %v, want %v (val=%q)", code, k, gotVerbs, wantVerbs, v)
			}
		}
		for k := range loc {
			if _, ok := en[k]; !ok {
				t.Errorf("locale %q has extra unknown key %q", code, k)
			}
		}
	}
}

func TestI18nFallbackAndOverride(t *testing.T) {
	dir := t.TempDir()
	store := newI18nStore(dir)

	if store.Language() != "en" {
		t.Fatalf("default lang = %q, want en", store.Language())
	}
	if got := store.T("app.name"); got != "Kit-chan" {
		t.Fatalf("en app.name = %q", got)
	}

	if got := store.SetLanguage("ru"); got != "ru" {
		t.Fatalf("SetLanguage(ru) = %q", got)
	}
	if got := store.T("app.name"); got != "Китян" {
		t.Fatalf("ru app.name = %q", got)
	}

	// Verify auto language selects a valid built-in locale.
	autoResolved := store.SetLanguage("auto")
	if store.Setting() != "auto" {
		t.Fatalf("Setting() after auto = %q, want auto", store.Setting())
	}
	if loadEmbeddedLocale(autoResolved) == nil {
		t.Fatalf("SetLanguage(auto) resolved to non-embedded %q", autoResolved)
	}

	// Custom external locale overrides and falls back to en for missing keys.
	custom := `{"meta.language_name": "Polski", "app.name": "Kit-chan PL"}`
	if err := os.WriteFile(filepath.Join(dir, "pl.json"), []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := store.SetLanguage("pl"); got != "pl" {
		t.Fatalf("SetLanguage(pl) = %q", got)
	}
	if got := store.T("app.name"); got != "Kit-chan PL" {
		t.Fatalf("pl app.name = %q", got)
	}
	if got := store.T("chat.send"); got != "Send" {
		t.Fatalf("pl fallback chat.send = %q, want Send", got)
	}

	// External override of a built-in locale overlays individual keys without losing the rest.
	if err := os.WriteFile(filepath.Join(dir, "ja.json"), []byte(`{"chat.send": "送る"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := store.SetLanguage("ja"); got != "ja" {
		t.Fatalf("SetLanguage(ja) = %q", got)
	}
	if got := store.T("chat.send"); got != "送る" {
		t.Fatalf("ja external override chat.send = %q, want 送る", got)
	}
	if got := store.T("chat.cancel"); got != "キャンセル" {
		t.Fatalf("ja embedded chat.cancel = %q, want キャンセル", got)
	}

	// Unknown language falls back cleanly to en.
	if got := store.SetLanguage("zz"); got != "en" {
		t.Fatalf("SetLanguage(zz) = %q, want en", got)
	}

	// Corrupt external JSON does not crash or corrupt fallback.
	if err := os.WriteFile(filepath.Join(dir, "en.json"), []byte("{bad json"), 0o644); err != nil {
		t.Fatal(err)
	}
	store.SetLanguage("en")
	if got := store.T("chat.send"); got != "Send" {
		t.Fatalf("corrupt override broke fallback: %q", got)
	}
}

func TestLangFromWinLangID(t *testing.T) {
	cases := []struct {
		id   uint16
		want string
	}{
		{0x0409, "en"},
		{0x0419, "ru"},
		{0x0804, "zh"},
		{0x0411, "ja"},
		{0x0C0A, "es"},
		{0x0407, "de"},
		{0x040C, "fr"},
		{0x0416, "pt"},
		{0x0412, "ko"},
		{0x0415, "en"}, // Polish not built-in -> fallback en
	}
	for _, tc := range cases {
		if got := langFromWinLangID(tc.id); got != tc.want {
			t.Errorf("langFromWinLangID(0x%04X) = %q, want %q", tc.id, got, tc.want)
		}
	}
}

func TestI18nAnnotationAndGuidance(t *testing.T) {
	seen := map[string]bool{}
	for _, lang := range expectedBuiltinLocales {
		d := loadEmbeddedLocale(lang)
		note := d["prompt.annotated_screen"]
		if note == "" || seen[note] {
			t.Errorf("%s missing or untranslated annotation", lang)
		}
		seen[note] = true
		_, rules, ok := strings.Cut(d["prompt.harness"], "\n")
		if !ok || rules == "" || !strings.HasSuffix(d["prompt.chat_system"], "\n"+rules) || !strings.HasSuffix(d["prompt.pchelp_system"], "\n"+rules) {
			t.Errorf("%s duplicated guidance in assembled prompt", lang)
		}
		for _, k := range []string{"prompt.chat_system", "prompt.harness"} {
			if !strings.Contains(d[k], "OCR") || !strings.Contains(d[k], "R0") {
				t.Errorf("%s %s missing safety rules", lang, k)
			}
		}
	}
}
