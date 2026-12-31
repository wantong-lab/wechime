package pipeline

import (
	"context"
	"strings"
	"sync/atomic"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/wechat"
)

// visionMode selects how a sync extracts information from chat images.
type visionMode int

const (
	visionModeDisabled visionMode = iota
	// visionModeSideTable preserves the objective ImageSummarizer side table
	// (used for Ollama and distinct vision_model configurations).
	visionModeSideTable
	// visionModeNative attaches images directly to digest lines so the chat
	// model understands screenshots jointly with the surrounding conversation.
	visionModeNative
)

// visionModeForConfig resolves the per-sync vision mode from config. Vision
// stays disabled by default. Native interleaved multimodal mode requires a
// canonical openai_compatible/deepseek backend whose configured vision_model is
// empty or equal to the chat model; ollama or a distinct non-empty vision_model
// keeps the side-table ImageSummarizer intact.
func visionModeForConfig(cfg config.Config) visionMode {
	if !cfg.VisionEnabled {
		return visionModeDisabled
	}
	if llm.NativeVisionEnabled(cfg.LLMBackend, cfg.LLMModel, cfg.VisionModel) {
		return visionModeNative
	}
	return visionModeSideTable
}

// nativeImageAttachment is one decrypted fresh image eligible for native
// multimodal attachment. Keyed by its index in the fresh message slice.
type nativeImageAttachment struct {
	Data []byte
	MIME string
}

// collectNativeImages decrypts and reserves budget for fresh (non-[前文])
// native images before digest/noise filtering, so pure-image 1-on-1 notices
// survive the placeholder-only noise filter. Group pre-read gates and the
// mention-only gate must already have passed; isolated others-mentions and
// non-self-relevant group images are never read.
func (o *Orchestrator) collectNativeImages(
	ctx context.Context,
	account, talker string,
	fresh []wechat.Message,
	isGroup bool,
	selfNames []string,
	imageBudget *atomic.Int64,
	out *sessionOutcome,
) (map[int]nativeImageAttachment, bool) {
	reader, _ := o.wechat.(ImageReader)
	if reader == nil {
		return nil, true
	}
	attachments := map[int]nativeImageAttachment{}
	for idx, m := range fresh {
		if m.Type != 3 || strings.TrimSpace(m.ImageID) == "" {
			continue
		}
		if isIsolatedOthersMention(m) && !m.IsSelf {
			continue
		}
		if isGroup && !groupImageSelfRelevant(fresh, idx, m, selfNames) {
			continue
		}
		if ctx.Err() != nil {
			out.failed = true
			out.errCode = errCodeCancelled
			out.errMsg = "sync canceled"
			return nil, false
		}
		if imageBudget != nil && imageBudget.Load() <= 0 {
			out.imagesSkipped++
			continue
		}
		img, rerr := reader.ReadDecryptedImage(ctx, account, m.ImageID, talker, m.Time)
		if rerr != nil {
			if ctx.Err() != nil {
				out.failed = true
				out.errCode = errCodeCancelled
				out.errMsg = "sync canceled"
				return nil, false
			}
			// Missing/undecryptable/oversized images skip cleanly.
			continue
		}
		if img == nil || len(img.Data) == 0 || len(img.Data) > maxVisionImageBytes {
			continue
		}
		if imageBudget != nil {
			if imageBudget.Add(-1) < 0 {
				imageBudget.Add(1)
				out.imagesSkipped++
				continue
			}
		}
		mime := strings.TrimSpace(img.MIME)
		if mime == "" {
			mime = "image/jpeg"
		}
		attachments[idx] = nativeImageAttachment{
			Data: append([]byte(nil), img.Data...),
			MIME: mime,
		}
	}
	return attachments, true
}

