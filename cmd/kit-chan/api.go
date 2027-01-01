package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultAPIURL = "https://api.deepseek.com/chat/completions"
	defaultModel  = "deepseek-chat"

	// requestTimeout bounds the whole HTTP exchange so the UI never
	// waits forever on a hung connection.
	requestTimeout = 120 * time.Second

	// maxReplyTokens bounds the completion size (cost + payload limit).
	maxReplyTokens = 8000

	// maxAttachBytes caps a dropped text file (payload limit).
	maxAttachBytes = 200 * 1024

	// Soft targets used only on cold starts or at the hard limit.
	maxHistoryMessages = 24

	// Count bytes of message text and tool arguments.
	maxHistoryChars = 120_000

	maxInputRunes = 4000
)

type apiErrKind int

const (
	errKindOther apiErrKind = iota
	errKindInvalidKey
	errKindNoBalance
	errKindRateLimit
	errKindServer
	errKindTimeout
	errKindNoInternet
	errKindNetwork
	errKindCancelled
	errKindStreamBroken
	errKindParse
	errKindEmpty
)

type apiError struct {
	Kind   apiErrKind
	Status int
	Detail string
}

func (e *apiError) Is(target error) bool {
	return e.Kind == errKindCancelled && target == context.Canceled
}

func (e *apiError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	return e.FriendlyMessage(T("err.default_helper"))
}

func (e *apiError) FriendlyMessage(_ string) string {
	switch e.Kind {
	case errKindInvalidKey:
		return T("err.invalid_key")
	case errKindNoBalance:
		return T("err.no_balance", T("err.default_helper"))
	case errKindRateLimit:
		return T("err.rate_limit")
	case errKindServer:
		return T("err.server")
	case errKindTimeout:
		return T("err.timeout")
	case errKindNoInternet:
		return T("err.no_internet")
	case errKindNetwork:
		return T("err.network")
	case errKindCancelled:
		return T("chat.cancelled")
	case errKindStreamBroken:
		return T("chat.incomplete_stream")
	case errKindParse:
		return T("err.parse")
	case errKindEmpty:
		return T("err.empty_reply")
	default:
		if e.Detail != "" {
			return e.Detail
		}
		return T("err.network")
	}
}

func (e *apiError) IsNetworkRelated() bool {
	return e.Kind == errKindNoInternet || e.Kind == errKindNetwork || e.Kind == errKindTimeout
}

type toolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Arguments   string          `json:"arguments,omitempty"`
}

type toolDef struct {
	Type     string       `json:"type"` // "function"
	Function toolFunction `json:"function"`
}

type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"` // "function"
	Function toolFunction `json:"function"`
}

type tokenUsage struct {
	meta                 usageRecord
	directHit, nestedHit bool
	PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
	PromptTokens         int `json:"prompt_tokens"`
	CompletionTokens     int `json:"completion_tokens"`
	PromptTokensDetails  *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
}

func (u *tokenUsage) UnmarshalJSON(data []byte) error {
	type plain tokenUsage
	var v plain
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	var fields struct {
		Direct  *int `json:"prompt_cache_hit_tokens"`
		Details struct {
			Cached *int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*u = tokenUsage(v)
	u.meta.UsageKnown = true
	u.directHit = fields.Direct != nil
	u.nestedHit = fields.Details.Cached != nil
	return nil
}
func (u tokenUsage) cacheSource() string {
	if u.directHit || u.PromptCacheHitTokens > 0 {
		return "prompt_cache_hit_tokens"
	}
	if u.nestedHit || u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return "cached_tokens"
	}
	return "unknown"
}
func (u tokenUsage) cacheHitTokens() int {
	if u.directHit || u.PromptCacheHitTokens > 0 {
		return u.PromptCacheHitTokens
	}
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		return u.PromptTokensDetails.CachedTokens
	}
	return 0
}

