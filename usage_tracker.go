package main

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"strings"
	"time"
)

type providerBalanceMode int

const (
	balanceNone providerBalanceMode = iota
	balanceDeepSeek
	balanceOpenRouter
)

type providerProfile struct {
	DisplayName      string
	Name             string
	DefaultURL       string
	DefaultModel     string
	SupportsThinking bool
	BalanceMode      providerBalanceMode
	KeyRequired      bool
}

func providerPreset(name string) (providerProfile, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "deepseek":
		return providerProfile{
			Name:             "deepseek",
			DisplayName:      "DeepSeek",
			DefaultURL:       defaultAPIURL,
			DefaultModel:     defaultModel,
			SupportsThinking: true,
			BalanceMode:      balanceDeepSeek,
			KeyRequired:      true,
		}, true
	case "openrouter":
		return providerProfile{
			Name:             "openrouter",
			DisplayName:      "OpenRouter",
			DefaultURL:       "https://openrouter.ai/api/v1/chat/completions",
			DefaultModel:     "google/gemini-2.5-flash",
			SupportsThinking: false,
			BalanceMode:      balanceOpenRouter,
			KeyRequired:      true,
		}, true
	case "openai":
		return providerProfile{
			Name:             "openai",
			DisplayName:      "OpenAI",
			DefaultURL:       "https://api.openai.com/v1/chat/completions",
			DefaultModel:     "gpt-4o-mini",
			SupportsThinking: false,
			BalanceMode:      balanceNone,
			KeyRequired:      true,
		}, true
	case "gemini", "google":
		return providerProfile{
			Name:             "gemini",
			DisplayName:      "Gemini",
			DefaultURL:       "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions",
			DefaultModel:     "gemini-2.5-flash",
			SupportsThinking: false,
			BalanceMode:      balanceNone,
			KeyRequired:      true,
		}, true
	case "ollama", "local":
		return providerProfile{
			Name:             "ollama",
			DisplayName:      "Ollama",
			DefaultURL:       "http://127.0.0.1:11434/v1/chat/completions",
			DefaultModel:     "qwen2.5vl",
			SupportsThinking: false,
			BalanceMode:      balanceNone,
			KeyRequired:      false,
		}, true
	case "custom":
		return providerProfile{
			Name:             "custom",
			DisplayName:      "Custom",
			DefaultURL:       defaultAPIURL,
			DefaultModel:     defaultModel,
			SupportsThinking: false,
			BalanceMode:      balanceNone,
			KeyRequired:      true,
		}, true
	default:
		return providerProfile{}, false
	}
}

func inferProviderFromURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "custom"
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "" || host == "api.deepseek.com" || strings.HasSuffix(host, ".deepseek.com"):
		return "deepseek"
	case host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai"):
		return "openrouter"
	case host == "api.openai.com" || strings.HasSuffix(host, ".openai.com"):
		return "openai"
	case host == "generativelanguage.googleapis.com":
		return "gemini"
	case isLoopbackHost(host):
		return "ollama"
	default:
		return "custom"
	}
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	return isLoopbackHost(strings.ToLower(u.Hostname()))
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Only counters, fixed categories and timings cross the persistence boundary.
// A nil phase was not observed. Zero means it took less than one millisecond.
type usageRecord struct {
	UsageKnown      bool   `json:"usage_known"`
	Attempts        int    `json:"attempts"`
	CacheHitSource  string `json:"cache_hit_source"`
	Interrupted     bool   `json:"interrupted"`
	OutputChunks    int    `json:"output_chunks"`
	HistoryFallback bool   `json:"history_fallback,omitempty"`
	TTFT            *int64 `json:"ttft_ms,omitempty"`
	Fact            *int64 `json:"time_to_fact_ms,omitempty"`
	Final           *int64 `json:"time_to_final_ms,omitempty"`
}

// One sequential agent turn can span several HTTP completions.
type turnTiming struct {
	start       time.Time
	first, fact *int64
	degraded    bool
}
type timingKey struct{}

func (t *turnTiming) mark(dst **int64) {
	if *dst == nil {
		ms := time.Since(t.start).Milliseconds()
		*dst = &ms
	}
}

// spendStats tracks approximate API usage and USD cost in settings.json.
// Informational only: never blocks requests.
type spendStats struct {
	Last                usageRecord `json:"last_request"`
	TotalAttempts       int64       `json:"total_attempts,omitempty"`
	UnknownRequests     int64       `json:"unknown_requests,omitempty"`
	InterruptedChunks   int64       `json:"interrupted_chunks,omitempty"`
	Month               string      `json:"month,omitempty"`
	MonthInputTokens    int64       `json:"month_input_tokens,omitempty"`
	MonthCacheHitTokens int64       `json:"month_cache_hit_tokens,omitempty"`
	MonthOutputTokens   int64       `json:"month_output_tokens,omitempty"`
	MonthRequests       int64       `json:"month_requests,omitempty"`
	MonthUSD            float64     `json:"month_usd,omitempty"`
	TotalUSD            float64     `json:"total_usd,omitempty"`
	TotalRequests       int64       `json:"total_requests,omitempty"`
}

