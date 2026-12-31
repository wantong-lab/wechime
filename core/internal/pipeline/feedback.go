package pipeline

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

const (
	feedbackMaxCandidates       = 30
	feedbackDedupTitleThreshold = 0.75
	feedbackThemeThreshold      = 0.30
	feedbackThemeNoAnchor       = 0.40
	feedbackScoreThreshold      = 0.35
)

var (
	feedbackRolePlaceholderRe    = regexp.MustCompile(`other\d+`)
	feedbackRawRolePlaceholderRe = regexp.MustCompile(`(?i)\b(?:self|other_\d+)\b`)
	feedbackActionRequestRe      = regexp.MustCompile(`(请|麻烦|需要|负责|提交|报送|上交|完成|准备|整理|撰写|编写|上传|下载|修改|修改|报名|参加|预约|续期|续费|办理|缴费|回复|确认|跟进|安排|联系|发送|发给|发我|发给我|发过来|发一下|给一下|给我|填写|处理|修复|更新|核对|检查|打印|签字|盖章|交付|汇报|开会|会议|截止|之前|以前|尽快|记得|提醒|通知|汇总|统计|审核|审批|交给|帮我|帮忙|做一下|弄一下|看一下|查一下|问一下|来一下|能不能|能否|可不可以|务必|必须|按时|期限|时间)`)
)

// feedbackStopPhrases are normalized via NormalizeTitle before matching;
// they are stripped from both task titles and message text for retrieval.
var feedbackStopPhrases = []string{
	"与我无关",
	"不是我做",
	"他人负责的分工",
	"他人负责",
	"无需我跟进",
	"无需跟进",
	"纯背景通知",
	"纯背景",
	"好的",
	"收到",
	"谢谢",
	"跟进",
	"处理一下",
}

// unaddressedSelfCommitmentPhrases is the deterministic positive table for
// self-authored commitments that omit an explicit subject ("我"). Such
// messages are strong positive signals and must skip feedback retrieval.
var unaddressedSelfCommitmentPhrases = []string{
	"下午发你", "上午发你", "晚上发你", "今天发你", "明天发你",
	"今天提交", "今天交", "今天发", "明天提交", "明天交",
	"马上弄", "马上发", "马上处理", "马上改", "马上做", "马上给",
	"等会给", "等会发", "等会弄", "等会处理", "等会做",
	"稍后发", "稍后给", "稍后处理", "稍后弄", "稍后做",
	"晚点发", "晚点给", "晚点处理", "晚点弄",
	"待会发", "待会给", "待会弄", "待会处理",
	"一会儿发", "一会儿弄", "一会儿给", "一会儿处理",
	"这就发", "这就弄", "这就处理", "这就给",
	"下午发", "上午发", "晚上发", "下午给", "上午给", "晚上给",
}

// cleanTokens normalizes text with NormalizeTitle and strips generic
// dismiss stop phrases, anonymous role placeholders and pure digit strings.
func isASCIILetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
}

func isASCIIDigit(r rune) bool { return r >= '0' && r <= '9' }

// digitRunIsIdentifierPart reports whether a pure digit run is attached to an
// ASCII identifier (A1, PRJ-777, CVE_2026) rather than being a standalone
// numeric string removed by cleanTokens.
func digitRunIsIdentifierPart(raw []rune, start, end int) bool {
	if start > 0 {
		if isASCIILetter(raw[start-1]) || isASCIIDigit(raw[start-1]) {
			return true
		}
		if (raw[start-1] == '-' || raw[start-1] == '_') && start >= 2 && isASCIILetter(raw[start-2]) {
			return true
		}
	}
	if end < len(raw) {
		if isASCIILetter(raw[end]) || isASCIIDigit(raw[end]) {
			return true
		}
		if (raw[end] == '-' || raw[end] == '_') && end+1 < len(raw) && isASCIILetter(raw[end+1]) {
			return true
		}
	}
	return false
}