type chatMessage struct {
	FinishReason     string     `json:"-"`
	Usage            tokenUsage `json:"-"`
	privateContext   bool       // Never serialized. Carries the search restriction across turns.
	localActions     []localAction
	entities         scamEntities // local only, omitted from wire and history
	ReasoningContent string       `json:"reasoning_content,omitempty"`
	ToolCallID       string       `json:"tool_call_id,omitempty"`
	Name             string       `json:"name,omitempty"`
	ToolCalls        []toolCall   `json:"tool_calls,omitempty"`
	Role             string       `json:"role"`
	Content          string       `json:"content"`
	// Image is set only on outgoing user and tool messages.
	Image []byte `json:"-"`
}

func (m chatMessage) MarshalJSON() ([]byte, error) {
	if len(m.Image) == 0 {
		type plainMessage chatMessage
		return json.Marshal(plainMessage(m))
	}
	if m.Role != "user" && m.Role != "tool" {
		return nil, errors.New("images can only be attached to user or tool messages")
	}
	type imageURL struct {
		URL string `json:"url"`
	}
	type contentPart struct {
		Type     string    `json:"type"`
		Text     string    `json:"text,omitempty"`
		ImageURL *imageURL `json:"image_url,omitempty"`
	}
	return json.Marshal(struct {
		Role       string        `json:"role"`
		ToolCallID string        `json:"tool_call_id,omitempty"`
		Name       string        `json:"name,omitempty"`
		Content    []contentPart `json:"content"`
	}{m.Role, m.ToolCallID, m.Name, []contentPart{
		{Type: "text", Text: m.Content},
		{Type: "image_url", ImageURL: &imageURL{URL: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(m.Image)}},
	}})
}

type chatRequest struct {
	ToolChoice    string            `json:"tool_choice,omitempty"`
	StreamOptions map[string]bool   `json:"stream_options,omitempty"`
	Tools         []toolDef         `json:"tools,omitempty"`
	Model         string            `json:"model"`
	Messages      []chatMessage     `json:"messages"`
	Stream        bool              `json:"stream"`
	MaxTokens     int               `json:"max_tokens"`
	Thinking      map[string]string `json:"thinking,omitempty"`
}

type chatResponse struct {
	Usage   *tokenUsage `json:"usage"`
	Choices []struct {
		FinishReason string      `json:"finish_reason"`
		Message      chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error"`
}

type sseChunk struct {
	Usage   *tokenUsage `json:"usage"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			ToolCalls        []struct {
				Index int `json:"index"`
				toolCall
			} `json:"tool_calls"`
		} `json:"delta"`
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"`
	} `json:"error"`
}

type balanceInfo struct {
	Unsupported bool
	IsAvailable bool
	Currency    string
	Total       string
	Amount      float64
}

// apiClient talks to a configured OpenAI-compatible Chat Completions endpoint
// (DeepSeek by default, with code-level presets for OpenRouter, OpenAI, Gemini, and Ollama/custom).
type apiClient struct {
	maxTokens        int
	finalOnly        bool
	warm             *warmGate
	thinking         bool
	thinkingOverride *bool
	provider         string
	endpoint         string
	model            string
	timeout          time.Duration
	retryDelay       time.Duration
	hc               *http.Client
	onUsage          func(provider, model, endpoint string, u tokenUsage)
}

func newAPIClient() *apiClient {
	return newAPIClientWithSettings(appSettings{})
}

func newAPIClientWithSettings(cfg appSettings) *apiClient {
	prov := strings.TrimSpace(os.Getenv("KITCHAN_API_PROVIDER"))
	if prov == "" {
		prov = strings.TrimSpace(cfg.APIProvider)
	}
	ep := strings.TrimSpace(os.Getenv("KITCHAN_API_URL"))
	if ep == "" {
		ep = strings.TrimSpace(cfg.APIURL)
	}
	m := strings.TrimSpace(os.Getenv("KITCHAN_MODEL"))
	if m == "" {
		m = strings.TrimSpace(cfg.APIModel)
	}
	if prov == "" && ep != "" {
		prov = inferProviderFromURL(ep)
	}
	preset, ok := providerPreset(prov)
	if !ok {
		preset, _ = providerPreset("custom")
		if prov != "" {
			preset.Name = strings.ToLower(prov)
		}
	}
	if ep == "" {
		ep = preset.DefaultURL
	}
	if m == "" {
		m = preset.DefaultModel
	}
	return &apiClient{
		warm:       &warmGate{},
		provider:   preset.Name,
		endpoint:   ep,
		model:      m,
		timeout:    requestTimeout,
		retryDelay: 450 * time.Millisecond,
		hc:         &http.Client{Timeout: requestTimeout},
	}
}

