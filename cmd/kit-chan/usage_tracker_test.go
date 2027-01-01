package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clearProviderEnv(t *testing.T) {
	t.Helper()
	t.Setenv("KITCHAN_API_PROVIDER", "")
	t.Setenv("KITCHAN_API_URL", "")
	t.Setenv("KITCHAN_MODEL", "")
}

func TestProviderPresetsAndResolution(t *testing.T) {
	clearProviderEnv(t)
	c := newAPIClientWithSettings(appSettings{})
	if c.provider != "deepseek" || c.endpoint != defaultAPIURL || c.model != defaultModel || !c.supportsThinking() || !c.requiresKey() || c.balanceMode() != balanceDeepSeek {
		t.Fatalf("unexpected default client: %+v", c)
	}

	or := newAPIClientWithSettings(appSettings{APIProvider: "openrouter"})
	if or.provider != "openrouter" || !strings.Contains(or.endpoint, "openrouter.ai") || or.supportsThinking() || !or.requiresKey() || or.balanceMode() != balanceOpenRouter {
		t.Fatalf("unexpected openrouter client: %+v", or)
	}

	oa := newAPIClientWithSettings(appSettings{APIProvider: "openai", APIModel: "gpt-4o-mini"})
	if oa.provider != "openai" || oa.model != "gpt-4o-mini" || oa.supportsThinking() || oa.balanceMode() != balanceNone {
		t.Fatalf("unexpected openai client: %+v", oa)
	}

	gm := newAPIClientWithSettings(appSettings{APIProvider: "gemini"})
	if gm.provider != "gemini" || !strings.Contains(gm.endpoint, "generativelanguage.googleapis.com") || gm.supportsThinking() || gm.balanceMode() != balanceNone {
		t.Fatalf("unexpected gemini client: %+v", gm)
	}

	ol := newAPIClientWithSettings(appSettings{APIProvider: "ollama"})
	if ol.provider != "ollama" || ol.requiresKey() || ol.supportsThinking() || ol.balanceMode() != balanceNone {
		t.Fatalf("unexpected ollama client: %+v", ol)
	}
}

func TestNonDeepSeekOmitsThinkingAndAllowsKeylessLocal(t *testing.T) {
	clearProviderEnv(t)
	var seenThinking bool
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		var raw map[string]any
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Errorf("decode body: %v", err)
		}
		_, seenThinking = raw["thinking"]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":40}}}`))
	}))
	defer srv.Close()

	var recorded tokenUsage
	c := newAPIClientWithSettings(appSettings{APIProvider: "ollama", APIURL: srv.URL, APIModel: "qwen2.5vl"})
	c.onUsage = func(provider, model, endpoint string, u tokenUsage) {
		recorded = u
	}
	reply, err := c.complete(context.Background(), "", []chatMessage{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatalf("keyless local complete failed: %v", err)
	}
	if reply != "ok" {
		t.Fatalf("reply = %q, want ok", reply)
	}
	if seenThinking {
		t.Fatal("non-DeepSeek provider must omit DeepSeek-specific thinking field")
	}
	if seenAuth != "" {
		t.Fatalf("expected empty Authorization header for keyless local provider, got %q", seenAuth)
	}
	if recorded.PromptTokens != 100 || recorded.CompletionTokens != 20 || recorded.cacheHitTokens() != 40 {
		t.Fatalf("unexpected recorded usage: %+v", recorded)
	}
}

func TestProviderBalanceModes(t *testing.T) {
	clearProviderEnv(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/key" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"limit":5.0,"limit_remaining":3.75}}`))
	}))
	defer srv.Close()

	or := newAPIClientWithSettings(appSettings{APIProvider: "openrouter", APIURL: srv.URL + "/api/v1/chat/completions"})
	info, err := or.checkBalance(context.Background(), "or-key")
	if err != nil {
		t.Fatalf("openrouter checkBalance: %v", err)
	}
	if !info.IsAvailable || info.Currency != "USD" || info.Total != "3.75" {
		t.Fatalf("unexpected openrouter balance: %+v", info)
	}

	oa := newAPIClientWithSettings(appSettings{APIProvider: "openai", APIURL: srv.URL + "/v1/chat/completions"})
	info, err = oa.checkBalance(context.Background(), "oa-key")
	if err != nil || !info.Unsupported {
		t.Fatalf("openai checkBalance should skip cleanly: info=%+v err=%v", info, err)
	}
}

