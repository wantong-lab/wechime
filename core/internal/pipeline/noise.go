package pipeline

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/wechat"
)

var (
	placeholderOnlyRe = regexp.MustCompile(`^(\[[^\]\r\n]{1,24}\]\s*)+$`)
	laughRe           = regexp.MustCompile(`^[哈呵嘿]{2,}$`)

	// contextOnlyWords are weak acknowledgements/accepts. They are retained in
	// the digest only when the session batch also contains actionable messages.
	contextOnlyWords = map[string]struct{}{
		"收到": {}, "收到了": {}, "好的": {}, "好滴": {}, "好嘞": {}, "好": {},
		"ok": {}, "okk": {}, "okok": {}, "okay": {},
		"没问题": {}, "可以": {}, "行": {}, "行吧": {},
		"嗯": {}, "嗯嗯": {}, "对": {}, "对的": {}, "是的": {},
	}
	// noiseWords are pure courtesy/filler noise that is always dropped.
	noiseWords = map[string]struct{}{
		"谢谢": {}, "谢谢啦": {}, "感谢": {}, "多谢": {}, "谢啦": {},
		"辛苦": {}, "辛苦了": {}, "哈哈": {},
		"哦": {}, "哦哦": {}, "噢": {}, "喔": {},
	}
	ackInterjections = []string{"哎呀", "哎", "啊", "诶", "嗯", "哦", "喔"}
	adMessageSignals = []string{
		"返现 ¥", "立即购买", "免单券", "官方点单小程序", "[视频号直播]",
	}
	defaultAdNameKeywords = []string{
		"优惠券", "福利官", "客服", "商城", "秒杀", "返现", "点单", "会员日",
	}
	defaultIgnoredAccounts = []string{
		"weixin", "filehelper", "floatbottle", "medianote", "newsapp",
		"notifymessage", "qmessage", "officialaccounts", "mphelper",
	}
)

// MessageClass is the deterministic 3-way classification of one message:
// actionable, context_only (weak ack) or noise.
type MessageClass int

const (
	// ClassActionable is a message that may carry a real task or update.
	ClassActionable MessageClass = iota
	// ClassContextOnly is a weak acknowledgement such as 收到/好的/OK.
	ClassContextOnly
	// ClassNoise is system/sticker/empty/placeholder/ad/courtesy noise.
	ClassNoise
)

// IsNoise reports whether the class is dropped when no actionable messages
// exist in the batch.
func (c MessageClass) IsNoise() bool { return c != ClassActionable }

// NoiseFilterConfig configures deterministic noise filtering.
type NoiseFilterConfig struct {
	ExtraIgnoredAccounts []string
	IgnoredNameKeywords  []string
	DisableOfficialRule  bool
	// AllowedAccounts explicitly permits an otherwise-ignored official account.
	AllowedAccounts []string
}

// NoiseFilter deterministically drops system/non-text/empty/acknowledgement
// noise and identifies official/service accounts.
type NoiseFilter struct {
	IgnoredAccounts map[string]struct{}
	AllowedAccounts map[string]struct{}
	NameKeywords    []string
	DisableOfficial bool
}

// NewNoiseFilter constructs a filter with defaults plus optional overrides.
func NewNoiseFilter(cfgs ...NoiseFilterConfig) *NoiseFilter {
	f := &NoiseFilter{
		IgnoredAccounts: map[string]struct{}{},
		AllowedAccounts: map[string]struct{}{},
		NameKeywords:    append([]string(nil), defaultAdNameKeywords...),
	}
	var cfg NoiseFilterConfig
	if len(cfgs) > 0 {
		cfg = cfgs[0]
	}
	if !cfg.DisableOfficialRule {
		for _, a := range defaultIgnoredAccounts {
			f.IgnoredAccounts[strings.ToLower(a)] = struct{}{}
		}
	}
	for _, a := range cfg.ExtraIgnoredAccounts {
		if s := strings.ToLower(strings.TrimSpace(a)); s != "" {
			f.IgnoredAccounts[s] = struct{}{}
		}
	}
	if cfg.IgnoredNameKeywords != nil {
		f.NameKeywords = append([]string(nil), cfg.IgnoredNameKeywords...)
	}
	f.DisableOfficial = cfg.DisableOfficialRule
	for _, a := range cfg.AllowedAccounts {
		if s := strings.ToLower(strings.TrimSpace(a)); s != "" {
			f.AllowedAccounts[s] = struct{}{}
		}
	}
	return f
}

