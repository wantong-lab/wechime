// Package llm provides a unified, concurrency-bounded client for Ollama,
// DeepSeek and OpenAI-compatible chat endpoints with strict JSON extraction.
package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"wx-todo-studio/core/internal/redact"
)

const (
	// DefaultOllamaBaseURL is the local Ollama API base URL.
	DefaultOllamaBaseURL = "http://127.0.0.1:11434"
	// DefaultDeepSeekBaseURL is the DeepSeek API base URL.
	DefaultDeepSeekBaseURL = "https://api.deepseek.com"
	// DefaultKeepAlive asks local Ollama to release VRAM shortly after a call.
	DefaultKeepAlive = "30s"
	maxResponseBytes = 2 << 20
)

var (
	// ErrMissingAPIKey indicates a cloud backend was called without a key.
	ErrMissingAPIKey = errors.New("llm: API key is not configured")
	// ErrInvalidResponse indicates the model response could not be parsed.
	ErrInvalidResponse = errors.New("llm: response did not contain valid task JSON")
	// ErrMalformedResponse indicates structurally malformed task objects in an
	// otherwise valid JSON response (retryable; preserves watermark on failure).
	ErrMalformedResponse = fmt.Errorf("%w: malformed task objects", ErrInvalidResponse)
	// ErrTruncatedResponse indicates the model stopped on a length/finish_reason
	// limit before emitting complete JSON (retryable; preserves watermark).
	ErrTruncatedResponse = fmt.Errorf("%w: response truncated", ErrInvalidResponse)
	// ErrVisionUnsupported indicates the configured chat model rejected attached
	// image/multimodal input. It is non-retryable: callers must preserve the
	// session watermark and surface a user-actionable hint instead of silently
	// retrying without images.
	ErrVisionUnsupported = errors.New("llm: model does not support image input")
)

// VisionUnsupportedError wraps ErrVisionUnsupported with non-sensitive
// protocol metadata (never response bodies, image bytes or keys).
type VisionUnsupportedError struct {
	Backend    string
	StatusCode int
}

func (e *VisionUnsupportedError) Error() string {
	return fmt.Sprintf("llm: %s model does not support image input (HTTP %d)", e.Backend, e.StatusCode)
}

// Unwrap makes errors.Is(err, ErrVisionUnsupported) match.
func (e *VisionUnsupportedError) Unwrap() error { return ErrVisionUnsupported }

// HTTPStatusError reports a non-2xx HTTP response without exposing response
// bodies (which could echo chat content or secrets). bodyHint is bounded and
// only used for protocol negotiation (e.g. max_tokens fallback).
type HTTPStatusError struct {
	Backend    string
	StatusCode int
	bodyHint   string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("llm: %s returned HTTP %d", e.Backend, e.StatusCode)
}

// Settings configures a Client.
type Settings struct {
	Backend        string        // ollama | deepseek | openai_compatible
	BaseURL        string        // optional; backend defaults apply
	Model          string        // optional; backend defaults apply
	VisionModel    string        // optional; used by ExtractFromImage (falls back to Model)
	APIKey         string        // never logged or echoed
	KeepAlive      string        // Ollama keep_alive, default 30s
	Timeout        time.Duration // per-attempt timeout, default 90s
	MaxConcurrency int           // 0 = 1 for Ollama, 4 for cloud
	MaxAttempts    int           // <=0 default 3 attempts (1 + 2 retries)
	Temperature    float64       // used when >0, else 0.1
}

// OpenTaskRef describes one active same-session todo offered to the model so
// it can append progress/details via updates instead of creating duplicates.
type OpenTaskRef struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	DetailPreview string `json:"detail_preview,omitempty"`
	Deadline      string `json:"deadline,omitempty"`
}

// ExtractRequest bundles one conversation digest and existing task context.
type ExtractRequest struct {
	Digest             string
	ExistingOpenTitles []string
	DoneTitles         []string
	// SessionOpenTasks optionally lists up to 8 active undone tasks from the
	// same source_talker, enabling context-aware updates.
	SessionOpenTasks []OpenTaskRef
	Now              time.Time
	// Strictness selects extraction prompt guidance: strict | balanced | relaxed
	// (empty defaults to balanced).
	Strictness string
	// Group ownership attribution context (populated for group chats only):
	// IsGroup marks group sessions, SelfNames lists human-readable aliases for
	// the signed-in account, and the counts summarize the current digest batch.
	IsGroup      bool
	SelfNames    []string
	SelfMsgCount int
	AtSelfCount  int
	AtAllCount   int
	// UpdatesOnly restricts the model to appending updates to the provided
	// open tasks (used by mention_only_sessions without any self signal).
	UpdatesOnly bool
	// SelfRoleProfile is optional non-secret user background rendered only in
	// the user prompt background-data block (never in ownership rules).
	SelfRoleProfile string
	// ContextProfile bounds prompt context; the client always overrides it
	// with the profile of its normalized backend.
	ContextProfile ContextProfile
	// Images optionally attaches native multimodal images to specific digest
	// lines. Each image ID ("img_1".."img_k") must match a "[附图 img_k]"
	// marker in Digest; LineNum is the 1-based #N digest line number.
	Images []DigestImage
	// FeedbackExamples carries same-chat negative examples ranked by the
	// pipeline. The client applies the profile budget/degradation and only
	// renders examples that fit.
	FeedbackExamples []FeedbackExample
}

// ImageExtractRequest bundles one WeChat image message for multimodal vision
// task extraction.
type ImageExtractRequest struct {
	SessionName string
	SenderName  string
	TimeISO     string
	MIMEType    string
	ImageBase64 string
	Strictness  string
	Now         time.Time
	// Model optionally overrides the configured vision model.
	Model string
	// Group ownership context (populated for group chats only).
	IsGroup         bool
	SelfNames       []string
	IsSelf          bool
	AtSelf          bool
	AtAll           bool
	HasOtherMention bool
}

