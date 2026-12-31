package llm

import "strings"

// ContextProfile bounds digest rendering, prompt context and generation for
// one backend family. Wide profiles are used for cloud OpenAI-compatible /
// DeepSeek endpoints; the conservative profile preserves the local Ollama
// context budget.
type ContextProfile struct {
	Backend              string `json:"-"`
	MaxLines             int    `json:"max_lines"`
	MaxRunes             int    `json:"max_runes"`
	MaxLineRunes         int    `json:"max_line_runes"`
	PreWatermarkLines    int    `json:"pre_watermark_lines"`
	MaxSessionOpenTasks  int    `json:"max_session_open_tasks"`
	DetailPreviewRunes   int    `json:"detail_preview_runes"`
	MaxPromptDigestRunes int    `json:"max_prompt_digest_runes"`
	MaxOutputTokens      int    `json:"max_output_tokens"`

	// Dismiss-feedback budget and prompt caps. MaxContextTokens baselines the
	// byte-level upper-bound budget for the whole request; a zero value means
	// the model window is unknown and feedback injection is skipped.
	MaxContextTokens        int `json:"max_context_tokens"`
	SafetyMarginTokens      int `json:"safety_margin_tokens"`
	MaxFeedbackExamples     int `json:"max_feedback_examples"`
	MaxFeedbackRunes        int `json:"max_feedback_runes"`
	MaxFeedbackTitleRunes   int `json:"max_feedback_title_runes"`
	MaxFeedbackReasonRunes  int `json:"max_feedback_reason_runes"`
	MaxFeedbackContextRunes int `json:"max_feedback_context_runes"`
}

// Canonical backend names shared with config and llm client normalization.
const (
	BackendOllama           = "ollama"
	BackendDeepSeek         = "deepseek"
	BackendOpenAICompatible = "openai_compatible"
)

// Ollama extraction options are frozen for local models.
const (
	OllamaNumPredict = 512
	OllamaNumCtx     = 4096
)

// ConservativeContextProfile is the local Ollama budget (also the zero-value
// fallback so callers that omit a profile keep the frozen 24/3200/240 limits).
func ConservativeContextProfile() ContextProfile {
	return ContextProfile{
		Backend:                 BackendOllama,
		MaxLines:                24,
		MaxRunes:                3200,
		MaxLineRunes:            240,
		PreWatermarkLines:       4,
		MaxSessionOpenTasks:     8,
		DetailPreviewRunes:      120,
		MaxPromptDigestRunes:    6000,
		MaxOutputTokens:         OllamaNumPredict,
		MaxContextTokens:        OllamaNumCtx,
		SafetyMarginTokens:      256,
		MaxFeedbackExamples:     0,
		MaxFeedbackRunes:        0,
		MaxFeedbackTitleRunes:   0,
		MaxFeedbackReasonRunes:  0,
		MaxFeedbackContextRunes: 0,
	}
}

// WideContextProfile is the cloud OpenAI-compatible / DeepSeek budget.
func WideContextProfile(backend string) ContextProfile {
	b := strings.ToLower(strings.TrimSpace(backend))
	maxCtx := 0
	if b == BackendDeepSeek {
		// DeepSeek's documented wide byte-level BPE window. Unknown cloud models
		// stay at 0 so feedback injection is skipped unless configured.
		maxCtx = 64000
	}
	return ContextProfile{
		Backend:                 b,
		MaxLines:                80,
		MaxRunes:                16000,
		MaxLineRunes:            600,
		PreWatermarkLines:       12,
		MaxSessionOpenTasks:     20,
		DetailPreviewRunes:      300,
		MaxPromptDigestRunes:    24000,
		MaxOutputTokens:         4096,
		MaxContextTokens:        maxCtx,
		SafetyMarginTokens:      512,
		MaxFeedbackExamples:     2,
		MaxFeedbackRunes:        600,
		MaxFeedbackTitleRunes:   48,
		MaxFeedbackReasonRunes:  160,
		MaxFeedbackContextRunes: 160,
	}
}