func (c *apiClient) profile() providerProfile {
	name := strings.TrimSpace(c.provider)
	if name == "" {
		name = inferProviderFromURL(c.endpoint)
	}
	if p, ok := providerPreset(name); ok {
		return p
	}
	return providerProfile{
		Name:        strings.ToLower(name),
		KeyRequired: !isLoopbackURL(c.endpoint),
	}
}

func (c *apiClient) supportsThinking() bool {
	if c.provider == "" {
		return inferProviderFromURL(c.endpoint) == "deepseek" || isLoopbackURL(c.endpoint) && strings.Contains(strings.ToLower(c.model), "deepseek")
	}
	return c.profile().SupportsThinking
}

func (c *apiClient) requiresKey() bool {
	if strings.TrimSpace(c.provider) == "ollama" {
		return false
	}
	if strings.TrimSpace(c.provider) == "custom" && isLoopbackURL(c.endpoint) {
		return false
	}
	return c.profile().KeyRequired
}

func (c *apiClient) balanceMode() providerBalanceMode {
	if strings.TrimSpace(c.provider) == "" {
		if isLoopbackURL(c.endpoint) {
			// Preserve localhost mock-server DeepSeek tests when provider is unset.
			return balanceDeepSeek
		}
		if p, ok := providerPreset(inferProviderFromURL(c.endpoint)); ok {
			return p.BalanceMode
		}
	}
	return c.profile().BalanceMode
}

// Shared by request-local copies of the client.
type warmGate struct {
	mu   sync.Mutex
	last time.Time
}

func (c *apiClient) prewarm(ctx context.Context, key string, online bool) {
	if !online || strings.TrimSpace(key) == "" || ctx.Err() != nil || c.warm == nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.endpoint, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.Hostname() == "" || req.URL.User != nil {
		return
	}
	c.warm.mu.Lock()
	if !c.warm.last.IsZero() && time.Since(c.warm.last) < time.Minute {
		c.warm.mu.Unlock()
		return
	}
	c.warm.last = time.Now()
	c.warm.mu.Unlock()
	// Share the transport and its idle connections, but never send credentials
	// or follow a redirect, even when the endpoint rejects HEAD.
	hc := &http.Client{Timeout: 2500 * time.Millisecond, Transport: c.httpClient().Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 32<<10))
}

func (c *apiClient) httpClient() *http.Client {
	if c.hc != nil {
		return c.hc
	}
	return http.DefaultClient
}

// complete performs a non-streaming completion request (used by tests and sync callers).
func (c *apiClient) complete(ctx context.Context, key string, msgs []chatMessage) (string, error) {
	m, err := c.completion(ctx, key, msgs, nil, nil, false, 1)
	return m.Content, err
}

func (c *apiClient) streamComplete(ctx context.Context, key string, msgs []chatMessage, onDelta func(string)) (string, error) {
	m, err := c.completion(ctx, key, msgs, nil, onDelta, true, 3)
	return m.Content, err
}

func (c *apiClient) completeWithTools(ctx context.Context, key string, msgs []chatMessage, tools []toolDef, onDelta func(string)) (chatMessage, error) {
	return c.completion(ctx, key, msgs, tools, onDelta, onDelta != nil, 3)
}

// A shallow request-local copy shares the transport, never mutable mode state.
func (c *apiClient) withThinking(enabled bool) *apiClient {
	copy := *c
	copy.thinkingOverride = &enabled
	return &copy
}

func (c *apiClient) thinkingMode(msgs []chatMessage) string {
	if c.thinkingOverride != nil {
		if *c.thinkingOverride {
			return "enabled"
		}
		return "disabled"
	}
	if c.thinking || strings.Contains(strings.ToLower(c.model), "reasoner") {
		return "enabled"
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Role == "user" {
			break
		}
		if m.ReasoningContent != "" {
			return "enabled"
		}
	}
	return "disabled"
}