// TaskSuggestion is one extracted candidate to-do. Ownership/Anchor/Support
// are compact evidence fields used by the deterministic Go verification gate
// (omitempty keeps legacy extractor payloads compatible).
type TaskSuggestion struct {
	Title     string `json:"title"`
	Detail    string `json:"detail"`
	Deadline  string `json:"deadline"`
	Priority  string `json:"priority"`
	Ownership string `json:"ownership,omitempty"` // "self" | "other"
	Anchor    int    `json:"anchor,omitempty"`    // 1-based digest line number
	Support   []int  `json:"support,omitempty"`   // up to 2 supporting line numbers
	// Reason is a short optional model self-check note (<=120 runes) kept only
	// for diagnostics/eval; it is never persisted, returned to the UI or logged.
	Reason string `json:"reason,omitempty"`
	// AnchorSet distinguishes an explicitly provided JSON anchor (including
	// 0/null/negative) from a truly omitted field. AnchorInvalid marks explicit
	// null/non-integer/negative/zero anchors instead of clamping them to 0.
	AnchorSet     bool `json:"-"`
	AnchorInvalid bool `json:"-"`
}

// UnmarshalJSON tracks anchor field presence/validity explicitly.
func (t *TaskSuggestion) UnmarshalJSON(data []byte) error {
	type plain TaskSuggestion
	var aux struct {
		*plain
		AnchorRaw json.RawMessage `json:"anchor"`
	}
	aux.plain = (*plain)(t)
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	t.Anchor, t.AnchorSet, t.AnchorInvalid = decodeAnchorRaw(aux.AnchorRaw)
	return nil
}

func decodeAnchorRaw(raw json.RawMessage) (int, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false, false
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return 0, true, true
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return 0, true, true
	}
	return n, true, n <= 0
}

// TaskUpdate is one LLM-requested append/update to an existing same-session
// todo. Empty Deadline/Priority mean "leave unchanged".
type TaskUpdate struct {
	TaskID       string `json:"task_id"`
	AppendDetail string `json:"append_detail"`
	Deadline     string `json:"deadline"`
	Priority     string `json:"priority"`
	Anchor       int    `json:"anchor,omitempty"` // 1-based digest line number
	// AnchorSet/AnchorInvalid mirror TaskSuggestion's explicit presence gate.
	AnchorSet     bool `json:"-"`
	AnchorInvalid bool `json:"-"`
}

// UnmarshalJSON tracks anchor field presence/validity explicitly.
func (u *TaskUpdate) UnmarshalJSON(data []byte) error {
	type plain TaskUpdate
	var aux struct {
		*plain
		AnchorRaw json.RawMessage `json:"anchor"`
	}
	aux.plain = (*plain)(u)
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	u.Anchor, u.AnchorSet, u.AnchorInvalid = decodeAnchorRaw(aux.AnchorRaw)
	return nil
}

// ExtractResponse is the structured extraction result. It stays backward
// compatible with legacy {"tasks":[...]} payloads (Updates and ImageNotes may
// be empty).
type ExtractResponse struct {
	Tasks            []TaskSuggestion  `json:"tasks"`
	Updates          []TaskUpdate      `json:"updates,omitempty"`
	ImageNotes       []ImageNote       `json:"image_notes,omitempty"`
	RenderedFeedback []FeedbackExample `json:"-"`
}

// ExtractResult is an alias for ExtractResponse used by the multimodal
// image-notes contract.
type ExtractResult = ExtractResponse

// Client is a bounded-concurrency unified LLM client.
type Client struct {
	backend     string
	baseURL     string
	model       string
	visionModel string
	apiKey      string
	keepAlive   string
	timeout     time.Duration
	maxAttempts int
	temperature float64
	httpClient  *http.Client
	sem         chan struct{}
	chatURL     string
	tagsURL     string
	modelsURL   string
}

// NormalizeChatURL returns the OpenAI-compatible chat completions endpoint URL.
func NormalizeChatURL(base string) string {
	b := strings.TrimSpace(base)
	if b == "" {
		return ""
	}
	b = strings.TrimRight(b, "/")
	if strings.HasSuffix(b, "/chat/completions") {
		return b
	}
	if strings.HasSuffix(b, "/v1") {
		return b + "/chat/completions"
	}
	return b + "/v1/chat/completions"
}

func normalizeModelsURL(base string) string {
	b := strings.TrimSpace(base)
	if b == "" {
		return ""
	}
	b = strings.TrimRight(b, "/")
	b = strings.TrimSuffix(b, "/chat/completions")
	if strings.HasSuffix(b, "/v1") || strings.HasSuffix(b, "/api/chat") {
		if strings.HasSuffix(b, "/api/chat") {
			return strings.TrimSuffix(b, "/api/chat") + "/api/tags"
		}
		return b + "/models"
	}
	return b + "/v1/models"
}

func normalizeBackend(b string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(b)) {
	case "", "ollama", "local_ollama":
		return "ollama", nil
	case "deepseek":
		return "deepseek", nil
	case "openai_compatible", "local_openai", "openai":
		return "openai_compatible", nil
	default:
		return "", fmt.Errorf("llm: unsupported backend %q", b)
	}
}