func stripStandaloneDigits(s string) string {
	r := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(r); {
		if isASCIIDigit(r[i]) {
			j := i
			for j < len(r) && isASCIIDigit(r[j]) {
				j++
			}
			if digitRunIsIdentifierPart(r, i, j) {
				b.WriteRune(r[i])
				i++
				continue
			}
			i = j
			continue
		}
		b.WriteRune(r[i])
		i++
	}
	return b.String()
}

func cleanTokens(s string) string {
	// Strip standalone anonymous role placeholders before punctuation/space
	// normalization joins adjacent tokens, and drop standalone pure digit
	// strings while preserving identifiers such as PRJ-777 / A1. The shared
	// credential placeholder is semantic noise for similarity scoring and must
	// not dilute a legitimate match for a message carrying a temp password.
	pre := strings.ReplaceAll(s, redact.ChatCredentialPlaceholder, " ")
	pre = feedbackRawRolePlaceholderRe.ReplaceAllString(pre, " ")
	pre = stripStandaloneDigits(pre)
	t := NormalizeTitle(pre)
	if t == "" {
		return ""
	}
	t = feedbackRolePlaceholderRe.ReplaceAllString(t, "")
	t = strings.TrimPrefix(t, "self")
	for _, phrase := range feedbackStopPhrases {
		p := NormalizeTitle(phrase)
		if p != "" {
			t = strings.ReplaceAll(t, p, "")
		}
	}
	return t
}

// bigramSet returns the adjacent 2-rune bigram set of cleanTokens(s). Strings
// with fewer than 2 runes return an empty set.
func bigramSet(s string) map[string]struct{} {
	out := map[string]struct{}{}
	r := []rune(cleanTokens(s))
	if len(r) < 2 {
		return out
	}
	for i := 0; i+1 < len(r); i++ {
		out[string(r[i:i+2])] = struct{}{}
	}
	return out
}

// overlapStats returns the count of shared bigrams and the number of distinct
// matched characters in a covered by those shared bigrams. Counting distinct
// characters prevents a short repeated phrase such as "报价报价" (2 bigrams but
// only 2 distinct characters) from falsely qualifying as a semantic match.
func overlapStats(a, b string) (int, int) {
	ra := []rune(cleanTokens(a))
	rb := []rune(cleanTokens(b))
	if len(ra) < 2 || len(rb) < 2 {
		return 0, 0
	}
	sb := make(map[string]struct{}, len(rb)-1)
	for i := 0; i+1 < len(rb); i++ {
		sb[string(rb[i:i+2])] = struct{}{}
	}
	shared := map[string]struct{}{}
	covered := map[rune]struct{}{}
	for i := 0; i+1 < len(ra); i++ {
		bg := string(ra[i : i+2])
		if _, ok := sb[bg]; ok {
			shared[bg] = struct{}{}
			covered[ra[i]] = struct{}{}
			covered[ra[i+1]] = struct{}{}
		}
	}
	return len(shared), len(covered)
}

// bigramSim returns the Dice bigram similarity of a and b after cleanTokens.
// If either bigram set is empty it returns 0 (never 1 for two empty strings).
func bigramSim(a, b string) float64 {
	sa := bigramSet(a)
	sb := bigramSet(b)
	if len(sa) == 0 || len(sb) == 0 {
		return 0
	}
	inter := 0
	for bg := range sa {
		if _, ok := sb[bg]; ok {
			inter++
		}
	}
	return 2 * float64(inter) / float64(len(sa)+len(sb))
}

func evalPair(a, b string) (float64, int, int) {
	sim := bigramSim(a, b)
	if sim == 0 {
		return 0, 0, 0
	}
	ob, or := overlapStats(a, b)
	return sim, ob, or
}