// IgnoreTalker reports whether an account/session is an ignored official,
// service or advertising account.
func (f *NoiseFilter) IgnoreTalker(talker, displayName string) bool {
	t := strings.ToLower(strings.TrimSpace(talker))
	if t == "" {
		return true
	}
	if _, ok := f.AllowedAccounts[t]; ok {
		return false
	}
	if _, ok := f.IgnoredAccounts[t]; ok {
		return true
	}
	if !f.DisableOfficial {
		if strings.HasPrefix(t, "gh_") || strings.HasSuffix(t, "@openim") {
			return true
		}
	}
	name := strings.ToLower(strings.TrimSpace(displayName))
	if name != "" {
		for _, kw := range f.NameKeywords {
			kw = strings.ToLower(strings.TrimSpace(kw))
			if kw != "" && strings.Contains(name, kw) {
				return true
			}
		}
	}
	return false
}

// normalizeAckText keeps letters and numbers (including CJK) and drops
// whitespace, punctuation and symbol/emoji runes.
func normalizeAckText(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// messageClassText selects the sender-authored reply body for quote replies
// (falling back to the display text when the body is empty) and plain content
// otherwise.
func messageClassText(m wechat.Message) string {
	if m.Quote != nil {
		// A quote reply with an empty authored body must not fall back to the
		// raw Content (which embeds the quoted ReferContent).
		return wechat.QuoteReplyBody(m.Content, m.Quote)
	}
	return m.Content
}

// ClassifyContent classifies raw text + local_type into the 3-way taxonomy.
func ClassifyContent(content string, localType int) MessageClass {
	switch localType {
	case 10000, 10002, 47: // system notice, revoke notice, sticker
		return ClassNoise
	}
	s := strings.TrimSpace(content)
	if s == "" {
		return ClassNoise
	}
	if placeholderOnlyRe.MatchString(s) {
		return ClassNoise
	}
	for _, sig := range adMessageSignals {
		if strings.Contains(s, sig) {
			return ClassNoise
		}
	}
	norm := normalizeAckText(s)
	if norm == "" {
		return ClassNoise
	}
	return classifyNormalizedAck(norm)
}

// ClassifyMessage classifies one decoded message.
func ClassifyMessage(m wechat.Message) MessageClass {
	if m.AppMsgNoise {
		return ClassNoise
	}
	return ClassifyContent(messageClassText(m), m.Type)
}

// ClassifyMessage classifies one message using the filter's rules.
func (f *NoiseFilter) ClassifyMessage(m wechat.Message) MessageClass {
	return ClassifyMessage(m)
}

func classifyNormalizedAck(norm string) MessageClass {
	if _, ok := contextOnlyWords[norm]; ok {
		return ClassContextOnly
	}
	if _, ok := noiseWords[norm]; ok {
		return ClassNoise
	}
	if laughRe.MatchString(norm) {
		return ClassNoise
	}
	rest := norm
	for _, interj := range ackInterjections {
		for strings.HasPrefix(rest, interj) && len(rest) > len(interj) {
			rest = rest[len(interj):]
		}
	}
	if rest != norm {
		if _, ok := contextOnlyWords[rest]; ok {
			return ClassContextOnly
		}
		if _, ok := noiseWords[rest]; ok {
			return ClassNoise
		}
		if laughRe.MatchString(rest) {
			return ClassNoise
		}
	}
	// Greedy longest-match decomposition into ack words.
	total := len(contextOnlyWords) + len(noiseWords)
	words := make([]string, 0, total)
	for w := range contextOnlyWords {
		words = append(words, w)
	}
	for w := range noiseWords {
		words = append(words, w)
	}
	sort.Slice(words, func(i, j int) bool { return len(words[i]) > len(words[j]) })
	remaining := rest
	matched := false
	sawContext := false
	for remaining != "" {
		progressed := false
		for _, w := range words {
			if strings.HasPrefix(remaining, w) {
				remaining = remaining[len(w):]
				matched = true
				progressed = true
				if _, ok := contextOnlyWords[w]; ok {
					sawContext = true
				}
				break
			}
		}
		if !progressed {
			return ClassActionable
		}
	}
	if !matched {
		return ClassActionable
	}
	if sawContext {
		return ClassContextOnly
	}
	return ClassNoise
}

// IsNoiseContent reports whether content is non-actionable (noise or a weak
// acknowledgement).
func (f *NoiseFilter) IsNoiseContent(content string, localType int) bool {
	return ClassifyContent(content, localType) != ClassActionable
}

// IsNoiseMessage reports whether one decoded message should be dropped when it
// is the only content in a batch (noise or context_only).
func (f *NoiseFilter) IsNoiseMessage(m wechat.Message) bool {
	return ClassifyMessage(m) != ClassActionable
}

// FilterResult reports filtering results for one conversation batch.
type FilterResult struct {
	// Actionable holds truly actionable messages only.
	Actionable []wechat.Message
	// ContextOnly holds weak acknowledgements (收到/好的/OK).
	ContextOnly []wechat.Message
	// Kept holds actionable + context_only in chronological order; it is the
	// digest input when Actionable is non-empty.
	Kept           []wechat.Message
	Total          int
	NoiseDropped   int
	SystemDropped  int
	ContextDropped int
}

// Filter classifies messages while preserving chronological order.
func (f *NoiseFilter) Filter(msgs []wechat.Message) FilterResult {
	res := FilterResult{
		Actionable:  make([]wechat.Message, 0, len(msgs)),
		ContextOnly: make([]wechat.Message, 0),
		Kept:        make([]wechat.Message, 0, len(msgs)),
		Total:       len(msgs),
	}
	for _, m := range msgs {
		if m.Type == 10000 || m.Type == 10002 || m.Type == 47 {
			res.SystemDropped++
			continue
		}
		switch ClassifyMessage(m) {
		case ClassNoise:
			res.NoiseDropped++
		case ClassContextOnly:
			res.ContextDropped++
			res.ContextOnly = append(res.ContextOnly, m)
			res.Kept = append(res.Kept, m)
		default:
			res.Actionable = append(res.Actionable, m)
			res.Kept = append(res.Kept, m)
		}
	}
	return res
}

// FilterMessages returns only actionable messages.
func (f *NoiseFilter) FilterMessages(msgs []wechat.Message) []wechat.Message {
	return f.Filter(msgs).Actionable
}

// NormalizeNoiseKeywords trims, lowercases and deduplicates configured noise
// keywords for case-insensitive substring matching.
func NormalizeNoiseKeywords(keywords []string) []string {
	out := make([]string, 0, len(keywords))
	seen := make(map[string]struct{}, len(keywords))
	for _, raw := range keywords {
		kw := strings.ToLower(strings.TrimSpace(raw))
		if kw == "" {
			continue
		}
		if _, dup := seen[kw]; dup {
			continue
		}
		seen[kw] = struct{}{}
		out = append(out, kw)
	}
	return out
}

// ContainsNoiseKeyword reports whether text contains any normalized (lowercase)
// noise keyword. Matching is case-insensitive.
func ContainsNoiseKeyword(text string, normalizedKeywords []string) bool {
	if text == "" || len(normalizedKeywords) == 0 {
		return false
	}
	lower := strings.ToLower(text)
	for _, kw := range normalizedKeywords {
		if kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// atAllMetaSignal reports strong metadata @all evidence. Legacy messages that
// only set AtAll (without AtAllText and without a metadata others-mention) are
// treated as metadata for compatibility; authored text-only @所有人 (AtAllText)
// is intentionally excluded and never overrides a metadata others-mention.
func atAllMetaSignal(m wechat.Message) bool {
	return m.AtAllMeta || (m.AtAll && !m.AtAllText && !m.HasOtherMention)
}

// isIsolatedOthersMention reports a message that explicitly mentions other
// members (metadata <atuserlist>) without any self or metadata-@all signal.
// Authored text @所有人 never overrides this veto.
func isIsolatedOthersMention(m wechat.Message) bool {
	return m.HasOtherMention && !m.AtSelf && !atAllMetaSignal(m) && !m.IsSelf
}

// DigestOptions bounds the conversation digest sent to the LLM.
type DigestOptions struct {
	MaxLines     int // default 24
	MaxRunes     int // default 3200
	MaxLineRunes int // default 240
	Location     *time.Location
}

const (
	digestDefaultMaxLines     = 24
	digestDefaultMaxRunes     = 3200
	digestDefaultMaxLineRunes = 240
	maxQuoteSnippetRunes      = 80
	digestLinePrefixBudget    = 8 // "#NN [前文] " + newline estimate for batching cost

	// Hard native multimodal per-batch caps. A batch never exceeds 4 MiB of
	// decoded image bytes or an estimated 8 MiB of full JSON request payload.
	maxBatchRawImageBytes        = 4 * 1024 * 1024
	maxBatchJSONPayloadBytes     = 8 * 1024 * 1024
	nativeImageJSONOverheadBytes = 64 * 1024
)

// DigestEntry is one message admitted to a digest batch. Overlap marks a
// read-only copy of a trailing line from the previous batch ([前文]).
// ImageSummary carries an objective image caption in a side channel; it is
// NEVER written back into Msg.Content. HasNativeImage/ImageTag attach a
// native multimodal image to this line (rendered as "[附图 img_k]") without
// mutating Msg.Content; NativeImageBytes feeds the per-batch payload caps.
type DigestEntry struct {
	Msg              wechat.Message
	Overlap          bool
	ImageSummary     string
	OriginalIndex    int
	HasNativeImage   bool
	ImageTag         string
	NativeImageBytes int
}

// DigestLineMeta is the structured batch index entry for one emitted digest
// line (1-based lineNum -> message, overlap flag, kind, side image summary or
// native image tag).
type DigestLineMeta struct {
	LineNum        int
	Msg            wechat.Message
	IsOverlap      bool
	ContextOnly    bool
	Kind           MessageClass
	ImageSummary   string
	OriginalIndex  int
	HasNativeImage bool
	ImageTag       string
}

// DigestBatch is one bounded digest batch with its overlap prefix and native
// owned messages. OwnEntries/OverlapEntries retain per-entry side metadata and
// original indices; Own/Overlap keep the legacy message-only view.
type DigestBatch struct {
	Entries        []DigestEntry
	Own            []wechat.Message
	Overlap        []wechat.Message
	OwnEntries     []DigestEntry
	OverlapEntries []DigestEntry
}

func collapseDigestText(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\n", " ")), " ")
}

// formatDigestMessageText renders the message body for one digest line. Quote
// replies place the sender's own reply body FIRST followed by a bounded
// (<= 80 runes) quote snippet so a long quote can never truncate the reply.
func formatDigestMessageText(m wechat.Message, maxLineRunes int) (string, bool) {
	if m.Quote != nil {
		// Scrub secrets BEFORE any truncation, on both the authored reply body
		// and the quoted ReferContent.
		body := collapseDigestText(redact.Scrub(wechat.QuoteReplyBody(m.Content, m.Quote)))
		rawQuote := collapseDigestText(redact.Scrub(m.Quote.ReferContent))
		quote := rawQuote
		if r := []rune(quote); len(r) > maxQuoteSnippetRunes {
			quote = string(r[:maxQuoteSnippetRunes-1]) + "…"
		}
		sender := collapseDigestText(redact.Scrub(m.Quote.ReferSender))
		if sender == "" {
			sender = "对方"
		}
		suffix := ""
		if rawQuote != "" || quote != "" {
			suffix = " [引用 " + sender + ": " + quote + "]"
		} else if strings.TrimSpace(m.Quote.ReferSender) != "" {
			suffix = " [引用 " + sender + "]"
		}
		combined := body
		if suffix != "" {
			if combined == "" {
				combined = strings.TrimSpace(suffix)
			} else {
				combined = combined + suffix
			}
		}
		if combined == "" {
			return "", false
		}
		if maxLineRunes > 0 {
			if r := []rune(combined); len(r) > maxLineRunes {
				combined = string(r[:maxLineRunes]) + "…"
			}
		}
		return combined, true
	}
	text := collapseDigestText(redact.Scrub(m.Content))
	if text == "" {
		return "", false
	}
	if maxLineRunes > 0 {
		limit := maxLineRunes
		// Attachment summaries carry an explicit inline snippet marker; allow a
		// larger bounded line so extracted text is not clipped away entirely.
		if strings.Contains(text, "[附件正文摘要（") && limit < 800 {
			limit = 800
		}
		if r := []rune(text); len(r) > limit {
			text = string(r[:limit]) + "…"
		}
	}
	return text, true
}

// digestImageSummaryLineLimit matches the attachment digest line allowance so
// an image caption (<= 500 runes) plus its "[图片摘要: ...]" wrapper is never
// clipped away while the line itself stays bounded.
const digestImageSummaryLineLimit = 800

// classifyDigestEntry classifies one digest entry. A type=3 image carrying a
// non-empty side-table caption or an attached native multimodal image is
// actionable even when Msg.Content is the "[图片]" placeholder, so pure-image
// 1-on-1 notifications are never dropped.
func classifyDigestEntry(ent DigestEntry) MessageClass {
	if ent.Msg.Type == 3 && (strings.TrimSpace(ent.ImageSummary) != "" || ent.HasNativeImage) {
		return ClassActionable
	}
	return ClassifyMessage(ent.Msg)
}

// formatDigestEntryText renders the body text for one digest entry using the
// side-table ImageSummary or native image marker when present (never mutating
// Msg.Content).
func formatDigestEntryText(ent DigestEntry, maxLineRunes int) (string, bool) {
	if ent.Msg.Type == 3 && strings.TrimSpace(ent.ImageSummary) != "" {
		summary := collapseDigestText(redact.Scrub(ent.ImageSummary))
		if summary != "" {
			text := "[图片摘要: " + summary + "]"
			if base := collapseDigestText(redact.Scrub(ent.Msg.Content)); base != "" &&
				!placeholderOnlyRe.MatchString(base) && !strings.EqualFold(base, "[图片]") {
				text = base + " " + text
			}
			limit := maxLineRunes
			if limit > 0 && limit < digestImageSummaryLineLimit {
				limit = digestImageSummaryLineLimit
			}
			if limit > 0 {
				if r := []rune(text); len(r) > limit {
					text = string(r[:limit]) + "…"
				}
			}
			return text, true
		}
	}
	if ent.Msg.Type == 3 && ent.HasNativeImage && !ent.Overlap {
		marker := llm.ImageTagMarker(ent.ImageTag)
		text := marker
		if base := collapseDigestText(redact.Scrub(ent.Msg.Content)); base != "" &&
			!placeholderOnlyRe.MatchString(base) && !strings.EqualFold(base, "[图片]") {
			text = base + " " + marker
		}
		if maxLineRunes > 0 {
			if r := []rune(text); len(r) > maxLineRunes {
				text = string(r[:maxLineRunes]) + "…"
			}
		}
		return text, true
	}
	return formatDigestMessageText(ent.Msg, maxLineRunes)
}

// renderDigestEntry formats one digest entry with the shared renderer used by
// both batching and final digest construction.
func renderDigestEntry(lineNum int, ent DigestEntry, name string, isGroup bool, loc *time.Location, maxLineRunes int) (string, MessageClass, bool) {
	text, ok := formatDigestEntryText(ent, maxLineRunes)
	if !ok {
		return "", ClassNoise, false
	}
	cls := classifyDigestEntry(ent)
	return renderDigestLine(lineNum, ent.Msg, name, isGroup, loc, text, cls, ent.Overlap), cls, true
}

// renderDigestRole renders role, mention tags and optional context_only marker.
func renderDigestLine(lineNum int, m wechat.Message, name string, isGroup bool, loc *time.Location, text string, cls MessageClass, overlap bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d ", lineNum)
	if overlap {
		b.WriteString("[前文] ")
	}
	role := roleLabel(m, name, isGroup)
	if isGroup {
		switch {
		case m.AtSelf:
			role += " [@了我]"
		case atAllMetaSignal(m):
			role += " [@所有人]"
		case m.HasOtherMention || m.AtOthers != "":
			if m.AtOthers != "" {
				role += " [仅@他人: " + m.AtOthers + "]"
			} else {
				role += " [仅@他人]"
			}
		case m.AtAll:
			role += " [@所有人]"
		}
	}
	tag := ""
	if cls == ClassContextOnly {
		tag = " [短回复]"
	}
	if m.Time > 0 {
		ts := time.Unix(m.Time, 0).In(loc).Format("01-02 15:04")
		fmt.Fprintf(&b, "[%s] %s: %s%s", ts, role, text, tag)
	} else {
		fmt.Fprintf(&b, "%s: %s%s", role, text, tag)
	}
	return b.String()
}

// BuildDigest formats filtered messages with 1-based short line numbers
// (#1..#N) and explicit speaker role labels: [我] for self messages and
// [对方: 名称] for others.
func BuildDigest(sessionName string, isGroup bool, msgs []wechat.Message, opts ...DigestOptions) string {
	entries := make([]DigestEntry, len(msgs))
	for i, m := range msgs {
		entries[i] = DigestEntry{Msg: m}
	}
	digest, _ := BuildDigestEntries(sessionName, isGroup, entries, opts...)
	return digest
}

// BuildDigestEntries formats entries (including read-only [前文] overlap lines)
// and returns both the digest text and the structured 1-based line index. The
// returned index covers ONLY lines actually rendered in the digest; line
// numbers are renumbered consecutively after whole-line trimming and MaxRunes
// never cuts a line or UTF-8 sequence mid-way.
func BuildDigestEntries(sessionName string, isGroup bool, entries []DigestEntry, opts ...DigestOptions) (string, []DigestLineMeta) {
	if len(entries) == 0 {
		return "", nil
	}
	o := DigestOptions{MaxLines: digestDefaultMaxLines, MaxRunes: digestDefaultMaxRunes, MaxLineRunes: digestDefaultMaxLineRunes, Location: time.Local}
	if len(opts) > 0 {
		opts[0].applyDefaults(&o)
	}
	name := digestSessionName(sessionName)
	// [前文] overlap entries NEVER carry image side channels: neither native
	// attachments nor side-table captions may be attached or rendered for them.
	normalized := make([]DigestEntry, len(entries))
	for i, ent := range entries {
		if ent.Overlap {
			ent.HasNativeImage = false
			ent.ImageTag = ""
			ent.NativeImageBytes = 0
			ent.ImageSummary = ""
		}
		normalized[i] = ent
	}
	entries = normalized
	type candidate struct {
		ent     DigestEntry
		overlap bool
	}
	cands := make([]candidate, 0, len(entries))
	nonOverlapIdx := make([]int, 0, len(entries))
	for _, ent := range entries {
		if _, ok := formatDigestEntryText(ent, o.MaxLineRunes); !ok {
			continue
		}
		idx := len(cands)
		cands = append(cands, candidate{ent: ent, overlap: ent.Overlap})
		if !ent.Overlap {
			nonOverlapIdx = append(nonOverlapIdx, idx)
		}
	}
	if len(cands) == 0 {
		return "", nil
	}
	// MaxLines bounds native (non-overlap) lines; overlap lines are always kept.
	if o.MaxLines > 0 && len(nonOverlapIdx) > o.MaxLines {
		drop := make(map[int]struct{}, len(nonOverlapIdx)-o.MaxLines)
		for _, idx := range nonOverlapIdx[:len(nonOverlapIdx)-o.MaxLines] {
			drop[idx] = struct{}{}
		}
		kept := make([]candidate, 0, len(cands)-len(drop))
		for i, c := range cands {
			if _, ok := drop[i]; ok {
				continue
			}
			kept = append(kept, c)
		}
		cands = kept
	}
	// Assign provisional sequential per-batch img_1..img_k tags so provisional
	// line lengths cover the real markers before rune-budget trimming.
	nativeTagCounter := 0
	for i := range cands {
		ent := &cands[i].ent
		if !ent.Overlap && ent.Msg.Type == 3 && ent.HasNativeImage {
			nativeTagCounter++
			ent.ImageTag = fmt.Sprintf("img_%d", nativeTagCounter)
		} else {
			ent.ImageTag = ""
		}
	}
	// Render provisional lines to measure the rune budget. If the body exceeds
	// MaxRunes, drop leading WHOLE lines (oldest / [前文] context first) and
	// never slice inside a line or a UTF-8 sequence.
	lines := make([]string, 0, len(cands))
	for i, c := range cands {
		line, _, ok := renderDigestEntry(i+1, c.ent, name, isGroup, o.Location, o.MaxLineRunes)
		if !ok {
			continue
		}
		lines = append(lines, line)
	}
	trimCount := 0
	for len(lines)-trimCount > 1 && o.MaxRunes > 0 {
		total := 0
		for i := trimCount; i < len(lines); i++ {
			total += utf8.RuneCountInString(lines[i])
			if i > trimCount {
				total++
			}
		}
		if total <= o.MaxRunes {
			break
		}
		trimCount++
	}
	if trimCount > 0 {
		if trimCount >= len(cands) {
			trimCount = len(cands) - 1
		}
		cands = cands[trimCount:]
	}
	// Re-index visible native images sequentially from img_1 AFTER trimming so
	// tags never drift across batches or dropped leading lines.
	nativeTagCounter = 0
	for i := range cands {
		ent := &cands[i].ent
		if !ent.Overlap && ent.Msg.Type == 3 && ent.HasNativeImage {
			nativeTagCounter++
			ent.ImageTag = fmt.Sprintf("img_%d", nativeTagCounter)
		} else {
			ent.ImageTag = ""
		}
	}
	// Re-render kept candidates with final consecutive line numbers and build
	// metas only for lines actually displayed.
	bodyLines := make([]string, 0, len(cands))
	metas := make([]DigestLineMeta, 0, len(cands))
	lineNum := 0
	for _, c := range cands {
		nextNum := lineNum + 1
		line, cls, ok := renderDigestEntry(nextNum, c.ent, name, isGroup, o.Location, o.MaxLineRunes)
		if !ok {
			continue
		}
		lineNum = nextNum
		bodyLines = append(bodyLines, line)
		hasNative := !c.overlap && c.ent.Msg.Type == 3 && c.ent.HasNativeImage && c.ent.ImageTag != ""
		tag := ""
		if hasNative {
			tag = c.ent.ImageTag
		}
		metas = append(metas, DigestLineMeta{
			LineNum:        lineNum,
			Msg:            c.ent.Msg,
			IsOverlap:      c.overlap,
			ContextOnly:    cls == ClassContextOnly,
			Kind:           cls,
			ImageSummary:   c.ent.ImageSummary,
			OriginalIndex:  c.ent.OriginalIndex,
			HasNativeImage: hasNative,
			ImageTag:       tag,
		})
	}
	if len(bodyLines) == 0 {
		return "", nil
	}
	body := strings.Join(bodyLines, "\n")
	kind := "私聊"
	if isGroup {
		kind = "群聊"
	}
	header := fmt.Sprintf("会话名称：%s（%s）\n最新消息（已按真实发件人标明 [我] 与 [对方: 名称]）：\n%s", name, kind, body)
	return header, metas
}

func digestSessionName(sessionName string) string {
	name := strings.TrimSpace(sessionName)
	if name == "" {
		name = "未知会话"
	}
	return name
}

// chunkDigestBatches partitions messages into chronological digest batches.
// It is a compatibility wrapper around chunkDigestEntryBatches.
func chunkDigestBatches(sessionName string, isGroup bool, msgs []wechat.Message) []DigestBatch {
	entries := make([]DigestEntry, len(msgs))
	for i, m := range msgs {
		entries[i] = DigestEntry{Msg: m, OriginalIndex: i}
	}
	return chunkDigestEntryBatches(sessionName, isGroup, entries)
}

// chunkDigestEntryBatches partitions entries into chronological digest batches
// using the conservative defaults. It wraps chunkDigestEntryBatchesWithOptions.
func chunkDigestEntryBatches(sessionName string, isGroup bool, entries []DigestEntry) []DigestBatch {
	return chunkDigestEntryBatchesWithOptions(sessionName, isGroup, entries, DigestOptions{
		MaxLines:     digestDefaultMaxLines,
		MaxRunes:     digestDefaultMaxRunes,
		MaxLineRunes: digestDefaultMaxLineRunes,
		Location:     time.Local,
	})
}

// chunkDigestEntryBatchesWithOptions partitions entries into chronological
// batches that each fit inside the configured digest line/rune bounds without
// dropping any whole message. Batches after the first are prefixed with up to
// 2 read-only [前文] trailing entries from the previous batch so
// cross-boundary request/reply pairs stay connected without advancing
// watermarks or allowing tasks on overlap lines. Both batching and final
// construction render through the same renderDigestEntry helper.
func chunkDigestEntryBatchesWithOptions(sessionName string, isGroup bool, entries []DigestEntry, opts DigestOptions) []DigestBatch {
	if len(entries) == 0 {
		return nil
	}
	o := DigestOptions{
		MaxLines:     digestDefaultMaxLines,
		MaxRunes:     digestDefaultMaxRunes,
		MaxLineRunes: digestDefaultMaxLineRunes,
		Location:     time.Local,
	}
	opts.applyDefaults(&o)
	name := digestSessionName(sessionName)
	batches := make([]DigestBatch, 0, (len(entries)+o.MaxLines-1)/o.MaxLines)
	var cur []DigestEntry
	cost := 0
	rawImageBytes := 0
	imageCount := 0
	flush := func() {
		if len(cur) == 0 {
			return
		}
		b := DigestBatch{OwnEntries: cur}
		b.Own = make([]wechat.Message, len(cur))
		for i, e := range cur {
			b.Own[i] = e.Msg
		}
		batches = append(batches, b)
		cur = nil
		cost = 0
		rawImageBytes = 0
		imageCount = 0
	}
	for _, ent := range entries {
		if ent.Overlap {
			ent.HasNativeImage = false
			ent.ImageTag = ""
			ent.NativeImageBytes = 0
			ent.ImageSummary = ""
		}
		computeCost := func(entry DigestEntry) int {
			text, ok := formatDigestEntryText(entry, o.MaxLineRunes)
			if !ok {
				return 0
			}
			cls := classifyDigestEntry(entry)
			rendered := renderDigestLine(0, entry.Msg, name, isGroup, o.Location, text, cls, false)
			return utf8.RuneCountInString(rendered) + digestLinePrefixBudget
		}
		lc := computeCost(ent)
		// Existing line/rune bounds flush first.
		if len(cur) > 0 && (len(cur) >= o.MaxLines || (lc > 0 && cost+lc > o.MaxRunes)) {
			flush()
		}
		// Native image per-batch caps: prefer keeping adjacent text + image
		// together, but flush cleanly before an image that would exceed 4 MiB
		// raw image bytes or an estimated 8 MiB full JSON request payload.
		if isNativeImageEntry(ent) {
			newRaw := rawImageBytes + ent.NativeImageBytes
			newCount := imageCount + 1
			if len(cur) > 0 && (newRaw > maxBatchRawImageBytes ||
				estimateNativeImageJSONPayloadBytes(newRaw, cost+lc, newCount) > maxBatchJSONPayloadBytes) {
				flush()
				newRaw = ent.NativeImageBytes
				newCount = 1
			}
			if newRaw > maxBatchRawImageBytes ||
				estimateNativeImageJSONPayloadBytes(newRaw, lc, 1) > maxBatchJSONPayloadBytes {
				// A single entry over the hard cap can never be sent with its
				// image; drop only the native attachment (never exceed 8 MiB).
				ent.HasNativeImage = false
				ent.ImageTag = ""
				ent.NativeImageBytes = 0
				lc = computeCost(ent)
			} else {
				rawImageBytes = newRaw
				imageCount = newCount
			}
		}
		cur = append(cur, ent)
		cost += lc
	}
	flush()
	for i := range batches {
		b := &batches[i]
		b.Entries = make([]DigestEntry, 0, len(b.OwnEntries)+2)
		if i > 0 {
			prevOwn := batches[i-1].OwnEntries
			start := len(prevOwn) - 2
			if start < 0 {
				start = 0
			}
			for _, pm := range prevOwn[start:] {
				oe := pm
				oe.Overlap = true
				// [前文] overlap lines never attach or render image side channels.
				oe.HasNativeImage = false
				oe.ImageTag = ""
				oe.NativeImageBytes = 0
				oe.ImageSummary = ""
				b.Entries = append(b.Entries, oe)
				b.OverlapEntries = append(b.OverlapEntries, oe)
				b.Overlap = append(b.Overlap, oe.Msg)
			}
		}
		b.Entries = append(b.Entries, b.OwnEntries...)
	}
	return batches
}

func isNativeImageEntry(ent DigestEntry) bool {
	return !ent.Overlap && ent.Msg.Type == 3 && ent.HasNativeImage
}

// base64EncodedLen returns the exact standard base64 length with padding.
func base64EncodedLen(n int) int {
	if n <= 0 {
		return 0
	}
	return ((n + 2) / 3) * 4
}

// estimateNativeImageJSONPayloadBytes conservatively bounds the full JSON
// request size for one batch carrying native images (base64 image data URLs,
// binder markers, digest text and prompt/context overhead).
func estimateNativeImageJSONPayloadBytes(rawImageBytes, digestRunes, imageCount int) int {
	if rawImageBytes < 0 {
		rawImageBytes = 0
	}
	if digestRunes < 0 {
		digestRunes = 0
	}
	if imageCount < 0 {
		imageCount = 0
	}
	return base64EncodedLen(rawImageBytes) +
		digestRunes*4 +
		imageCount*160 +
		nativeImageJSONOverheadBytes
}

func (o *DigestOptions) applyDefaults(dst *DigestOptions) {
	if o.MaxLines > 0 {
		dst.MaxLines = o.MaxLines
	}
	if o.MaxRunes > 0 {
		dst.MaxRunes = o.MaxRunes
	}
	if o.MaxLineRunes > 0 {
		dst.MaxLineRunes = o.MaxLineRunes
	}
	if o.Location != nil {
		dst.Location = o.Location
	}
}

func roleLabel(m wechat.Message, sessionName string, isGroup bool) string {
	if m.IsSelf {
		return "[我]"
	}
	// Prefer the resolved display name (contact remark / chat_room card /
	// nickname / stranger) over the raw wxid sender when available.
	sender := strings.TrimSpace(m.SenderName)
	if sender == "" || sender == "我" {
		sender = strings.TrimSpace(m.Sender)
	}
	if sender == "" || sender == "我" {
		sender = sessionName
	}
	return "[对方: " + sender + "]"
}