// NewClient validates settings and constructs a Client.
func NewClient(s Settings) (*Client, error) {
	backend, err := normalizeBackend(s.Backend)
	if err != nil {
		return nil, err
	}
	base := strings.TrimRight(strings.TrimSpace(s.BaseURL), "/")
	model := strings.TrimSpace(s.Model)
	switch backend {
	case "ollama":
		if base == "" {
			base = DefaultOllamaBaseURL
		}
		if model == "" {
			model = "qwen2.5:7b"
		}
	case "deepseek":
		if base == "" {
			base = DefaultDeepSeekBaseURL
		}
		if model == "" {
			model = "deepseek-chat"
		}
	case "openai_compatible":
		if base == "" {
			return nil, fmt.Errorf("llm: base_url is required for openai_compatible")
		}
		if model == "" {
			return nil, fmt.Errorf("llm: model is required for openai_compatible")
		}
	}
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		return nil, fmt.Errorf("llm: base_url must start with http:// or https://")
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	conc := s.MaxConcurrency
	if conc <= 0 {
		if backend == "ollama" {
			conc = 1
		} else {
			conc = 4
		}
	}
	attempts := s.MaxAttempts
	if attempts <= 0 {
		attempts = 3
	}
	keepAlive := strings.TrimSpace(s.KeepAlive)
	if keepAlive == "" {
		keepAlive = DefaultKeepAlive
	}
	temp := s.Temperature
	if temp <= 0 {
		temp = 0.1
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if backend == "ollama" {
		// Never route local Ollama traffic through corporate/system proxies.
		transport.Proxy = nil
	}
	c := &Client{
		backend:     backend,
		baseURL:     base,
		model:       model,
		visionModel: strings.TrimSpace(s.VisionModel),
		apiKey:      strings.TrimSpace(s.APIKey),
		keepAlive:   keepAlive,
		timeout:     timeout,
		maxAttempts: attempts,
		temperature: temp,
		httpClient:  &http.Client{Transport: transport},
		sem:         make(chan struct{}, conc),
	}
	if backend == "ollama" {
		c.chatURL = base + "/api/chat"
		c.tagsURL = base + "/api/tags"
	} else {
		c.chatURL = NormalizeChatURL(base)
		c.modelsURL = normalizeModelsURL(base)
	}
	return c, nil
}

// Close releases idle HTTP connections.
func (c *Client) Close() {
	if c != nil && c.httpClient != nil {
		c.httpClient.CloseIdleConnections()
	}
}

// Backend returns the normalized backend name.
func (c *Client) Backend() string { return c.backend }

// Model returns the effective model name.
func (c *Client) Model() string { return c.model }

// EffectiveVisionModel returns the vision model override when set, otherwise
// the configured chat model.
func (c *Client) EffectiveVisionModel() string {
	if strings.TrimSpace(c.visionModel) != "" {
		return strings.TrimSpace(c.visionModel)
	}
	return c.model
}

// MaxConcurrency returns the configured concurrency bound.
func (c *Client) MaxConcurrency() int { return cap(c.sem) }

// ExtractTasks sends one digest to the configured backend and parses the
// suggested tasks. Concurrency is bounded by the client semaphore.
func (c *Client) ExtractTasks(ctx context.Context, req ExtractRequest) ([]TaskSuggestion, error) {
	resp, err := c.ExtractTasksWithUpdates(ctx, req)
	if err != nil {
		return nil, err
	}
	return resp.Tasks, nil
}

// ExtractTasksWithUpdates sends one digest and parses both new tasks and
// same-session updates. Concurrency is bounded by the client semaphore.
func (c *Client) ExtractTasksWithUpdates(ctx context.Context, req ExtractRequest) (ExtractResponse, error) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return ExtractResponse{}, ctx.Err()
	}
	defer func() { <-c.sem }()

	if c.backend == "deepseek" && c.apiKey == "" {
		return ExtractResponse{}, ErrMissingAPIKey
	}
	req.ContextProfile = resolveExtractProfile(c.backend, c.model, req.ContextProfile)
	baseReq := req
	baseReq.FeedbackExamples = nil
	baseSystem := SystemPromptFor(req.Strictness)
	baseUser := BuildUserPrompt(baseReq)
	finalSystem := baseSystem
	finalUser := baseUser
	rendered := make([]FeedbackExample, 0)
	if len(req.FeedbackExamples) > 0 && len(req.Images) == 0 {
		if selected, block := selectFeedbackExamples(req.FeedbackExamples, req.ContextProfile, baseSystem, baseUser); len(selected) > 0 && block != "" {
			rendered = selected
			finalSystem = baseSystem + "\n\n" + FeedbackGuardPrompt
			withFeedback := req
			withFeedback.FeedbackExamples = selected
			finalUser = BuildUserPrompt(withFeedback)
		}
	}
	images := req.Images
	resp, err := c.doExtract(ctx, len(images) > 0, func(tokenField string) any {
		if len(images) > 0 {
			return c.buildNativeImageChatPayload(finalSystem, finalUser, tokenField, images)
		}
		return c.buildChatPayload(finalSystem, finalUser, tokenField)
	})
	if err != nil {
		return ExtractResponse{}, err
	}
	resp.RenderedFeedback = rendered
	return resp, nil
}

// Extract is an alias for ExtractTasksWithUpdates.
func (c *Client) Extract(ctx context.Context, req ExtractRequest) (ExtractResponse, error) {
	return c.ExtractTasksWithUpdates(ctx, req)
}

// ExtractWithUpdates is an alias for ExtractTasksWithUpdates.
func (c *Client) ExtractWithUpdates(ctx context.Context, req ExtractRequest) (ExtractResponse, error) {
	return c.ExtractTasksWithUpdates(ctx, req)
}

// ExtractFromImage sends one WeChat image (base64) to the multimodal backend
// and parses suggested tasks. Concurrency is bounded by the client semaphore.
func (c *Client) ExtractFromImage(ctx context.Context, req ImageExtractRequest) ([]TaskSuggestion, error) {
	if strings.TrimSpace(req.ImageBase64) == "" {
		return nil, errors.New("llm: image payload is empty")
	}
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.sem }()

	if c.backend == "deepseek" && c.apiKey == "" {
		return nil, ErrMissingAPIKey
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = c.EffectiveVisionModel()
	}
	mime := strings.TrimSpace(req.MIMEType)
	if mime == "" {
		mime = "image/jpeg"
	}
	system := SystemPromptFor(req.Strictness)
	user := BuildImageUserPrompt(req)
	resp, err := c.doExtract(ctx, true, func(tokenField string) any {
		return c.buildImageChatPayload(model, mime, system, user, req.ImageBase64, tokenField)
	})
	if err != nil {
		return nil, err
	}
	return resp.Tasks, nil
}