func renderedAuthoredPrefix(m wechat.Message, maxLineRunes int) (string, bool) {
	if m.AppMsgNoise || m.Type == 3 || m.Type == 47 || m.Type == 10000 || m.Type == 10002 {
		return "", false
	}
	var body string
	switch m.Type {
	case 1:
		raw := strings.TrimSpace(m.Content)
		if raw == "" || placeholderOnlyRe.MatchString(raw) {
			return "", false
		}
		body = collapseDigestText(redact.ScrubChatText(raw))
	case 49:
		if m.Quote == nil {
			// Non-quote appmsgs are links/files/cards; their display text and
			// attachment names are not sender-authored plain text.
			return "", false
		}
		body = collapseDigestText(redact.ScrubChatText(wechat.QuoteReplyBody(m.Content, m.Quote)))
		if body == "" || placeholderOnlyRe.MatchString(body) {
			return "", false
		}
	default:
		return "", false
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", false
	}
	if maxLineRunes > 0 {
		if r := []rune(body); len(r) > maxLineRunes {
			body = string(r[:maxLineRunes])
		}
	}
	body = strings.TrimSpace(body)
	return body, body != ""
}

func collectVisibleCandidateTexts(metas []DigestLineMeta, maxLineRunes int) []string {
	out := make([]string, 0, len(metas))
	for _, meta := range metas {
		if meta.IsOverlap {
			continue
		}
		if body, ok := renderedAuthoredPrefix(meta.Msg, maxLineRunes); ok && cleanTokens(body) != "" {
			out = append(out, body)
		}
	}
	return out
}

func visibleDigestTexts(metas []DigestLineMeta, maxLineRunes int) []string {
	out := make([]string, 0, len(metas))
	for _, meta := range metas {
		ent := DigestEntry{
			Msg: meta.Msg, Overlap: meta.IsOverlap, ImageSummary: meta.ImageSummary,
			OriginalIndex: meta.OriginalIndex, HasNativeImage: meta.HasNativeImage, ImageTag: meta.ImageTag,
		}
		if text, ok := formatDigestEntryText(ent, maxLineRunes); ok && strings.TrimSpace(text) != "" {
			out = append(out, text)
		}
	}
	return out
}

func aliasWithActionContext(body string, selfNames []string) bool {
	lower := strings.ToLower(strings.TrimSpace(body))
	if lower == "" || !feedbackActionRequestRe.MatchString(body) {
		return false
	}
	for _, raw := range selfNames {
		alias := strings.ToLower(strings.TrimSpace(raw))
		if alias == "" || alias == "我" {
			continue
		}
		if strings.Contains(lower, alias) {
			return true
		}
	}
	return false
}

func hasUnaddressedSelfCommitment(body string) bool {
	body = strings.TrimSpace(body)
	if body == "" {
		return false
	}
	for _, phrase := range unaddressedSelfCommitmentPhrases {
		if strings.Contains(body, phrase) {
			return true
		}
	}
	return false
}

func batchHasStrongPositiveSignal(metas []DigestLineMeta, selfNames []string, maxLineRunes int) bool {
	for _, meta := range metas {
		if meta.IsOverlap {
			continue
		}
		m := meta.Msg
		if m.AtSelf || atAllMetaSignal(m) || isSelfClaimMessage(m) {
			return true
		}
		body, ok := renderedAuthoredPrefix(m, maxLineRunes)
		if !ok {
			continue
		}
		if aliasWithActionContext(body, selfNames) {
			return true
		}
		if m.IsSelf && hasUnaddressedSelfCommitment(body) {
			return true
		}
	}
	return false
}

func batchHasImageSignal(batchImages []llm.DigestImage, metas []DigestLineMeta) bool {
	if len(batchImages) > 0 {
		return true
	}
	for _, meta := range metas {
		if meta.HasNativeImage || strings.TrimSpace(meta.ImageSummary) != "" {
			return true
		}
	}
	return false
}

func feedbackAnonymousRole(cm wechat.DismissContextMessage) string {
	role := strings.TrimSpace(cm.Role)
	if role == "" {
		role = strings.TrimSpace(cm.Sender)
	}
	if role == "self" || strings.HasPrefix(role, "other_") {
		ok := len(role) > len("other_")
		for _, r := range strings.TrimPrefix(role, "other_") {
			if r < '0' || r > '9' {
				ok = false
				break
			}
		}
		if role == "self" || ok {
			return role
		}
	}
	if cm.IsSelf {
		return "self"
	}
	return "other_1"
}

func formatFeedbackLine(role, content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	if role == "" {
		return content
	}
	return role + ": " + content
}

