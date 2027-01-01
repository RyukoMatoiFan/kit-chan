package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// appSettings holds persisted user preferences and update health state in
// %LocalAppData%\Kit-chan\settings.json.
type appSettings struct {
	FirstRunSeen           bool                        `json:"first_run_seen"`
	UpdateChecks           map[string]updateCheckState `json:"update_checks,omitempty"`
	RolledBackVersions     []string                    `json:"rolled_back_versions,omitempty"`
	ThinkingMode           string                      `json:"thinking_mode"`
	WebSearchMode          string                      `json:"web_search_mode"`
	PCToolsDisabled        bool                        `json:"pc_tools_disabled"`
	SpeakAuto              bool                        `json:"speak_auto"`
	SpeechRate             int                         `json:"speech_rate"`
	AllowedFolders         []string                    `json:"allowed_folders,omitempty"`
	UndoRetentionDays      int                         `json:"undo_retention_days,omitempty"`
	StarterHits            map[string]int              `json:"starter_hits,omitempty"`
	MascotX                *int32                      `json:"mascot_x,omitempty"`
	MascotY                *int32                      `json:"mascot_y,omitempty"`
	QuietMode              bool                        `json:"quiet_mode"`
	LargeText              bool                        `json:"large_text"`
	Language               string                      `json:"language"`
	Autostart              bool                        `json:"autostart"`
	AutostartOptOut        bool                        `json:"autostart_opt_out,omitempty"`
	ProfilePromptDismissed bool                        `json:"profile_prompt_dismissed,omitempty"`
	InstallPromptDismissed bool                        `json:"install_prompt_dismissed,omitempty"`
	F1Hotkey               bool                        `json:"f1_hotkey"`
	HideFromCapture        bool                        `json:"hide_from_capture,omitempty"`
	APIProvider            string                      `json:"api_provider,omitempty"`
	APIURL                 string                      `json:"api_url,omitempty"`
	APIModel               string                      `json:"api_model,omitempty"`
	Spend                  spendStats                  `json:"spend,omitempty"`
	UpdateETag             string                      `json:"update_etag,omitempty"`
	LastUpdateCheck        string                      `json:"last_update_check,omitempty"`
	PendingHealthFails     int                         `json:"pending_health_fails,omitempty"`
	PendingHealthExe       string                      `json:"pending_health_exe,omitempty"`
}

type updateCheckState struct {
	ETag string `json:"etag,omitempty"`
	Last string `json:"last"`
}

func checkPath(path string) string {
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	return strings.ToLower(filepath.Clean(path))
}

func defaultAppSettings() appSettings {
	return appSettings{
		ThinkingMode: "auto", WebSearchMode: "auto", LargeText: true, UndoRetentionDays: 30,
		Language: "auto",
		F1Hotkey: true,
	}
}

func defaultSettingsPath() string {
	return filepath.Join(appDataDir(), "settings.json")
}

func (s appSettings) lastUpdateCheckTime() time.Time {
	if strings.TrimSpace(s.LastUpdateCheck) == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s.LastUpdateCheck)
	if err != nil {
		return time.Time{}
	}
	return t
}

type settingsStore struct {
	mu   sync.Mutex
	path string
}

func defaultSettingsStore() *settingsStore {
	return &settingsStore{path: defaultSettingsPath()}
}

func (st *settingsStore) load() appSettings {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, err := st.readLocked()
	if err != nil {
		return defaultAppSettings()
	}
	return s
}

func (st *settingsStore) readLocked() (appSettings, error) {
	s := defaultAppSettings()
	if st == nil || st.path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(st.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return s, err
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		if len(raw) > 0 {
			if err := os.Rename(st.path, st.path+".corrupt"); err != nil {
				return defaultAppSettings(), err
			}
			st.event("SETTINGS_CORRUPT_BACKUP")
		}
		return defaultAppSettings(), nil
	}
	if s.ThinkingMode != "fast" && s.ThinkingMode != "deep" {
		s.ThinkingMode = "auto"
	}
	if s.WebSearchMode != "off" {
		s.WebSearchMode = "auto"
	}
	s.SpeechRate = speechRate(s.SpeechRate)
	s.UndoRetentionDays = max(1, min(365, s.UndoRetentionDays))
	if strings.TrimSpace(s.Language) == "" {
		s.Language = "auto"
	} else {
		s.Language = normalizeLangCode(s.Language)
	}
	if s.PendingHealthFails < 0 {
		s.PendingHealthFails = 0
	}
	return s, nil
}

func (st *settingsStore) save(s appSettings) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.saveLocked(s)
}

func (st *settingsStore) saveLocked(s appSettings) error {
	if st == nil || st.path == "" {
		return nil
	}
	s.SpeechRate = speechRate(s.SpeechRate)
	s.UndoRetentionDays = max(1, min(365, s.UndoRetentionDays))
	if strings.TrimSpace(s.Language) == "" {
		s.Language = "auto"
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(20 * time.Millisecond)
		}
		if err = os.Rename(tmp, st.path); err == nil {
			return nil
		}
	}
	_ = os.Remove(tmp)
	return err
}

// update atomically reads, modifies, and persists settings.json under one lock.
// If reading an existing settings file fails with a transient I/O error (not ErrNotExist),
// update aborts without overwriting the file with defaults.
func (st *settingsStore) update(fn func(*appSettings)) (appSettings, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s, err := st.readLocked()
	if err != nil {
		return s, err
	}
	fn(&s)
	err = st.saveLocked(s)
	return s, err
}

func int32Ptr(v int32) *int32 {
	p := new(int32)
	*p = v
	return p
}