type chatPayloadBuilder func(tokenField string) any

func (c *Client) doExtract(ctx context.Context, imagesAttached bool, build chatPayloadBuilder) (ExtractResponse, error) {
	tokenField := "max_tokens"
	if c.backend == "ollama" {
		tokenField = ""
	}
	triedCompletion := false
	var lastErr error
	for attempt := 1; attempt <= c.maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return ExtractResponse{}, err
		}
		content, finishReason, err := c.doChat(ctx, build(tokenField))
		if err != nil {
			if c.backend != "ollama" && tokenField == "max_tokens" && !triedCompletion && isMaxCompletionTokensRejection(err) {
				// Endpoint rejects max_tokens and asks for max_completion_tokens:
				// retry with the alternate field ONLY (never send both) without
				// consuming the retry budget.
				tokenField = "max_completion_tokens"
				triedCompletion = true
				attempt--
				continue
			}
			if imagesAttached {
				err = classifyImageUnsupported(err)
			}
			lastErr = err
			if !isRetryable(ctx, err) || attempt == c.maxAttempts {
				break
			}
		} else if isTruncatedFinishReason(finishReason) {
			// Never treat a truncated response as an empty task list.
			lastErr = ErrTruncatedResponse
			if attempt == c.maxAttempts {
				break
			}
		} else {
			resp, perr := ParseExtractResponse(content)
			if perr == nil {
				return resp, nil
			}
			lastErr = perr
			// Malformed/truncated JSON is retried within the bounded attempts.
			retry := errors.Is(perr, ErrMalformedResponse) || errors.Is(perr, ErrInvalidResponse)
			if !retry || attempt == c.maxAttempts {
				break
			}
		}
		delay := time.Duration(150*attempt*attempt) * time.Millisecond
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ExtractResponse{}, ctx.Err()
		case <-timer.C:
		}
	}
	if lastErr == nil {
		lastErr = ErrInvalidResponse
	}
	return ExtractResponse{}, lastErr
}

func isTruncatedFinishReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "length", "max_tokens", "max_output_tokens":
		return true
	default:
		return false
	}
}

func isMaxCompletionTokensRejection(err error) bool {
	var se *HTTPStatusError
	if !errors.As(err, &se) {
		return false
	}
	if se.StatusCode != 400 && se.StatusCode != 422 {
		return false
	}
	return strings.Contains(strings.ToLower(se.bodyHint), "max_completion_tokens")
}

func ollamaTaskFormat() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"tasks": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"title":     map[string]any{"type": "string"},
						"detail":    map[string]any{"type": "string"},
						"deadline":  map[string]any{"type": "string"},
						"priority":  map[string]any{"type": "string", "enum": []string{"high", "normal", "low"}},
						"ownership": map[string]any{"type": "string", "enum": []string{"self", "other"}},
						"anchor":    map[string]any{"type": "integer"},
						"support":   map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
						"reason":    map[string]any{"type": "string"},
					},
					"required": []string{"title", "detail", "deadline", "priority"},
				},
			},
			"updates": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"task_id":       map[string]any{"type": "string"},
						"append_detail": map[string]any{"type": "string"},
						"deadline":      map[string]any{"type": "string"},
						"priority":      map[string]any{"type": "string"},
						"anchor":        map[string]any{"type": "integer"},
					},
					"required": []string{"task_id", "append_detail", "deadline", "priority"},
				},
			},
			"image_notes": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"image_id": map[string]any{"type": "string"},
						"kind": map[string]any{"type": "string", "enum": []string{
							ImageNoteNotice, ImageNoteBlocker, ImageNoteDemo, ImageNoteErrorOnly, ImageNoteCodeOnly,
						}},
						"fact": map[string]any{"type": "string"},
					},
					"required": []string{"image_id", "kind"},
				},
			},
		},
		"required": []string{"tasks"},
	}
}

func (c *Client) buildChatPayload(system, user, tokenField string) any {
	messages := []map[string]string{
		{"role": "system", "content": system},
		{"role": "user", "content": user},
	}
	if c.backend == "ollama" {
		return map[string]any{
			"model":      c.model,
			"stream":     false,
			"keep_alive": c.keepAlive,
			"format":     ollamaTaskFormat(),
			"options": map[string]any{
				"temperature": c.temperature,
				"num_predict": OllamaNumPredict,
				"num_ctx":     OllamaNumCtx,
			},
			"messages": messages,
		}
	}
	if tokenField != "max_completion_tokens" {
		tokenField = "max_tokens"
	}
	profile := ContextProfileFor(c.backend)
	return map[string]any{
		"model":           c.model,
		"temperature":     c.temperature,
		tokenField:        profile.MaxOutputTokens,
		"response_format": map[string]any{"type": "json_object"},
		"messages":        messages,
	}
}

func (c *Client) buildImageChatPayload(model, mime, system, user, imageBase64, tokenField string) any {
	if c.backend == "ollama" {
		return map[string]any{
			"model":      model,
			"stream":     false,
			"keep_alive": c.keepAlive,
			"format":     ollamaTaskFormat(),
			"options": map[string]any{
				"temperature": c.temperature,
				"num_predict": OllamaNumPredict,
				"num_ctx":     OllamaNumCtx,
			},
			"messages": []map[string]any{
				{"role": "system", "content": system},
				{"role": "user", "content": user, "images": []string{imageBase64}},
			},
		}
	}
	dataURL := "data:" + mime + ";base64," + imageBase64
	if tokenField != "max_completion_tokens" {
		tokenField = "max_tokens"
	}
	profile := ContextProfileFor(c.backend)
	return map[string]any{
		"model":           model,
		"temperature":     c.temperature,
		tokenField:        profile.MaxOutputTokens,
		"response_format": map[string]any{"type": "json_object"},
		"messages": []map[string]any{
			{"role": "system", "content": system},
			{"role": "user", "content": []map[string]any{
				{"type": "text", "text": user},
				{"type": "image_url", "image_url": map[string]any{"url": dataURL}},
			}},
		},
	}
}

