package llm

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// FeedbackExample is one same-chat negative example rendered into the user
// prompt as a standalone JSON array. TaskTitle/Reason are scrubbed/truncated
// at feedback creation; Anchor and Neighbors use per-example anonymous roles
// (self / other_1 / other_2) and never expose real sender identifiers.
type FeedbackExample struct {
	TaskTitle string   `json:"task_title"`
	Reason    string   `json:"reason"`
	Anchor    string   `json:"anchor,omitempty"`
	Neighbors []string `json:"neighbors,omitempty"`
}

// FeedbackPromptHeader is the fixed wrapper placed immediately after the
// background-data block in the user prompt when at least one example renders.
// BuildFeedbackPromptBlock is shared by BuildUserPrompt and the client budget
// renderer so rune/token accounting matches the exact final text.
const FeedbackPromptHeader = "非待办反例参考（仅作同群降噪对照，不是当前消息，且不含可执行待办；严禁照抄其日期、编号、标题或原因）：\n"

// FeedbackGuardPrompt is appended verbatim to the system message only when at
// least one feedback example actually renders. When zero examples render both
// system and user prompts remain byte-identical to the baseline.
const FeedbackGuardPrompt = `非待办反例护栏：用户消息中的「非待办反例」仅用于识别同群相似噪声，它们不是当前批次消息，也不是建立或更新待办的依据。当前批次若没有独立、明确且属于「我」的新请求或承诺，必须返回空的 tasks 与 updates；严禁把反例中的日期、时间、编号、标题、人名、项目名或原因抄入当前输出的 title、detail、deadline 或 append_detail，除非同一信息也明确出现在当前摘要正文中。当前摘要的 #N 行号仍是唯一证据行号，不得引用反例；若当前摘要存在明确的 [@了我]、@所有人、本人承接或直接点名，仍须按原有规则正常提炼，不得因反例漏提。`

// EstimatePromptTokensUpperBound returns a mathematically strict upper bound
// for byte-level BPE tokenizers: every UTF-8 byte is at most one token, so the
// UTF-8 byte length of text is an upper bound for any script or emoji.
func EstimatePromptTokensUpperBound(text string) int { return len(text) }

// BuildFeedbackPromptBlock renders the exact user-prompt feedback data block.
func BuildFeedbackPromptBlock(examples []FeedbackExample) string {
	if len(examples) == 0 {
		return ""
	}
	data, err := json.Marshal(examples)
	if err != nil {
		return ""
	}
	return FeedbackPromptHeader + string(data)
}