func parseStoredFeedbackContext(raw string) []wechat.DismissContextMessage {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		return nil
	}
	var msgs []wechat.DismissContextMessage
	if err := json.Unmarshal([]byte(raw), &msgs); err != nil {
		return nil
	}
	return msgs
}

type feedbackRankedCandidate struct {
	fb      store.DismissFeedback
	example llm.FeedbackExample
	score   float64
}

func scoreFeedbackCandidate(fb store.DismissFeedback, msgTexts []string, now time.Time) (llm.FeedbackExample, float64, bool) {
	msgs := parseStoredFeedbackContext(fb.ContextJSON)
	anchorContent := ""
	anchorRole := ""
	neighborTexts := make([]string, 0, len(msgs))
	neighborLines := make([]string, 0, len(msgs))
	anchorIdx := -1
	for i, cm := range msgs {
		if cm.IsAnchor && strings.TrimSpace(redact.ScrubChatText(cm.Content)) != "" {
			anchorIdx = i
			break
		}
	}
	if anchorIdx < 0 && fb.ContextStatus == store.FeedbackContextCaptured {
		for i, cm := range msgs {
			if strings.TrimSpace(redact.ScrubChatText(cm.Content)) != "" {
				anchorIdx = i
				break
			}
		}
	}
	for i, cm := range msgs {
		content := strings.TrimSpace(redact.ScrubChatText(cm.Content))
		if content == "" {
			continue
		}
		role := feedbackAnonymousRole(cm)
		if i == anchorIdx {
			anchorContent = content
			anchorRole = role
			continue
		}
		neighborTexts = append(neighborTexts, content)
		neighborLines = append(neighborLines, formatFeedbackLine(role, content))
	}
	hasValidAnchor := fb.ContextStatus == store.FeedbackContextCaptured && anchorContent != ""
	title := previewRunes(redact.ScrubChatText(fb.TaskTitle), 120)
	reason := redact.ScrubChatText(fb.Reason)
	if strings.TrimSpace(title) == "" || strings.TrimSpace(reason) == "" {
		return llm.FeedbackExample{}, 0, false
	}
	ageDays := now.Sub(time.Unix(fb.UpdatedAt, 0)).Hours() / 24
	if ageDays < 0 {
		ageDays = 0
	}
	recency := 1 - ageDays/180
	if recency < 0 {
		recency = 0
	}
	if recency > 1 {
		recency = 1
	}
	bestScore := 0.0
	qualified := false
	for _, msg := range msgTexts {
		if strings.TrimSpace(msg) == "" {
			continue
		}
		titleSim, titleOB, titleOR := evalPair(msg, fb.TaskTitle)
		anchorSim, anchorOB, anchorOR := 0.0, 0, 0
		if hasValidAnchor {
			anchorSim, anchorOB, anchorOR = evalPair(msg, anchorContent)
		}
		theme, overlapBigrams, overlapRunes := titleSim, titleOB, titleOR
		if hasValidAnchor && anchorSim > titleSim {
			theme, overlapBigrams, overlapRunes = anchorSim, anchorOB, anchorOR
		}
		neighborSim := 0.0
		if len(neighborTexts) > 0 {
			total := 0.0
			for _, nt := range neighborTexts {
				total += bigramSim(msg, nt)
			}
			neighborSim = total / float64(len(neighborTexts))
		}
		reasonSim := bigramSim(msg, fb.Reason)
		score := 0.60*theme + 0.20*neighborSim + 0.10*reasonSim + 0.10*recency
		if overlapBigrams < 2 || overlapRunes < 4 {
			continue
		}
		if hasConflictingIdentifiers(msg, fb.TaskTitle+" "+anchorContent) {
			continue
		}
		themeThreshold := feedbackThemeThreshold
		if !hasValidAnchor {
			themeThreshold = feedbackThemeNoAnchor
		}
		if theme < themeThreshold || score < feedbackScoreThreshold {
			continue
		}
		if !qualified || score > bestScore {
			qualified = true
			bestScore = score
		}
	}
	if !qualified {
		return llm.FeedbackExample{}, 0, false
	}
	ex := llm.FeedbackExample{
		TaskTitle: title,
		Reason:    reason,
	}
	if anchorContent != "" {
		ex.Anchor = formatFeedbackLine(anchorRole, anchorContent)
	}
	if len(neighborLines) > 0 {
		ex.Neighbors = neighborLines
	}
	return ex, bestScore, true
}