func (c *Client) buildNativeImageChatPayload(system, user, tokenField string, images []DigestImage) any {
	if c.backend == "ollama" {
		// Defensive fallback only: routing never selects native mode for ollama.
		b64 := make([]string, 0, len(images))
		for _, img := range images {
			b64 = append(b64, base64.StdEncoding.EncodeToString(img.Data))
		}
		return map[string]any{
			"model":      c.model,
			"stream":     false,
			"keep_alive": c.keepAlive,
			"format":     ollamaTaskFormat(),
			"options": map[string]any{
				"temperature": c.temperature,
				"num_predict": OllamaNumPredict,
				"num_ctx":     OllamaNumCtx,
			},
			"messages": []map[string]any{
				{"role": "system", "content": system},
				{"role": "user", "content": user, "images": b64},
			},
		}
	}
	if tokenField != "max_completion_tokens" {
		tokenField = "max_tokens"
	}
	profile := ContextProfileFor(c.backend)
	parts := make([]map[string]any, 0, 1+len(images)*2)
	parts = append(parts, map[string]any{"type": "text", "text": user})
	for _, img := range images {
		mime := strings.TrimSpace(img.MIMEType)
		if mime == "" {
			mime = "image/jpeg"
		}
		parts = append(parts, map[string]any{
			"type": "text",
			"text": ImageAnchorMarker(img.ID, img.LineNum),
		})
		parts = append(parts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(img.Data)},
		})
	}
	return map[string]any{
		"model":           c.model,
		"temperature":     c.temperature,
		tokenField:        profile.MaxOutputTokens,
		"response_format": map[string]any{"type": "json_object"},
		"messages": []map[string]any{
			{"role": "system", "content": system},
			{"role": "user", "content": parts},
		},
	}
}

func (c *Client) doChat(ctx context.Context, payload any) (string, string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", "", errors.New("llm: encode request failed")
	}
	content, err := c.doJSON(ctx, http.MethodPost, c.chatURL, data)
	if err != nil {
		return "", "", err
	}
	if c.backend == "ollama" {
		var resp struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			Response   string `json:"response"`
			DoneReason string `json:"done_reason"`
		}
		if err := json.Unmarshal(content, &resp); err != nil {
			return "", "", errors.New("llm: decode ollama response failed")
		}
		if resp.Message.Content != "" {
			return resp.Message.Content, resp.DoneReason, nil
		}
		return resp.Response, resp.DoneReason, nil
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(content, &resp); err != nil {
		return "", "", errors.New("llm: decode chat response failed")
	}
	if len(resp.Choices) == 0 {
		return "", "", ErrInvalidResponse
	}
	return resp.Choices[0].Message.Content, resp.Choices[0].FinishReason, nil
}