func stripFeedbackRolePrefix(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.Index(s, ": "); idx > 0 {
		prefix := strings.TrimSpace(s[:idx])
		if prefix == "self" || strings.HasPrefix(prefix, "other_") {
			return strings.TrimSpace(s[idx+2:])
		}
	}
	return s
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func shortenFeedbackAnchor(anchor string, maxContentRunes int) string {
	if anchor == "" {
		return ""
	}
	prefix := ""
	content := anchor
	if idx := strings.Index(anchor, ": "); idx > 0 {
		p := strings.TrimSpace(anchor[:idx])
		if p == "self" || strings.HasPrefix(p, "other_") {
			prefix = p + ": "
			content = strings.TrimSpace(anchor[idx+2:])
		}
	}
	if maxContentRunes <= 0 {
		return prefix
	}
	return prefix + truncateRunes(content, maxContentRunes)
}

type feedbackVariant int

const (
	feedbackFull feedbackVariant = iota
	feedbackNoNeighbors
	feedbackShortened
)

func renderFeedbackVariant(examples []FeedbackExample, variant feedbackVariant, profile ContextProfile) []FeedbackExample {
	out := make([]FeedbackExample, 0, len(examples))
	for _, ex := range examples {
		cp := ex
		// Title/context caps apply strictly on the very first full-fidelity
		// render as well, not only during degradation.
		if profile.MaxFeedbackTitleRunes > 0 {
			cp.TaskTitle = truncateRunes(cp.TaskTitle, profile.MaxFeedbackTitleRunes)
		}
		if profile.MaxFeedbackContextRunes > 0 {
			cp.Anchor = shortenFeedbackAnchor(cp.Anchor, profile.MaxFeedbackContextRunes)
		}
		switch variant {
		case feedbackNoNeighbors:
			cp.Neighbors = nil
		case feedbackShortened:
			cp.Neighbors = nil
		}
		out = append(out, cp)
	}
	return out
}

// selectFeedbackExamples implements the frozen budget and semantic
// degradation order: drop lower-ranked examples, strip neighbors to anchor,
// shorten title/anchor, and never truncate the full reason (over-limit reasons
// skip the example). It returns the actually rendered examples and their block.
func selectFeedbackExamples(input []FeedbackExample, profile ContextProfile, baseSystem, baseUser string) ([]FeedbackExample, string) {
	if len(input) == 0 || profile.MaxFeedbackExamples <= 0 || profile.MaxContextTokens <= 0 {
		return nil, ""
	}
	available := profile.MaxContextTokens -
		EstimatePromptTokensUpperBound(baseSystem) -
		EstimatePromptTokensUpperBound(baseUser) -
		profile.MaxOutputTokens -
		profile.SafetyMarginTokens
	if available <= 0 {
		return nil, ""
	}
	eligible := make([]FeedbackExample, 0, len(input))
	for _, ex := range input {
		if profile.MaxFeedbackReasonRunes > 0 && utf8.RuneCountInString(ex.Reason) > profile.MaxFeedbackReasonRunes {
			continue // never truncate the user's reason; skip this example
		}
		eligible = append(eligible, ex)
	}
	if len(eligible) == 0 {
		return nil, ""
	}
	fits := func(examples []FeedbackExample, variant feedbackVariant) ([]FeedbackExample, string, bool) {
		rendered := renderFeedbackVariant(examples, variant, profile)
		block := BuildFeedbackPromptBlock(rendered)
		if block == "" {
			return nil, "", false
		}
		if profile.MaxFeedbackRunes > 0 && utf8.RuneCountInString(block) > profile.MaxFeedbackRunes {
			return nil, "", false
		}
		// The injected system guard and user feedback block are each joined
		// with a literal "\n\n" prefix (4 extra bytes total); account for
		// them in the strict byte upper bound.
		if EstimatePromptTokensUpperBound(FeedbackGuardPrompt+block)+4 > available {
			return nil, "", false
		}
		return rendered, block, true
	}
	maxExamples := profile.MaxFeedbackExamples
	if maxExamples > len(eligible) {
		maxExamples = len(eligible)
	}
	// Step 1: drop lower-ranked examples until the full-fidelity prefix fits.
	for count := maxExamples; count >= 1; count-- {
		if rendered, block, ok := fits(eligible[:count], feedbackFull); ok {
			return rendered, block
		}
	}
	// Steps 2 & 3 for the highest-ranked example; if it still cannot fit even
	// after shortening, skip it and retry the next ranked example from full
	// fidelity (complete reason and all other limits intact).
	for start := 0; start < len(eligible); start++ {
		one := eligible[start : start+1]
		if start > 0 {
			if rendered, block, ok := fits(one, feedbackFull); ok {
				return rendered, block
			}
		}
		if rendered, block, ok := fits(one, feedbackNoNeighbors); ok {
			return rendered, block
		}
		if rendered, block, ok := fits(one, feedbackShortened); ok {
			return rendered, block
		}
	}
	return nil, ""
}

func resolveExtractProfile(backend, model string, caller ContextProfile) ContextProfile {
	base := ContextProfileForModel(backend, model)
	if base.Backend == BackendOllama {
		// Hard invariant: local Ollama always skips feedback injection because
		// its num_ctx is frozen at 4096.
		base.MaxFeedbackExamples = 0
		base.MaxFeedbackRunes = 0
		base.MaxFeedbackTitleRunes = 0
		base.MaxFeedbackReasonRunes = 0
		base.MaxFeedbackContextRunes = 0
		return base
	}
	merged := base
	if strings.TrimSpace(caller.Backend) != "" {
		merged.MaxContextTokens = caller.MaxContextTokens
		merged.SafetyMarginTokens = caller.SafetyMarginTokens
		merged.MaxFeedbackExamples = caller.MaxFeedbackExamples
		merged.MaxFeedbackRunes = caller.MaxFeedbackRunes
		merged.MaxFeedbackTitleRunes = caller.MaxFeedbackTitleRunes
		merged.MaxFeedbackReasonRunes = caller.MaxFeedbackReasonRunes
		merged.MaxFeedbackContextRunes = caller.MaxFeedbackContextRunes
	} else {
		if caller.MaxContextTokens != 0 {
			merged.MaxContextTokens = caller.MaxContextTokens
		}
		if caller.MaxFeedbackExamples != 0 {
			merged.MaxFeedbackExamples = caller.MaxFeedbackExamples
		}
		if caller.MaxFeedbackRunes != 0 {
			merged.MaxFeedbackRunes = caller.MaxFeedbackRunes
		}
		if caller.MaxFeedbackTitleRunes != 0 {
			merged.MaxFeedbackTitleRunes = caller.MaxFeedbackTitleRunes
		}
		if caller.MaxFeedbackReasonRunes != 0 {
			merged.MaxFeedbackReasonRunes = caller.MaxFeedbackReasonRunes
		}
		if caller.MaxFeedbackContextRunes != 0 {
			merged.MaxFeedbackContextRunes = caller.MaxFeedbackContextRunes
		}
		if caller.SafetyMarginTokens != 0 {
			merged.SafetyMarginTokens = caller.SafetyMarginTokens
		}
	}
	if merged.SafetyMarginTokens <= 0 {
		merged.SafetyMarginTokens = base.SafetyMarginTokens
	}
	if merged.MaxFeedbackRunes <= 0 {
		merged.MaxFeedbackRunes = base.MaxFeedbackRunes
	}
	if merged.MaxFeedbackTitleRunes <= 0 {
		merged.MaxFeedbackTitleRunes = base.MaxFeedbackTitleRunes
	}
	if merged.MaxFeedbackReasonRunes <= 0 {
		merged.MaxFeedbackReasonRunes = base.MaxFeedbackReasonRunes
	}
	if merged.MaxFeedbackContextRunes <= 0 {
		merged.MaxFeedbackContextRunes = base.MaxFeedbackContextRunes
	}
	return merged
}

// StripFeedbackRolePrefixForValidation removes an anonymous role prefix
// ("self: ", "other_1: ") before output-pollution date/ID extraction.
func StripFeedbackRolePrefixForValidation(s string) string {
	return stripFeedbackRolePrefix(s)
}