func normalizedFeedbackTitleSimilarity(a, b string) float64 {
	na := NormalizeTitle(a)
	nb := NormalizeTitle(b)
	if na == "" && nb == "" {
		return 1
	}
	if na == "" || nb == "" {
		return 0
	}
	return Similarity(na, nb)
}

func selectFeedbackCandidates(ranked []feedbackRankedCandidate) []feedbackRankedCandidate {
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].fb.UpdatedAt != ranked[j].fb.UpdatedAt {
			return ranked[i].fb.UpdatedAt > ranked[j].fb.UpdatedAt
		}
		return ranked[i].fb.ID < ranked[j].fb.ID
	})
	selected := make([]feedbackRankedCandidate, 0, len(ranked))
	for _, cand := range ranked {
		dup := false
		for _, kept := range selected {
			if normalizedFeedbackTitleSimilarity(cand.fb.TaskTitle, kept.fb.TaskTitle) >= feedbackDedupTitleThreshold {
				dup = true
				break
			}
		}
		if !dup {
			selected = append(selected, cand)
		}
	}
	return selected
}

// retrieveFeedbackExamples applies all deterministic skip gates, queries and
// scores same-chat feedback, dedups by normalized title, and returns ranked
// prompt examples. Local query failures degrade to no feedback when the
// parent context is still valid.
func (o *Orchestrator) retrieveFeedbackExamples(
	ctx context.Context,
	account, talker string,
	isGroup, updatesOnly bool,
	batchImages []llm.DigestImage,
	metas []DigestLineMeta,
	selfNames []string,
	maxLineRunes int,
	now time.Time,
) []llm.FeedbackExample {
	if !isGroup || updatesOnly {
		return nil
	}
	if batchHasImageSignal(batchImages, metas) {
		return nil
	}
	msgTexts := collectVisibleCandidateTexts(metas, maxLineRunes)
	if len(msgTexts) == 0 {
		return nil
	}
	if batchHasStrongPositiveSignal(metas, selfNames, maxLineRunes) {
		return nil
	}
	candidates, err := o.store.ListDismissFeedbackCandidates(ctx, account, talker, now.Unix(), feedbackMaxCandidates)
	if err != nil {
		if ctx.Err() == nil {
			o.logger.Debug("dismiss feedback retrieval degraded without examples")
		}
		return nil
	}
	if len(candidates) == 0 {
		return nil
	}
	ranked := make([]feedbackRankedCandidate, 0, len(candidates))
	for _, fb := range candidates {
		ex, score, ok := scoreFeedbackCandidate(fb, msgTexts, now)
		if !ok {
			continue
		}
		ranked = append(ranked, feedbackRankedCandidate{fb: fb, example: ex, score: score})
	}
	if len(ranked) == 0 {
		return nil
	}
	selected := selectFeedbackCandidates(ranked)
	examples := make([]llm.FeedbackExample, 0, len(selected))
	for _, cand := range selected {
		examples = append(examples, cand.example)
	}
	return examples
}

// ---- Output post-validation against history-only dates / identifiers ----

type feedbackPollutionFilter struct {
	ref   time.Time
	dates map[string]struct{}
	ids   map[string]struct{}
}

func stripFeedbackRolePrefix(s string) string {
	return llm.StripFeedbackRolePrefixForValidation(s)
}

func feedbackHistoryTexts(rendered []llm.FeedbackExample) []string {
	texts := make([]string, 0, len(rendered)*4)
	for _, ex := range rendered {
		if s := strings.TrimSpace(ex.TaskTitle); s != "" {
			texts = append(texts, s)
		}
		if s := strings.TrimSpace(ex.Reason); s != "" {
			texts = append(texts, s)
		}
		if s := stripFeedbackRolePrefix(ex.Anchor); s != "" {
			texts = append(texts, s)
		}
		for _, n := range ex.Neighbors {
			if s := stripFeedbackRolePrefix(n); s != "" {
				texts = append(texts, s)
			}
		}
	}
	return texts
}