func (c *Client) doJSON(ctx context.Context, method, url string, body []byte) ([]byte, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequestWithContext(attemptCtx, method, url, reader)
	if err != nil {
		return nil, errors.New("llm: build request failed")
	}
	if body != nil {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	// Never send cloud API credentials to a local Ollama endpoint (a local
	// process could bind the loopback port or base URL could be misconfigured).
	if c.apiKey != "" && c.backend != "ollama" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		// Never include request headers in errors.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(attemptCtx.Err(), context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New("llm: request failed (network error)")
	}
	defer resp.Body.Close()
	limited := io.LimitReader(resp.Body, maxResponseBytes+1)
	respBody, readErr := io.ReadAll(limited)
	if readErr != nil {
		if errors.Is(readErr, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, errors.New("llm: read response failed")
	}
	if len(respBody) > maxResponseBytes {
		return nil, errors.New("llm: response too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		hint := respBody
		if len(hint) > 4096 {
			hint = hint[:4096]
		}
		return nil, &HTTPStatusError{Backend: c.backend, StatusCode: resp.StatusCode, bodyHint: string(hint)}
	}
	return respBody, nil
}

// classifyImageUnsupported converts a 400/422 response that explicitly says
// the model cannot accept image/vision/multimodal input into a non-retryable
// VisionUnsupportedError. Payload-size, corrupt-image, rate-limit and
// ambiguous failures stay as their original errors.
func classifyImageUnsupported(err error) error {
	if err == nil || errors.Is(err, ErrVisionUnsupported) {
		return err
	}
	var se *HTTPStatusError
	if !errors.As(err, &se) {
		return err
	}
	if se.StatusCode != http.StatusBadRequest && se.StatusCode != http.StatusUnprocessableEntity {
		return err
	}
	if !bodyIndicatesVisionUnsupported(se.bodyHint) {
		return err
	}
	return &VisionUnsupportedError{Backend: se.Backend, StatusCode: se.StatusCode}
}

func bodyIndicatesVisionUnsupported(body string) bool {
	lower := strings.ToLower(strings.TrimSpace(body))
	if lower == "" {
		return false
	}
	// Explicit non-vision failures must keep their own classification.
	for _, excluded := range []string{
		"too large", "payload", "entity too large", "context length", "context_length",
		"maximum context", "too many tokens", "token limit", "rate limit", "rate_limit",
		"quota", "corrupt", "invalid base64", "base64", "malformed image", "image format",
		"failed to decode", "decode image", "image decode",
		"invalid data url", "invalid data:url",
	} {
		if strings.Contains(lower, excluded) {
			return false
		}
	}
	// Image size/dimension/resolution/aspect/format/pixel failures are image
	// validation errors, never model-capability denials. Use token boundaries so
	// e.g. "information" never matches "format".
	for _, token := range []string{
		"size", "sizes", "dimension", "dimensions", "resolution", "resolutions",
		"aspect", "larger", "width", "height", "pixel", "pixels", "format", "formats",
	} {
		if containsWordToken(lower, token) {
			return false
		}
	}
	for _, sig := range []string{
		"does not support image", "doesn't support image", "does not support images", "doesn't support images",
		"not support image", "not support images", "image input is not supported", "image input not supported",
		"images are not supported", "image is not supported", "image_url is not supported", "image_url not supported",
		"does not support vision", "doesn't support vision", "not support vision", "vision is not supported", "vision not supported",
		"does not support multimodal", "doesn't support multimodal", "not support multimodal",
		"multimodal is not supported", "multimodal not supported",
		"unsupported content type", "content must be a string",
		"unknown variant `image_url`", "unknown variant \"image_url\"", "unknown variant image_url",
		"unsupported image_url", "image_url unsupported",
		"only supports text", "text-only model", "not a vision model", "no vision support",
		"not a multimodal model", "model is not multimodal",
		"only supported by certain models", "image_url is only supported",
	} {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	if strings.Contains(lower, "invalid content type") && (strings.Contains(lower, "image") || strings.Contains(lower, "vision")) {
		return true
	}
	if strings.Contains(lower, "image") || strings.Contains(lower, "vision") || strings.Contains(lower, "multimodal") {
		for _, verb := range []string{
			"does not support", "doesn't support", "not supported", "unsupported",
			"not support", "does not accept", "doesn't accept", "cannot accept", "can't accept",
			"cannot process", "can't process", "does not handle", "cannot handle",
		} {
			if strings.Contains(lower, verb) {
				return true
			}
		}
	}
	if strings.Contains(lower, "image_url") && (strings.Contains(lower, "unknown") || strings.Contains(lower, "unexpected") || strings.Contains(lower, "invalid type") || strings.Contains(lower, "expected a string") || strings.Contains(lower, "expected string")) {
		return true
	}
	if strings.Contains(lower, "expected a string") && (strings.Contains(lower, "content") || strings.Contains(lower, "message")) {
		return true
	}
	return false
}

// containsWordToken reports whether s contains tok delimited by non-alphanumeric
// boundaries (ASCII letters/digits), avoiding false matches like "information"
// for "format".
func containsWordToken(s, tok string) bool {
	if tok == "" || s == "" {
		return false
	}
	isAlnum := func(b byte) bool {
		return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
	}
	from := 0
	for {
		idx := strings.Index(s[from:], tok)
		if idx < 0 {
			return false
		}
		idx += from
		end := idx + len(tok)
		leftOK := idx == 0 || !isAlnum(s[idx-1])
		rightOK := end == len(s) || !isAlnum(s[end])
		if leftOK && rightOK {
			return true
		}
		from = idx + 1
	}
}

func isRetryable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, ErrVisionUnsupported) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var se *HTTPStatusError
	if errors.As(err, &se) {
		switch se.StatusCode {
		case 408, 425, 429, 500, 502, 503, 504:
			return true
		}
		return false
	}
	// Network-level failures (generic) are retried.
	msg := err.Error()
	return strings.Contains(msg, "network error") || strings.Contains(msg, "timeout")
}

// TestConnection performs a lightweight backend health check. It tries the
// backend's model/tags endpoint first and falls back to a minimal chat request
// if that endpoint is absent (404/405).
func (c *Client) TestConnection(ctx context.Context) error {
	if c.backend == "deepseek" && c.apiKey == "" {
		return ErrMissingAPIKey
	}
	var checkURL string
	if c.backend == "ollama" {
		checkURL = c.tagsURL
	} else {
		checkURL = c.modelsURL
	}
	_, err := c.doJSON(ctx, http.MethodGet, checkURL, nil)
	if err == nil {
		return nil
	}
	var se *HTTPStatusError
	if !errors.As(err, &se) || (se.StatusCode != 404 && se.StatusCode != 405) {
		return err
	}
	// Fallback: minimal chat completion request (good for mock/proxy servers
	// that only implement the chat endpoint).
	var fallbackURL string
	var body any
	if c.backend == "ollama" {
		fallbackURL = c.chatURL
		body = map[string]any{
			"model":      c.model,
			"stream":     false,
			"keep_alive": c.keepAlive,
			"messages":   []map[string]string{{"role": "user", "content": "ping"}},
			"options":    map[string]any{"num_predict": 1},
		}
	} else {
		fallbackURL = c.chatURL
		body = map[string]any{
			"model":      c.model,
			"max_tokens": 1,
			"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return errors.New("llm: encode test request failed")
	}
	if _, err := c.doJSON(ctx, http.MethodPost, fallbackURL, data); err != nil {
		return err
	}
	return nil
}

// StripThinking removes  thinking...</think> blocks (including nested or
// unclosed reasoning blocks) and surrounding whitespace.
func StripThinking(raw string) string {
	s := raw
	for {
		lower := strings.ToLower(s)
		start := strings.Index(lower, "<think>")
		if start < 0 {
			// Handle stray closing tag prefixes conservatively.
			end := strings.Index(lower, "</think>")
			if end >= 0 {
				s = s[end+len("</think>"):]
				continue
			}
			break
		}
		end := strings.Index(lower[start:], "</think>")
		if end < 0 {
			// Unclosed reasoning block: drop everything from <think> onward.
			s = s[:start]
			break
		}
		end += start + len("</think>")
		s = s[:start] + s[end:]
	}
	return strings.TrimSpace(s)
}

var trailingCommaRe = regexp.MustCompile(`,\s*([}\]])`)

// ParseTasks extracts and defensively repairs task JSON from model output.
// Accepts {"tasks":[...]} objects, {"tasks":[...],"updates":[...]} objects,
// bare arrays of task objects, fenced JSON, and common LLM drift.
func ParseTasks(raw string) ([]TaskSuggestion, error) {
	resp, err := ParseExtractResponse(raw)
	if err != nil {
		return nil, err
	}
	if resp.Tasks == nil {
		return []TaskSuggestion{}, nil
	}
	return resp.Tasks, nil
}

// ParseExtractResponse extracts and defensively repairs both tasks and
// updates from model output, staying backward compatible with legacy
// {"tasks":[...]} payloads.
func ParseExtractResponse(raw string) (ExtractResponse, error) {
	text := StripThinking(raw)
	if text == "" {
		return ExtractResponse{}, ErrInvalidResponse
	}
	text = stripCodeFence(text)
	if resp, err := tryParseExtractJSON(text); err == nil {
		return resp, nil
	} else if errors.Is(err, ErrMalformedResponse) {
		return ExtractResponse{}, err
	}
	// Extract the first balanced JSON object/array from surrounding prose.
	if candidate, ok := extractBalancedJSON(text); ok {
		if resp, err := tryParseExtractJSON(candidate); err == nil {
			return resp, nil
		} else if errors.Is(err, ErrMalformedResponse) {
			return ExtractResponse{}, err
		}
		candidate2 := repairJSON(candidate)
		if resp, err := tryParseExtractJSON(candidate2); err == nil {
			return resp, nil
		} else if errors.Is(err, ErrMalformedResponse) {
			return ExtractResponse{}, err
		}
	}
	// Repair the whole text as a last resort.
	if resp, err := tryParseExtractJSON(repairJSON(text)); err == nil {
		return resp, nil
	} else if errors.Is(err, ErrMalformedResponse) {
		return ExtractResponse{}, err
	}
	return ExtractResponse{}, ErrInvalidResponse
}

func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		// A fence may appear after prose; take the first fenced block if it
		// contains JSON and the outer text does not look like JSON.
		if idx := strings.Index(s, "```"); idx > 0 {
			rest := s[idx:]
			if inner, ok := extractFence(rest); ok {
				trimmed := strings.TrimSpace(s)
				if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
					return inner
				}
			}
		}
		return s
	}
	if inner, ok := extractFence(s); ok {
		return inner
	}
	return s
}