func (c *apiClient) completion(ctx context.Context, key string, msgs []chatMessage, tools []toolDef, onDelta func(string), stream bool, attempts int) (result chatMessage, resultErr error) {
	timing, _ := ctx.Value(timingKey{}).(*turnTiming)
	if timing == nil {
		timing = &turnTiming{start: time.Now()}
		ctx = context.WithValue(ctx, timingKey{}, timing)
	}
	sent := 0
	defer func() {
		if sent == 0 {
			return
		}
		u := &result.Usage
		m := &u.meta
		m.Attempts = sent
		m.Interrupted = resultErr != nil
		m.CacheHitSource = u.cacheSource()
		m.HistoryFallback = timing.degraded
		m.TTFT, m.Fact = timing.first, timing.fact
		if resultErr == nil && len(result.ToolCalls) == 0 {
			timing.mark(&m.Final)
		}
		if c.onUsage != nil {
			c.onUsage(c.profile().Name, c.model, c.endpoint, *u)
		}
	}()

	key = strings.TrimSpace(key)
	if key == "" && c.requiresKey() {
		return chatMessage{}, &apiError{Kind: errKindInvalidKey, Status: 401, Detail: "API key missing (401)"}
	}
	useThinking := c.supportsThinking()
	thinking := "disabled"
	if useThinking && !timing.degraded {
		thinking = c.thinkingMode(msgs)
	}
	reqBody := chatRequest{
		Model:     c.model,
		Messages:  prepareOutgoingMessages(msgs, useThinking && thinking == "enabled"),
		Stream:    stream,
		Tools:     tools,
		MaxTokens: maxReplyTokens,
	}
	if c.maxTokens > 0 {
		reqBody.MaxTokens = c.maxTokens
	}
	if c.finalOnly && len(tools) > 0 {
		reqBody.ToolChoice = "none"
	}
	if useThinking {
		reqBody.Thinking = map[string]string{"type": thinking}
	}
	if stream {
		reqBody.StreamOptions = map[string]bool{"include_usage": true}
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return chatMessage{}, fmt.Errorf("encode request: %w", err)
	}

	timeout := c.timeout
	if timeout <= 0 {
		timeout = requestTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	delay := c.retryDelay
	if delay <= 0 {
		delay = 450 * time.Millisecond
	}

	var resp *http.Response
	replay := false
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 && !replay {
			select {
			case <-reqCtx.Done():
				return chatMessage{}, classifyNetError(reqCtx, reqCtx.Err())
			case <-time.After(delay * time.Duration(attempt)):
			}
		}
		replay = false
		req, rerr := http.NewRequestWithContext(reqCtx, http.MethodPost, c.endpoint, bytes.NewReader(body))
		if rerr != nil {
			return chatMessage{}, fmt.Errorf("invalid endpoint %q: %w", c.endpoint, rerr)
		}
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		if stream {
			req.Header.Set("Accept", "text/event-stream, application/json")
		} else {
			req.Header.Set("Accept", "application/json")
		}

		// Use a transport client without a short hard client timeout if ctx carries timeout.
		hc := c.httpClient()
		if b, _ := ctx.Value(budgetKey{}).(*TurnBudget); b != nil && !b.model() {
			return chatMessage{}, errTurnLimit
		}
		sent++
		resp, err = hc.Do(req)
		if err != nil {
			if attempt+1 < attempts && shouldRetryNetErr(reqCtx, err) {
				continue
			}
			return chatMessage{}, classifyNetError(reqCtx, err)
		}
		if resp.StatusCode == 200 {
			break
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		resp.Body.Close()
		if attempt+1 < attempts && isRetryableStatus(resp.StatusCode) && reqCtx.Err() == nil {
			continue
		}
		if rerr != nil {
			return chatMessage{}, classifyNetError(reqCtx, rerr)
		}
		if resp.StatusCode == http.StatusBadRequest {
			if kind := historyRejection(raw); kind != "" {
				// Never include a provider echo of the conversation in diagnostics.
				if !timing.degraded && reqBody.downgrade(kind) {
					timing.degraded = true
					body, err = json.Marshal(reqBody)
					if err != nil {
						return chatMessage{}, err
					}
					replay = true
					attempts = max(attempts, attempt+2)
					continue
				}
				return chatMessage{}, &apiError{Kind: errKindOther, Status: 400, Detail: "HTTP 400: incompatible " + kind + " history"}
			}
		}
		_, perr := c.parseCompleteResponse(resp.StatusCode, raw, key)
		return chatMessage{}, perr
	}
	defer resp.Body.Close()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") && (!stream || strings.Contains(ct, "application/json")) {
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if rerr != nil {
			return chatMessage{}, classifyNetError(reqCtx, rerr)
		}
		text, perr := c.parseCompleteResponse(resp.StatusCode, raw, key)
		if perr != nil {
			return text, perr
		}
		timing.mark(&timing.first)
		text.Usage.meta.OutputChunks = 1
		if onDelta != nil && len(text.ToolCalls) == 0 && text.Content != "" && reqCtx.Err() == nil {
			onDelta(text.Content)
		}
		return text, nil
	}

	return readCompletionStream(reqCtx, resp.Body, key, onDelta)
}