func (s spendStats) currentMonth(now time.Time) spendStats {
	ym := now.Local().Format("2006-01")
	if s.Month != ym {
		s.Month = ym
		s.MonthInputTokens = 0
		s.MonthCacheHitTokens = 0
		s.MonthOutputTokens = 0
		s.MonthRequests = 0
		s.MonthUSD = 0
	}
	return s
}

func (s *spendStats) record(provider, model, endpoint string, u tokenUsage, at time.Time) float64 {
	if u.meta.Attempts == 0 && !u.meta.UsageKnown && u.PromptTokens <= 0 && u.CompletionTokens <= 0 {
		return 0
	}
	ym := at.Local().Format("2006-01")
	if s.Month != ym {
		s.Month = ym
		s.MonthInputTokens = 0
		s.MonthCacheHitTokens = 0
		s.MonthOutputTokens = 0
		s.MonthRequests = 0
		s.MonthUSD = 0
	}
	s.Last = u.meta
	if s.Last.Attempts == 0 {
		s.Last.Attempts = 1
		s.Last.UsageKnown = true
	}
	s.Last.CacheHitSource = u.cacheSource()
	s.TotalAttempts += int64(s.Last.Attempts)
	if !s.Last.UsageKnown {
		s.UnknownRequests++
	}
	if s.Last.Interrupted {
		s.InterruptedChunks += int64(s.Last.OutputChunks)
	}
	hit := max(0, min(u.PromptTokens, u.cacheHitTokens()))
	inTok := max(0, u.PromptTokens)
	outTok := max(0, u.CompletionTokens)
	cost := estimateUsageCostUSD(provider, model, endpoint, u, at)
	s.MonthInputTokens += int64(inTok)
	s.MonthCacheHitTokens += int64(hit)
	s.MonthOutputTokens += int64(outTok)
	s.MonthRequests++
	s.MonthUSD += cost
	s.TotalUSD += cost
	s.TotalRequests++
	return cost
}

// isDeepSeekPeakUTC reports whether t falls inside DeepSeek V4 peak pricing
// windows (Mon-Fri 01:00-04:00 UTC and 06:00-10:00 UTC; 2x rate).
func isDeepSeekPeakUTC(t time.Time) bool {
	utc := t.UTC()
	wd := utc.Weekday()
	if wd == time.Saturday || wd == time.Sunday {
		return false
	}
	h := utc.Hour()
	return (h >= 1 && h < 4) || (h >= 6 && h < 10)
}

func estimateUsageCostUSD(provider, model, endpoint string, u tokenUsage, at time.Time) float64 {
	p := strings.ToLower(strings.TrimSpace(provider))
	m := strings.ToLower(strings.TrimSpace(model))
	if p == "ollama" || (p == "custom" && isLoopbackURL(endpoint)) {
		return 0
	}
	inTotal := max(0, u.PromptTokens)
	hit := max(0, min(inTotal, u.cacheHitTokens()))
	miss := inTotal - hit
	out := max(0, u.CompletionTokens)

	// Rates per 1M tokens (USD).
	var hitRate, missRate, outRate float64
	switch {
	case strings.Contains(m, "deepseek-v4-pro") || strings.Contains(m, "reasoner"):
		hitRate, missRate, outRate = 0.022, 0.66, 1.98
		if isDeepSeekPeakUTC(at) {
			hitRate *= 2
			missRate *= 2
			outRate *= 2
		}
	case strings.Contains(m, "deepseek") || p == "" || p == "deepseek":
		hitRate, missRate, outRate = 0.003, 0.15, 0.60
		if isDeepSeekPeakUTC(at) {
			hitRate *= 2
			missRate *= 2
			outRate *= 2
		}
	case strings.Contains(m, "gpt-4o-mini"):
		hitRate, missRate, outRate = 0.075, 0.15, 0.60
	case strings.Contains(m, "gemini-2.5-flash") || strings.Contains(m, "gemini-2.0-flash"):
		hitRate, missRate, outRate = 0.0375, 0.15, 0.60
	default:
		// Conservative default for unknown cloud OpenAI-compatible models.
		hitRate, missRate, outRate = 0.05, 0.20, 0.80
	}
	cost := (float64(hit)*hitRate + float64(miss)*missRate + float64(out)*outRate) / 1_000_000.0
	if math.IsNaN(cost) || math.IsInf(cost, 0) || cost < 0 {
		return 0
	}
	return cost
}

func formatUSD(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return "$0.00"
	}
	if v < 0.005 {
		return "<$0.01"
	}
	return fmt.Sprintf("~$%.2f", v)
}

func (st *settingsStore) recordUsage(provider, model, endpoint string, u tokenUsage, at time.Time) {
	if st == nil || (u.meta.Attempts == 0 && !u.meta.UsageKnown && u.PromptTokens <= 0 && u.CompletionTokens <= 0) {
		return
	}
	_, _ = st.update(func(s *appSettings) {
		s.Spend.record(provider, model, endpoint, u, at)
	})
}