func extractFence(s string) (string, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "```")
	// Drop optional language tag line.
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		first := strings.TrimSpace(s[:nl])
		if first == "" || strings.EqualFold(first, "json") || strings.EqualFold(first, "javascript") || !strings.ContainsAny(first, "{[") {
			s = s[nl+1:]
		}
	}
	end := strings.Index(s, "```")
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(s[:end]), true
}

var errNotTaskJSON = errors.New("llm: not task json")

func tryParseExtractJSON(text string) (ExtractResponse, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return ExtractResponse{}, errNotTaskJSON
	}
	// Bare array of tasks.
	if strings.HasPrefix(text, "[") {
		var arr []TaskSuggestion
		if err := json.Unmarshal([]byte(text), &arr); err != nil {
			return ExtractResponse{}, errNotTaskJSON
		}
		if len(arr) > 0 && len(normalizeSuggestions(arr)) == 0 {
			return ExtractResponse{}, ErrMalformedResponse
		}
		return ExtractResponse{Tasks: normalizeSuggestions(arr), Updates: []TaskUpdate{}, ImageNotes: []ImageNote{}}, nil
	}
	if !strings.HasPrefix(text, "{") {
		return ExtractResponse{}, errNotTaskJSON
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		return ExtractResponse{}, errNotTaskJSON
	}
	rawTasks, hasTasks := fields["tasks"]
	rawUpdates, hasUpdates := fields["updates"]
	rawNotes, hasNotes := fields["image_notes"]
	if !hasTasks && !hasUpdates && !hasNotes {
		// Some models emit {"title": ...} directly for a single task.
		var single TaskSuggestion
		if err := json.Unmarshal([]byte(text), &single); err == nil && strings.TrimSpace(single.Title) != "" {
			return ExtractResponse{Tasks: normalizeSuggestions([]TaskSuggestion{single}), Updates: []TaskUpdate{}, ImageNotes: []ImageNote{}}, nil
		}
		return ExtractResponse{}, errNotTaskJSON
	}
	resp := ExtractResponse{Tasks: []TaskSuggestion{}, Updates: []TaskUpdate{}, ImageNotes: []ImageNote{}}
	if hasTasks {
		trimmed := bytes.TrimSpace(rawTasks)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var arr []TaskSuggestion
			if err := json.Unmarshal(trimmed, &arr); err == nil {
				if len(arr) > 0 {
					normalized := normalizeSuggestions(arr)
					if len(normalized) == 0 {
						// A non-empty tasks array whose objects lack a usable title
						// is a structural failure, distinct from {"tasks":[]}.
						return ExtractResponse{}, ErrMalformedResponse
					}
					resp.Tasks = normalized
				}
			} else {
				// {"tasks": {single object}} tolerance.
				var single TaskSuggestion
				if err := json.Unmarshal(trimmed, &single); err != nil || strings.TrimSpace(single.Title) == "" {
					return ExtractResponse{}, ErrMalformedResponse
				}
				resp.Tasks = normalizeSuggestions([]TaskSuggestion{single})
			}
		}
	}
	if hasUpdates {
		trimmed := bytes.TrimSpace(rawUpdates)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var updates []TaskUpdate
			if err := json.Unmarshal(trimmed, &updates); err != nil {
				return ExtractResponse{}, ErrMalformedResponse
			}
			resp.Updates = normalizeUpdates(updates)
		}
	}
	if hasNotes {
		trimmed := bytes.TrimSpace(rawNotes)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var notes []ImageNote
			if err := json.Unmarshal(trimmed, &notes); err != nil {
				var single ImageNote
				if serr := json.Unmarshal(trimmed, &single); serr != nil {
					return ExtractResponse{}, ErrMalformedResponse
				}
				notes = []ImageNote{single}
			}
			resp.ImageNotes = normalizeImageNotes(notes)
		}
	}
	return resp, nil
}

