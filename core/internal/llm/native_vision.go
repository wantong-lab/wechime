package llm

import (
	"fmt"
	"strconv"
	"strings"
)

// DigestImage is one native multimodal image attached to a specific digest
// line. ID is the per-batch tag ("img_1".."img_k") and LineNum is the 1-based
// digest line number (#N) that carries the "[附图 img_k]" marker.
type DigestImage struct {
	ID       string
	LineNum  int
	MIMEType string
	Data     []byte
}

// Bounded image note kinds emitted by the model for native digest images.
const (
	ImageNoteNotice    = "notice"
	ImageNoteBlocker   = "blocker"
	ImageNoteDemo      = "demo"
	ImageNoteErrorOnly = "error_only"
	ImageNoteCodeOnly  = "code_only"
)

// ImageNote is the model's compact classification of one native digest image.
type ImageNote struct {
	ImageID string `json:"image_id"`
	Kind    string `json:"kind"`
	Fact    string `json:"fact,omitempty"`
}

// ImageTagMarker renders the digest-line marker for one native image tag.
func ImageTagMarker(tag string) string {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return "[附图]"
	}
	return "[附图 " + tag + "]"
}

// ImageAnchorMarker renders the explicit wire-format anchor text placed right
// before each attached image so the model binds img_k to its #N digest line.
func ImageAnchorMarker(tag string, lineNum int) string {
	return fmt.Sprintf("[附图 %s — 对应消息 #%d]", strings.TrimSpace(tag), lineNum)
}

// NormalizeImageNoteKind canonicalizes a model-provided image note kind.
// Unknown or empty values normalize to "" (treated as missing evidence).
func NormalizeImageNoteKind(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, " ", "_")
	switch s {
	case ImageNoteNotice, ImageNoteBlocker, ImageNoteDemo, ImageNoteErrorOnly, ImageNoteCodeOnly:
		return s
	default:
		return ""
	}
}

// NormalizeImageNoteID canonicalizes a model-provided image_id to "img_k"
// form where possible.
func NormalizeImageNoteID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimSpace(strings.TrimPrefix(s, "#"))
	if s == "" {
		return ""
	}
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return fmt.Sprintf("img_%d", n)
	}
	return s
}

// NativeVisionBackend reports whether backend supports interleaved native
// multimodal chat messages (OpenAI-compatible and DeepSeek canonical names).
func NativeVisionBackend(backend string) bool {
	b, err := normalizeBackend(backend)
	if err != nil {
		return false
	}
	return b == "openai_compatible" || b == "deepseek"
}

// NativeVisionEnabled reports whether a sync should use native interleaved
// multimodal extraction instead of the side-table ImageSummarizer: the backend
// must be native-capable and the vision model must be empty or equal to the
// configured chat model. Ollama and distinct vision-model configurations stay
// on the side-table ImageSummarizer path.
func NativeVisionEnabled(backend, llmModel, visionModel string) bool {
	if !NativeVisionBackend(backend) {
		return false
	}
	vm := strings.TrimSpace(visionModel)
	if vm == "" {
		return true
	}
	return strings.EqualFold(vm, strings.TrimSpace(llmModel))
}