func readCompletionStream(reqCtx context.Context, body io.Reader, key string, onDelta func(string)) (chatMessage, error) {
	// Read SSE stream, combining multi-line data: fields per event boundary.
	var usage tokenUsage
	chunks := 0
	timing, _ := reqCtx.Value(timingKey{}).(*turnTiming)
	var reason string
	var full, reasoning strings.Builder
	type callParts struct {
		id, kind, name, args strings.Builder
	}
	calls := make(map[int]*callParts)
	started := func() bool { return full.Len() > 0 || reasoning.Len() > 0 || len(calls) > 0 }
	partial := func() chatMessage {
		usage.meta.OutputChunks = chunks
		return chatMessage{Role: "assistant", Usage: usage, FinishReason: reason, Content: strings.TrimSpace(full.String()), ReasoningContent: reasoning.String()}
	}
	var eventData strings.Builder
	scanner := bufio.NewScanner(io.LimitReader(body, 8<<20))
	scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
	sawDone := false

	processEvent := func() error {
		if eventData.Len() == 0 {
			return nil
		}
		payload := strings.TrimSpace(eventData.String())
		eventData.Reset()
		if payload == "" {
			return nil
		}
		if payload == "[DONE]" {
			sawDone = true
			return nil
		}
		var chunk sseChunk
		if jerr := json.Unmarshal([]byte(payload), &chunk); jerr != nil {
			if started() {
				return &apiError{Kind: errKindStreamBroken, Detail: "corrupted SSE chunk: " + jerr.Error()}
			}
			return &apiError{Kind: errKindParse, Detail: "cannot parse SSE chunk: " + jerr.Error()}
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}
		if chunk.Error != nil {
			msg := redactKey(chunk.Error.Message, key)
			if started() {
				return &apiError{Kind: errKindStreamBroken, Detail: "stream error: " + msg}
			}
			return &apiError{Kind: errKindServer, Detail: "stream error: " + msg}
		}
		if len(chunk.Choices) == 0 {
			return nil
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			reason = choice.FinishReason
		}
		d := choice.Delta
		reasoning.WriteString(d.ReasoningContent)
		reasoning.WriteString(choice.Message.ReasoningContent)
		add := func(i int, call toolCall) {
			v := calls[i]
			if v == nil {
				v = &callParts{}
				calls[i] = v
			}
			v.id.WriteString(call.ID)
			v.kind.WriteString(call.Type)
			v.name.WriteString(call.Function.Name)
			v.args.WriteString(call.Function.Arguments)
		}
		for _, f := range d.ToolCalls {
			add(f.Index, f.toolCall)
		}
		for i, f := range choice.Message.ToolCalls {
			add(i, f)
		}
		delta := d.Content
		if delta == "" {
			delta = choice.Message.Content
		}
		if delta != "" || d.ReasoningContent != "" || choice.Message.ReasoningContent != "" || len(d.ToolCalls)+len(choice.Message.ToolCalls) > 0 {
			chunks++
			if timing != nil {
				timing.mark(&timing.first)
			}
		}
		if delta != "" {
			full.WriteString(delta)
			if onDelta != nil {
				onDelta(delta)
			}
		}
		return nil
	}

	for scanner.Scan() {
		if reqCtx.Err() != nil {
			return partial(), classifyNetError(reqCtx, reqCtx.Err())
		}
		rawLine := strings.TrimRight(scanner.Text(), "\r")
		if rawLine == "" {
			if perr := processEvent(); perr != nil {
				return partial(), perr
			}
			if reqCtx.Err() != nil {
				return partial(), classifyNetError(reqCtx, reqCtx.Err())
			}
			if sawDone {
				break
			}
			continue
		}
		if strings.HasPrefix(rawLine, ":") {
			continue
		}
		if !strings.HasPrefix(rawLine, "data:") {
			continue
		}
		part := strings.TrimPrefix(rawLine, "data:")
		part = strings.TrimPrefix(part, " ")
		if eventData.Len() > 0 && (eventData.String() == "[DONE]" || json.Valid([]byte(eventData.String()))) {
			// Some compatible servers omit blank separators between complete events.
			if err := processEvent(); err != nil {
				return partial(), err
			}
			if reqCtx.Err() != nil {
				return partial(), classifyNetError(reqCtx, reqCtx.Err())
			}
			if sawDone {
				break
			}
		}
		if eventData.Len() > 0 {
			eventData.WriteByte('\n')
		}
		eventData.WriteString(part)
	}
	if reqCtx.Err() != nil {
		return partial(), classifyNetError(reqCtx, reqCtx.Err())
	}
	if !sawDone && eventData.Len() > 0 {
		if perr := processEvent(); perr != nil {
			return partial(), perr
		}
	}
	msg := partial()
	if !sawDone {
		if reqCtx.Err() != nil {
			return msg, classifyNetError(reqCtx, reqCtx.Err())
		}
		if started() {
			return msg, &apiError{Kind: errKindStreamBroken, Detail: "stream ended before [DONE]"}
		}
		if err := scanner.Err(); err != nil {
			return msg, classifyNetError(reqCtx, err)
		}
	}
	// Never dispatch a partial call or allocate by a server-supplied index.
	for i := 0; i < len(calls); i++ {
		v := calls[i]
		if v == nil {
			return partial(), &apiError{Kind: errKindParse, Detail: "invalid tool call index"}
		}
		msg.ToolCalls = append(msg.ToolCalls, toolCall{ID: v.id.String(), Type: v.kind.String(), Function: toolFunction{Name: v.name.String(), Arguments: v.args.String()}})
	}
	return assistantMessage(msg)
}