func normalizeImageNotes(in []ImageNote) []ImageNote {
	out := make([]ImageNote, 0, len(in))
	for _, n := range in {
		n.ImageID = NormalizeImageNoteID(n.ImageID)
		n.Kind = NormalizeImageNoteKind(n.Kind)
		if n.ImageID == "" || n.Kind == "" {
			continue
		}
		n.Fact = strings.Join(strings.Fields(scrubNormalizedField(strings.TrimSpace(n.Fact))), " ")
		if r := []rune(n.Fact); len(r) > 240 {
			n.Fact = string(r[:240])
		}
		out = append(out, n)
	}
	return out
}

// scrubNormalizedField applies secret/credential scrubbing BEFORE any rune
// truncation so a partially truncated code can never survive downstream.
func scrubNormalizedField(s string) string {
	s = summaryCredentialRe.ReplaceAllString(s, ImageSummaryCredentialPlaceholder)
	return redact.Scrub(s)
}

func normalizeUpdates(in []TaskUpdate) []TaskUpdate {
	out := make([]TaskUpdate, 0, len(in))
	for _, u := range in {
		u.TaskID = strings.TrimSpace(u.TaskID)
		if u.TaskID == "" {
			continue
		}
		u.AppendDetail = scrubNormalizedField(strings.TrimSpace(u.AppendDetail))
		if r := []rune(u.AppendDetail); len(r) > 500 {
			u.AppendDetail = string(r[:500])
		}
		u.Deadline = scrubNormalizedField(strings.TrimSpace(u.Deadline))
		if r := []rune(u.Deadline); len(r) > 80 {
			u.Deadline = string(r[:80])
		}
		switch strings.ToLower(strings.TrimSpace(u.Priority)) {
		case "high", "urgent":
			u.Priority = "high"
		case "low":
			u.Priority = "low"
		case "normal", "medium", "med":
			u.Priority = "normal"
		default:
			u.Priority = ""
		}
		if u.AppendDetail == "" && u.Deadline == "" && u.Priority == "" {
			continue
		}
		out = append(out, u)
	}
	return out
}

func normalizeSuggestions(in []TaskSuggestion) []TaskSuggestion {
	out := make([]TaskSuggestion, 0, len(in))
	for _, t := range in {
		t.Title = strings.Join(strings.Fields(scrubNormalizedField(strings.TrimSpace(t.Title))), " ")
		if t.Title == "" {
			continue
		}
		if len([]rune(t.Title)) > 120 {
			t.Title = string([]rune(t.Title)[:120])
		}
		t.Detail = scrubNormalizedField(strings.TrimSpace(t.Detail))
		if len([]rune(t.Detail)) > 600 {
			t.Detail = string([]rune(t.Detail)[:600])
		}
		t.Deadline = scrubNormalizedField(strings.TrimSpace(t.Deadline))
		if len([]rune(t.Deadline)) > 80 {
			t.Deadline = string([]rune(t.Deadline)[:80])
		}
		switch strings.ToLower(strings.TrimSpace(t.Priority)) {
		case "high", "urgent":
			t.Priority = "high"
		case "low":
			t.Priority = "low"
		default:
			t.Priority = "normal"
		}
		switch strings.ToLower(strings.TrimSpace(t.Ownership)) {
		case "self", "other":
			t.Ownership = strings.ToLower(strings.TrimSpace(t.Ownership))
		default:
			t.Ownership = ""
		}
		t.Reason = strings.Join(strings.Fields(strings.TrimSpace(t.Reason)), " ")
		if r := []rune(t.Reason); len(r) > 120 {
			t.Reason = string(r[:120])
		}
		if len(t.Support) > 0 {
			seen := make(map[int]struct{}, 2)
			clean := make([]int, 0, 2)
			for _, n := range t.Support {
				if n <= 0 {
					continue
				}
				if _, dup := seen[n]; dup {
					continue
				}
				seen[n] = struct{}{}
				clean = append(clean, n)
				if len(clean) >= 2 {
					break
				}
			}
			if len(clean) == 0 {
				t.Support = nil
			} else {
				t.Support = clean
			}
		}
		out = append(out, t)
	}
	return out
}

// stripJSONLineComments removes // comments outside JSON strings while
// preserving URL schemes such as https:// inside detail fields.
func stripJSONLineComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inStr, escaped := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inStr {
			b.WriteByte(ch)
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		if ch == '"' {
			inStr = true
			b.WriteByte(ch)
			continue
		}
		if ch == '/' && i+1 < len(s) && s[i+1] == '/' {
			i += 2
			for i < len(s) && s[i] != '\n' {
				i++
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func repairJSON(s string) string {
	r := strings.NewReplacer(
		"\u201c", "\"", "\u201d", "\"",
		"\u2018", "'", "\u2019", "'",
	)
	s = r.Replace(s)
	s = stripJSONLineComments(s)
	s = trailingCommaRe.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

// extractBalancedJSON finds the first balanced {...} or [...] block, ignoring
// braces inside quoted strings.
func extractBalancedJSON(s string) (string, bool) {
	start := -1
	var open, close byte
	for i := 0; i < len(s); i++ {
		if s[i] == '{' || s[i] == '[' {
			start = i
			open = s[i]
			if open == '{' {
				close = '}'
			} else {
				close = ']'
			}
			break
		}
	}
	if start < 0 {
		return "", false
	}
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			if ch == '\\' {
				escaped = true
				continue
			}
			if ch == '"' {
				inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				block := s[start : i+1]
				if (open == '{' && ch == '}') || (open == '[' && ch == ']') {
					return block, true
				}
				_ = close
				return "", false
			}
		}
	}
	return "", false
}