func addTimeKey(out map[string]struct{}, period string, h, m int) {
	h = adjustPeriod(period, h)
	if validHM(h, m) {
		out["t:"+strconv.Itoa(h)+":"+pad2(m)] = struct{}{}
	}
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

func extractFeedbackDateTimeKeys(text string, ref time.Time) map[string]struct{} {
	out := map[string]struct{}{}
	if strings.TrimSpace(text) == "" {
		return out
	}
	today := dateOnly(ref)
	// Explicit ISO dates (with optional range endpoint).
	for _, m := range isoDateRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 4 {
			continue
		}
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		da, _ := strconv.Atoi(m[3])
		if d, ok := dateAt(y, time.Month(mo), da, today.Location()); ok {
			out["d:"+d.Format("2006-01-02")] = struct{}{}
		}
		if len(m) >= 7 && strings.TrimSpace(m[6]) != "" {
			ey := y
			if strings.TrimSpace(m[4]) != "" {
				ey, _ = strconv.Atoi(m[4])
			}
			em := mo
			if strings.TrimSpace(m[5]) != "" {
				em, _ = strconv.Atoi(m[5])
			}
			ed, _ := strconv.Atoi(m[6])
			if d, ok := dateAt(ey, time.Month(em), ed, today.Location()); ok {
				out["d:"+d.Format("2006-01-02")] = struct{}{}
			}
		}
	}
	// Chinese month/day dates (with optional range endpoint).
	for _, m := range cnDateRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 3 {
			continue
		}
		mo, _ := strconv.Atoi(m[1])
		da, _ := strconv.Atoi(m[2])
		if d, ok := inferYear(mo, da, today); ok {
			out["d:"+d.Format("2006-01-02")] = struct{}{}
		}
		if len(m) >= 5 && strings.TrimSpace(m[4]) != "" {
			em := mo
			if strings.TrimSpace(m[3]) != "" {
				em, _ = strconv.Atoi(m[3])
			}
			ed, _ := strconv.Atoi(m[4])
			if d, ok := inferYear(em, ed, today); ok {
				out["d:"+d.Format("2006-01-02")] = struct{}{}
			}
		}
	}
	// Short MM-DD / MM/DD dates.
	for _, loc := range mdDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := loc[0], loc[1]
		if start > 0 {
			prev := text[start-1]
			if isDigitByte(prev) || prev == '-' || prev == '/' {
				continue
			}
		}
		if end < len(text) && (isDigitByte(text[end]) || text[end] == '-' || text[end] == '/') {
			continue
		}
		mo, _ := strconv.Atoi(matchGroup(text, loc, 1))
		da, _ := strconv.Atoi(matchGroup(text, loc, 2))
		if d, ok := inferYear(mo, da, today); ok {
			out["d:"+d.Format("2006-01-02")] = struct{}{}
		}
		if ed, _ := strconv.Atoi(matchGroup(text, loc, 4)); ed > 0 && ed <= 31 {
			em := mo
			if v := matchGroup(text, loc, 3); v != "" {
				em, _ = strconv.Atoi(v)
			}
			if d, ok := inferYear(em, ed, today); ok {
				out["d:"+d.Format("2006-01-02")] = struct{}{}
			}
		}
	}
	// Relative date words are compared literally to avoid cross-day guessing.
	for _, m := range relativeTodayRe.FindAllString(text, -1) {
		out["rel:"+m] = struct{}{}
	}
	for _, m := range relativeTomorrow.FindAllString(text, -1) {
		out["rel:"+m] = struct{}{}
	}
	for _, literal := range []string{"大后天", "后天"} {
		if strings.Contains(text, literal) {
			out["rel:"+literal] = struct{}{}
		}
	}
	for _, m := range weekdayRe.FindAllString(text, -1) {
		out["rel:"+m] = struct{}{}
	}
	// Explicit clock times normalized to 24-hour HH:MM.
	for _, m := range timeRangeRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 6 {
			continue
		}
		sh, _ := strconv.Atoi(m[2])
		sm, _ := strconv.Atoi(m[3])
		eh, _ := strconv.Atoi(m[4])
		em, _ := strconv.Atoi(m[5])
		addTimeKey(out, m[1], sh, sm)
		if eh == 24 && em == 0 {
			eh, em = 23, 59
		}
		addTimeKey(out, m[1], eh, em)
	}
	for _, m := range singleTimeRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 4 {
			continue
		}
		h, _ := strconv.Atoi(m[2])
		mi, _ := strconv.Atoi(m[3])
		if h == 24 && mi == 0 {
			h, mi = 23, 59
		}
		addTimeKey(out, m[1], h, mi)
	}
	for _, m := range cnClockRe.FindAllStringSubmatch(text, -1) {
		if len(m) < 4 {
			continue
		}
		h, ok := parseCNNumber(m[2])
		if !ok {
			continue
		}
		mi := 0
		if strings.TrimSpace(m[3]) == "半" {
			mi = 30
		} else if len(m) >= 5 && strings.TrimSpace(m[4]) != "" {
			if v, ok2 := parseCNNumber(m[4]); ok2 {
				mi = v
			}
		}
		addTimeKey(out, m[1], h, mi)
	}
	return out
}