func TestSpendStatsCostPeakAndMonthRollover(t *testing.T) {
	offPeak := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC) // Mon 21:00 MSK -> off-peak
	peak := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)     // Mon 05:00 MSK -> peak (2x)
	if isDeepSeekPeakUTC(offPeak) || !isDeepSeekPeakUTC(peak) {
		t.Fatal("peak window classification mismatch")
	}
	u := tokenUsage{PromptTokens: 1_000_000, PromptCacheHitTokens: 500_000, CompletionTokens: 1_000_000}
	cOff := estimateUsageCostUSD("deepseek", "deepseek-flash", defaultAPIURL, u, offPeak)
	cPeak := estimateUsageCostUSD("deepseek", "deepseek-flash", defaultAPIURL, u, peak)
	// Off-peak: 0.5*0.003 + 0.5*0.15 + 1.0*0.60 = 0.6765
	if cOff < 0.676 || cOff > 0.677 {
		t.Fatalf("off-peak cost = %.6f, want ~0.6765", cOff)
	}
	if cPeak < cOff*1.99 || cPeak > cOff*2.01 {
		t.Fatalf("peak cost = %.6f, want 2x off-peak %.6f", cPeak, cOff)
	}
	if got := estimateUsageCostUSD("ollama", "qwen2.5vl", "http://127.0.0.1:11434/v1/chat/completions", u, peak); got != 0 {
		t.Fatalf("local ollama cost = %v, want 0", got)
	}

	st := &settingsStore{path: filepath.Join(t.TempDir(), "settings.json")}
	st.recordUsage("deepseek", "deepseek-flash", defaultAPIURL, tokenUsage{PromptTokens: 2000, PromptCacheHitTokens: 1000, CompletionTokens: 500}, offPeak)
	saved := st.load()
	if saved.Spend.MonthRequests != 1 || saved.Spend.TotalRequests != 1 || saved.Spend.MonthUSD <= 0 {
		t.Fatalf("unexpected persisted spend: %+v", saved.Spend)
	}

	nextMonth := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	cur := saved.Spend.currentMonth(nextMonth)
	if cur.MonthRequests != 0 || cur.MonthUSD != 0 || cur.TotalRequests != 1 {
		t.Fatalf("month rollover failed: %+v", cur)
	}
	if formatUSD(0) != "$0.00" || formatUSD(0.001) != "<$0.01" || formatUSD(0.24) != "~$0.24" {
		t.Fatalf("formatUSD mismatch: %q %q %q", formatUSD(0), formatUSD(0.001), formatUSD(0.24))
	}
}

func TestProviderErrorNames(t *testing.T) {
	for provider, name := range map[string]string{"openai": "OpenAI", "gemini": "Gemini", "ollama": "Ollama", "openrouter": "OpenRouter", "deepseek": "DeepSeek"} {
		c := &apiClient{provider: provider}
		for _, code := range []int{401, 402, 429, 503} {
			_, err := c.parseCompleteResponse(code, []byte("{}"), "")
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s %d: %v", provider, code, err)
			}
		}
		if c.balanceMode() == balanceNone {
			info, err := c.checkBalance(context.Background(), "")
			if err != nil || !info.Unsupported {
				t.Fatalf("%s: %+v %v", provider, info, err)
			}
			chat := &chatWindow{checkingKey: true}
			chat.balanceResult(0, info, nil)
			if chat.checkingKey || len(chat.entries) != 0 {
				t.Fatal("unexpected balance notice")
			}
		}
	}
}