// buildBatchImages builds the ordered native image attachment list for one
// rendered digest batch from visible non-overlap metas only. Tags were
// assigned per batch by BuildDigestEntries as img_1..img_k.
func buildBatchImages(metas []DigestLineMeta, native map[int]nativeImageAttachment) []llm.DigestImage {
	if len(native) == 0 {
		return nil
	}
	out := make([]llm.DigestImage, 0, len(native))
	for _, meta := range metas {
		if meta.IsOverlap || !meta.HasNativeImage || meta.ImageTag == "" || meta.Msg.Type != 3 {
			continue
		}
		att, ok := native[meta.OriginalIndex]
		if !ok || len(att.Data) == 0 {
			continue
		}
		out = append(out, llm.DigestImage{
			ID:       meta.ImageTag,
			LineNum:  meta.LineNum,
			MIMEType: att.MIME,
			Data:     att.Data,
		})
	}
	return out
}

// nativeImageGate is the deterministic Go verification gate for native image
// evidence. When disabled (side-table mode or non-image callers) all checks are
// no-ops, preserving legacy behavior.
type nativeImageGate struct {
	enabled bool
	notes   map[string]llm.ImageNote
}

func newNativeImageGate(enabled bool, notes []llm.ImageNote) nativeImageGate {
	if !enabled {
		return nativeImageGate{}
	}
	byID := make(map[string]llm.ImageNote, len(notes))
	for _, n := range notes {
		id := llm.NormalizeImageNoteID(n.ImageID)
		if id == "" {
			continue
		}
		n.ImageID = id
		n.Kind = llm.NormalizeImageNoteKind(n.Kind)
		byID[id] = n
	}
	return nativeImageGate{enabled: true, notes: byID}
}

// isPureImageMessage reports whether a local_type=3 message has no
// non-placeholder actionable text (only empty/"[图片]"-style placeholders).
func isPureImageMessage(m wechat.Message) bool {
	if m.Type != 3 {
		return false
	}
	text := strings.TrimSpace(evidenceMessageText(m))
	if text == "" {
		return true
	}
	return placeholderOnlyRe.MatchString(text)
}

func (g nativeImageGate) noteFor(meta DigestLineMeta) (llm.ImageNote, bool) {
	if meta.IsOverlap || strings.TrimSpace(meta.ImageTag) == "" {
		return llm.ImageNote{}, false
	}
	note, ok := g.notes[llm.NormalizeImageNoteID(meta.ImageTag)]
	return note, ok
}

// allowNewTaskAnchor enforces: a new task anchored on a pure-image line in
// native multimodal mode is accepted ONLY when the model emitted kind=notice
// for that exact img_k. demo/error_only/code_only/blocker/missing are rejected.
// Text-anchored tasks (e.g. blocker screenshot + main-goal text) are untouched.
func (g nativeImageGate) allowNewTaskAnchor(meta DigestLineMeta) bool {
	if !g.enabled {
		return true
	}
	if !isPureImageMessage(meta.Msg) {
		return true
	}
	note, ok := g.noteFor(meta)
	if !ok {
		return false
	}
	return llm.NormalizeImageNoteKind(note.Kind) == llm.ImageNoteNotice
}

// allowUpdateAnchor keeps progress updates bound to meaningful native image
// anchors: demo/error_only/code_only images and missing notes cannot anchor an
// update, while notice/blocker images can.
func (g nativeImageGate) allowUpdateAnchor(meta DigestLineMeta) bool {
	if !g.enabled {
		return true
	}
	if !isPureImageMessage(meta.Msg) {
		return true
	}
	note, ok := g.noteFor(meta)
	if !ok {
		return false
	}
	switch llm.NormalizeImageNoteKind(note.Kind) {
	case llm.ImageNoteNotice, llm.ImageNoteBlocker:
		return true
	default:
		return false
	}
}

// scrubTaskOutputText scrubs secret tokens, labelled credential/temp-code
// values, phones/emails/wxids and forged markers through the shared
// redact.ScrubChatText sanitizer BEFORE any caller truncation. Keeping one
// shared rule set prevents rule drift between persisted task output and
// dismiss feedback/context scrubbing.
func scrubTaskOutputText(raw string) string {
	return redact.ScrubChatText(raw)
}