var (
	feedbackRoleTokenRe              = regexp.MustCompile(`^(?:self|other_?\d+)$`)
	feedbackASCIIIDTokenRe           = regexp.MustCompile(`[A-Za-z0-9]+(?:[-_][A-Za-z0-9]+)*`)
	feedbackISODateTimeSpanRe        = regexp.MustCompile(`(?i)\b(?:19|20)\d{2}[-/](?:0?[1-9]|1[0-2])[-/](?:0?[1-9]|[12]\d|3[01])(?:[t ]\d{1,2}:\d{2}(?::\d{2})?(?:\.\d+)?(?:z|[+-]\d{2}:?\d{2})?)?\b`)
	feedbackISODateLikeRe            = regexp.MustCompile(`^(?:19|20)\d{2}[-_/](?:0?[1-9]|1[0-2])[-_/](?:0?[1-9]|[12]\d|3[01])(?:t\d{1,2}(?::\d{2}){0,2})?$`)
	feedbackPrefixedIDTokenRe        = regexp.MustCompile(`(?i)(?:订单号?|单号|编号|项目号?|工单号?|合同号?|任务号?|需求号?|#)\s*[-_.:：]?\s*([A-Za-z]{0,12}[-_.]?[0-9][A-Za-z0-9_-]*|[0-9]{2,})`)
	feedbackEnglishPrefixedIDTokenRe = regexp.MustCompile(`(?i)\b(?:PRJ|ORD|CVE|NO|ID)\b\s*[-_.:：]?\s*([A-Za-z]{0,12}[-_.]?[0-9][A-Za-z0-9_-]*|[0-9]{2,})`)
)

// feedbackPrefixedCoreID extracts the unprefixed high-confidence core of a
// prefixed historical/order identifier (e.g. ORD-20269988 -> 20269988) so a
// model that strips the prefix cannot bypass history-only interception.
func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func feedbackPrefixedCoreID(tok string) (string, bool) {
	i := 0
	for i < len(tok) && tok[i] >= 'a' && tok[i] <= 'z' {
		i++
	}
	if i == 0 || i >= len(tok) {
		return "", false
	}
	hasPrefixSeparator := tok[i] == '-' || tok[i] == '_' || tok[i] == '.'
	rest := strings.TrimLeft(tok[i:], "-_.")
	if rest == "" || rest == tok {
		return "", false
	}
	hasDigit := false
	for j := 0; j < len(rest); j++ {
		c := rest[j]
		if c >= '0' && c <= '9' {
			hasDigit = true
			continue
		}
		if (c >= 'a' && c <= 'z') || c == '-' || c == '_' {
			continue
		}
		return "", false
	}
	if !hasDigit || feedbackISODateLikeRe.MatchString(rest) {
		return "", false
	}
	if allASCIIDigits(rest) {
		// Explicit prefixed order/tracking IDs (SO-12345, PO-12345) may carry
		// a 5-digit numeric core. Bare 5-digit numbers without a prefix
		// separator are never promoted into history-only identifiers.
		if len(rest) < 5 || (len(rest) == 5 && !hasPrefixSeparator) {
			return "", false
		}
		return rest, true
	}
	if len(rest) < 6 {
		return "", false
	}
	return rest, true
}