// ContextProfileFor returns the canonical profile for backend (lowercase/trim
// normalized). openai_compatible and deepseek map to the wide profile; ollama
// and unknown/empty values map to the conservative profile.
func ContextProfileFor(backend string) ContextProfile {
	b := strings.ToLower(strings.TrimSpace(backend))
	switch b {
	case BackendOpenAICompatible, BackendDeepSeek:
		return WideContextProfile(b)
	case BackendOllama, "", "local_ollama":
		return ConservativeContextProfile()
	default:
		return ConservativeContextProfile()
	}
}

// ContextProfileForModel resolves the canonical profile for a backend/model
// pair. DeepSeek models are known to expose a wide 64k byte-level BPE window;
// other cloud models keep MaxContextTokens=0 (unknown capacity) so feedback
// injection is skipped unless an explicit capacity is provided.
func ContextProfileForModel(backend, model string) ContextProfile {
	b := strings.ToLower(strings.TrimSpace(backend))
	switch b {
	case BackendOpenAICompatible, BackendDeepSeek:
		p := WideContextProfile(b)
		if b == BackendDeepSeek || strings.Contains(strings.ToLower(strings.TrimSpace(model)), "deepseek") {
			p.MaxContextTokens = 64000
		}
		return p
	case BackendOllama, "", "local_ollama":
		return ConservativeContextProfile()
	default:
		return ConservativeContextProfile()
	}
}

// EffectiveContextProfile fills any zero-valued fields of p from the
// conservative profile and returns a consistent profile.
func EffectiveContextProfile(p ContextProfile) ContextProfile {
	def := ConservativeContextProfile()
	if strings.TrimSpace(p.Backend) == "" {
		p.Backend = def.Backend
	} else {
		p.Backend = strings.ToLower(strings.TrimSpace(p.Backend))
	}
	if p.MaxLines <= 0 {
		p.MaxLines = def.MaxLines
	}
	if p.MaxRunes <= 0 {
		p.MaxRunes = def.MaxRunes
	}
	if p.MaxLineRunes <= 0 {
		p.MaxLineRunes = def.MaxLineRunes
	}
	if p.PreWatermarkLines <= 0 {
		p.PreWatermarkLines = def.PreWatermarkLines
	}
	if p.MaxSessionOpenTasks <= 0 {
		p.MaxSessionOpenTasks = def.MaxSessionOpenTasks
	}
	if p.DetailPreviewRunes <= 0 {
		p.DetailPreviewRunes = def.DetailPreviewRunes
	}
	if p.MaxPromptDigestRunes <= 0 {
		p.MaxPromptDigestRunes = def.MaxPromptDigestRunes
	}
	if p.MaxOutputTokens <= 0 {
		p.MaxOutputTokens = def.MaxOutputTokens
	}
	wide := p.Backend == BackendOpenAICompatible || p.Backend == BackendDeepSeek
	if !wide {
		// Ollama/unknown backends never inject feedback in this phase.
		p.MaxFeedbackExamples = 0
		p.MaxFeedbackRunes = 0
		p.MaxFeedbackTitleRunes = 0
		p.MaxFeedbackReasonRunes = 0
		p.MaxFeedbackContextRunes = 0
		if p.SafetyMarginTokens <= 0 {
			p.SafetyMarginTokens = def.SafetyMarginTokens
		}
		if p.MaxContextTokens <= 0 {
			p.MaxContextTokens = def.MaxContextTokens
		}
		return p
	}
	if p.SafetyMarginTokens <= 0 {
		p.SafetyMarginTokens = 512
	}
	if p.MaxFeedbackRunes <= 0 {
		p.MaxFeedbackRunes = 600
	}
	if p.MaxFeedbackTitleRunes <= 0 {
		p.MaxFeedbackTitleRunes = 48
	}
	if p.MaxFeedbackReasonRunes <= 0 {
		p.MaxFeedbackReasonRunes = 160
	}
	if p.MaxFeedbackContextRunes <= 0 {
		p.MaxFeedbackContextRunes = 160
	}
	// MaxContextTokens and MaxFeedbackExamples are intentionally not defaulted:
	// zero means disabled/unknown and must remain a skip signal.
	return p
}