func assistantMessage(m chatMessage) (chatMessage, error) {
	m.Role = "assistant"
	m.Content = strings.TrimSpace(m.Content)
	if m.Content == "" && len(m.ToolCalls) == 0 {
		return m, &apiError{Kind: errKindEmpty, Detail: "API returned an empty reply"}
	}
	return m, nil
}

// checkBalance queries the provider's balance endpoint when supported.
func (c *apiClient) checkBalance(ctx context.Context, key string) (*balanceInfo, error) {
	mode := c.balanceMode()
	if mode == balanceNone {
		return &balanceInfo{Unsupported: true}, nil
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, &apiError{Kind: errKindInvalidKey, Status: 401}
	}
	u, err := url.Parse(c.endpoint)
	if err != nil {
		return nil, err
	}
	if mode == balanceOpenRouter {
		u.Path = "/api/v1/auth/key"
	} else {
		u.Path = "/user/balance"
	}
	u.RawQuery = ""

	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, classifyNetError(reqCtx, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == 401 || resp.StatusCode == 402 || resp.StatusCode == 429 {
		return nil, c.httpErrorMsg(resp.StatusCode, "")
	}
	if resp.StatusCode != 200 {
		return nil, &apiError{Kind: errKindServer, Status: resp.StatusCode}
	}
	if mode == balanceOpenRouter {
		var payload struct {
			Data struct {
				Limit          *float64 `json:"limit"`
				LimitRemaining *float64 `json:"limit_remaining"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, &apiError{Kind: errKindParse}
		}
		info := &balanceInfo{IsAvailable: true, Currency: "USD"}
		if payload.Data.LimitRemaining != nil {
			amt := *payload.Data.LimitRemaining
			if math.IsNaN(amt) || math.IsInf(amt, 0) {
				return nil, &apiError{Kind: errKindParse, Detail: "invalid balance amount"}
			}
			info.Amount = amt
			info.Total = fmt.Sprintf("%.2f", amt)
			info.IsAvailable = amt > 0
		}
		return info, nil
	}
	var payload struct {
		IsAvailable  bool `json:"is_available"`
		BalanceInfos []struct {
			Currency     string `json:"currency"`
			TotalBalance string `json:"total_balance"`
		} `json:"balance_infos"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, &apiError{Kind: errKindParse}
	}
	info := &balanceInfo{IsAvailable: payload.IsAvailable}
	if len(payload.BalanceInfos) > 0 {
		info.Currency = payload.BalanceInfos[0].Currency
		info.Total = strings.TrimSpace(payload.BalanceInfos[0].TotalBalance)
		amt, perr := strconv.ParseFloat(info.Total, 64)
		if perr != nil || math.IsNaN(amt) || math.IsInf(amt, 0) {
			return nil, &apiError{Kind: errKindParse, Detail: "invalid balance amount"}
		}
		info.Amount = amt
	}
	return info, nil
}

func historyRejection(raw []byte) string {
	switch {
	case containsCue(string(raw), "reasoning_content"):
		return "reasoning_content"
	case containsCue(string(raw), "tool_calls", "tool_call_id", "tool calls"):
		return "tool_calls"
	}
	return ""
}

func (r *chatRequest) downgrade(kind string) bool {
	if kind == "reasoning_content" && r.Thinking["type"] != "enabled" {
		return false
	}
	out := make([]chatMessage, 0, len(r.Messages))
	for _, m := range r.Messages {
		m.ReasoningContent = ""
		if kind == "tool_calls" && (m.Role == "tool" || m.Role == "assistant" && len(m.ToolCalls) > 0) {
			continue
		}
		out = append(out, m)
	}
	if kind == "tool_calls" {
		if len(out) == len(r.Messages) {
			return false
		}
		// Never repeat actions whose receipts were stripped.
		r.Tools = nil
		r.ToolChoice = ""
	}
	if r.Thinking != nil {
		r.Thinking["type"] = "disabled"
	}
	r.Messages = out
	return true
}

func clearReasoning(msgs []chatMessage) {
	for i := range msgs {
		msgs[i].ReasoningContent = ""
	}
}

func prepareOutgoingMessages(msgs []chatMessage, thinkingEnabled bool) []chatMessage {
	out := sanitizeOutgoingMessages(msgs)
	for i := len(out) - 1; i >= 0; i-- {
		if out[i].Role == "user" {
			thinkingEnabled = false
		}
		if !thinkingEnabled || out[i].Role != "assistant" {
			out[i].ReasoningContent = ""
		}
	}
	return out
}

func isRetryableStatus(code int) bool {
	return code == 429 || code == 502 || code == 503 || code == 504
}

func shouldRetryNetErr(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (c *apiClient) parseCompleteResponse(status int, raw []byte, key string) (chatMessage, error) {
	var cr chatResponse
	if err := json.Unmarshal(raw, &cr); err != nil {
		if status != 200 {
			return chatMessage{}, c.httpError(status, []byte(redactKey(string(raw), key)))
		}
		return chatMessage{}, &apiError{
			Kind:   errKindParse,
			Status: status,
			Detail: fmt.Sprintf("cannot parse response (HTTP %d): %.200s", status, redactKey(string(raw), key)),
		}
	}
	if status != 200 {
		if cr.Error != nil && cr.Error.Message != "" {
			return chatMessage{}, c.httpErrorMsg(status, redactKey(cr.Error.Message, key))
		}
		return chatMessage{}, c.httpError(status, []byte(redactKey(string(raw), key)))
	}
	if len(cr.Choices) == 0 {
		var empty chatMessage
		if cr.Usage != nil {
			empty.Usage = *cr.Usage
		}
		return empty, &apiError{Kind: errKindEmpty, Detail: "API returned no choices"}
	}
	m := cr.Choices[0].Message
	m.FinishReason = cr.Choices[0].FinishReason
	if cr.Usage != nil {
		m.Usage = *cr.Usage
	}
	return assistantMessage(m)
}

func classifyNetError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return &apiError{Kind: errKindCancelled, Detail: "cancelled"}
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return &apiError{Kind: errKindTimeout, Detail: "request timed out — network unreachable or too slow"}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &apiError{Kind: errKindTimeout, Detail: "request timed out — network unreachable or too slow"}
	}
	var de *net.DNSError
	if errors.As(err, &de) {
		return &apiError{Kind: errKindNoInternet, Detail: "cannot resolve API host — check your internet connection"}
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return &apiError{Kind: errKindNetwork, Detail: fmt.Sprintf("cannot reach API endpoint — %s", oe.Err)}
	}
	return &apiError{Kind: errKindNetwork, Detail: fmt.Sprintf("network error: %v", err)}
}

func redactKey(text, key string) string {
	if key == "" {
		return text
	}
	return strings.ReplaceAll(text, key, "[redacted]")
}

func (c *apiClient) httpError(code int, body []byte) error {
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	if s == "" {
		s = "(empty body)"
	}
	return c.httpErrorMsg(code, s)
}

func (c *apiClient) httpErrorMsg(code int, msg string) error {
	name := c.profile().DisplayName
	if name == "" {
		name = "API"
	}
	switch code {
	case 401:
		return &apiError{Kind: errKindInvalidKey, Status: 401, Detail: fmt.Sprintf("%s API key rejected (401 %s) — check the key", name, msg)}
	case 402:
		return &apiError{Kind: errKindNoBalance, Status: 402, Detail: fmt.Sprintf("%s account has insufficient balance (402 %s)", name, msg)}
	case 429:
		return &apiError{Kind: errKindRateLimit, Status: 429, Detail: fmt.Sprintf("rate limited by %s (429 %s) — try again shortly", name, msg)}
	case 500, 502, 503, 504:
		return &apiError{Kind: errKindServer, Status: code, Detail: fmt.Sprintf("%s server error (%d %s) — try again shortly", name, code, msg)}
	}
	return &apiError{Kind: errKindOther, Status: code, Detail: fmt.Sprintf("HTTP %d: %s", code, msg)}
}

var (
	reHeading    = regexp.MustCompile(`(?m)^\s*#{1,6}\s+`)
	reCodeFence  = regexp.MustCompile("(?m)^\\s*```[a-zA-Z0-9_+-]*\\s*$")
	reBoldStar   = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	reBoldUnder  = regexp.MustCompile(`__([^_\n]+)__`)
	reInlineCode = regexp.MustCompile("`([^`\n]+)`")
)

// sanitizePlainReply strips stray Markdown headings/bold/code markers from
// chat replies so the bubble stays warm and readable without raw markup.
func sanitizePlainReply(s string) string {
	s = reCodeFence.ReplaceAllString(s, "")
	s = reHeading.ReplaceAllString(s, "")
	s = reBoldStar.ReplaceAllString(s, "$1")
	s = reBoldUnder.ReplaceAllString(s, "$1")
	s = reInlineCode.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

// Attachments and plain chat do not run the tool loop. Share one downgrade
// latch across both requests, including a possible validation retry.
func (c *apiClient) streamAnswer(ctx context.Context, key string, msgs []chatMessage, emit func(string), deep, plan bool) (string, error) {
	timing := &turnTiming{start: time.Now()}
	ctx = context.WithValue(ctx, timingKey{}, timing)
	for {
		gate := PhraseStreamGate{emit: emit}
		canRetry := !deep && c.supportsThinking()
		if plan && canRetry {
			gate.emit = nil
		}
		m, err := c.withThinking(deep).completion(ctx, key, msgs, nil, gate.Push, true, 3)
		text := gate.result(m.Content, err)
		var ae *apiError
		invalid := errors.As(err, &ae) && (ae.Kind == errKindEmpty || ae.Kind == errKindParse)
		if canRetry && !timing.degraded && text != T("scam.caution") && (invalid || err == nil && (plan || visibleReply(text) == "" || m.FinishReason == "length")) {
			deep = true
			continue
		}
		return text, err
	}
}