// extractFeedbackIdentifierTokens deliberately recognizes ONLY high-confidence
// business/project/order/alphanumeric IDs. Single generic Chinese characters
// such as "一" in "看一下" or "一份周报" must never become history-only IDs
// that kill unrelated normal tasks or advance watermarks. ISO dates and
// datetimes are date evidence (extractFeedbackDateTimeKeys), never IDs.
func extractFeedbackIdentifierTokens(text string) map[string]struct{} {
	out := map[string]struct{}{}
	add := func(raw string) {
		tok := strings.ToLower(strings.TrimSpace(raw))
		if tok == "" || feedbackRoleTokenRe.MatchString(tok) || feedbackISODateLikeRe.MatchString(tok) {
			return
		}
		out[tok] = struct{}{}
		if core, ok := feedbackPrefixedCoreID(tok); ok {
			out[core] = struct{}{}
		}
	}
	// Remove ISO date/datetime spans before identifier tokenization so a date
	// such as 2026-12-31 or 2026/12/31 can never become a history-only ID.
	stripped := feedbackISODateTimeSpanRe.ReplaceAllString(text, " ")
	for _, tok := range feedbackASCIIIDTokenRe.FindAllString(stripped, -1) {
		hasLetter, hasDigit := false, false
		for _, r := range tok {
			if isASCIILetter(r) {
				hasLetter = true
			}
			if isASCIIDigit(r) {
				hasDigit = true
			}
		}
		if hasDigit && (hasLetter || strings.ContainsAny(tok, "-_") || len(tok) >= 6) {
			add(tok)
		}
	}
	for _, m := range feedbackPrefixedIDTokenRe.FindAllStringSubmatch(stripped, -1) {
		if len(m) > 1 {
			add(m[1])
		}
	}
	for _, m := range feedbackEnglishPrefixedIDTokenRe.FindAllStringSubmatch(stripped, -1) {
		if len(m) > 1 {
			add(m[1])
		}
	}
	return out
}

func subtractKeySet(a, b map[string]struct{}) map[string]struct{} {
	out := map[string]struct{}{}
	for k := range a {
		if _, ok := b[k]; !ok {
			out[k] = struct{}{}
		}
	}
	return out
}

func newFeedbackPollutionFilter(rendered []llm.FeedbackExample, currentTexts []string, now time.Time) *feedbackPollutionFilter {
	if len(rendered) == 0 {
		return nil
	}
	historyText := strings.Join(feedbackHistoryTexts(rendered), "\n")
	currentText := strings.Join(currentTexts, "\n")
	histDates := extractFeedbackDateTimeKeys(historyText, now)
	curDates := extractFeedbackDateTimeKeys(currentText, now)
	histIDs := extractFeedbackIdentifierTokens(historyText)
	curIDs := extractFeedbackIdentifierTokens(currentText)
	return &feedbackPollutionFilter{
		ref:   now,
		dates: subtractKeySet(histDates, curDates),
		ids:   subtractKeySet(histIDs, curIDs),
	}
}

func (f *feedbackPollutionFilter) pollutes(text string) bool {
	if f == nil || strings.TrimSpace(text) == "" {
		return false
	}
	if len(f.dates) > 0 {
		for k := range extractFeedbackDateTimeKeys(text, f.ref) {
			if _, hit := f.dates[k]; hit {
				return true
			}
		}
	}
	if len(f.ids) > 0 {
		for tok := range extractFeedbackIdentifierTokens(text) {
			if _, hit := f.ids[tok]; hit {
				return true
			}
		}
	}
	return false
}
