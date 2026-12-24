package pipeline

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"wx-todo-studio/core/internal/wechat"
)

var (
	placeholderOnlyRe = regexp.MustCompile(`^(\[[^\]\r\n]{1,24}\]\s*)+$`)
	laughRe           = regexp.MustCompile(`^[哈呵嘿]{2,}$`)
	ackWords          = map[string]struct{}{
		"收到": {}, "收到了": {}, "好的": {}, "好滴": {}, "好嘞": {}, "好": {},
		"嗯": {}, "嗯嗯": {}, "哦": {}, "哦哦": {}, "噢": {}, "喔": {},
		"ok": {}, "okk": {}, "okok": {}, "okay": {},
		"谢谢": {}, "谢谢啦": {}, "感谢": {}, "多谢": {}, "谢啦": {},
		"行": {}, "行吧": {}, "可以": {}, "对": {}, "对的": {}, "是的": {},
		"没问题": {}, "辛苦了": {}, "辛苦": {},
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

// IsNoiseContent reports whether content is non-text, empty, a placeholder, an
// advertisement signal, or a single-word acknowledgement.
func (f *NoiseFilter) IsNoiseContent(content string, localType int) bool {
	switch localType {
	case 10000, 10002, 47: // system notice, revoke notice, sticker
		return true
	}
	s := strings.TrimSpace(content)
	if s == "" {
		return true
	}
	if placeholderOnlyRe.MatchString(s) {
		return true
	}
	for _, sig := range adMessageSignals {
		if strings.Contains(s, sig) {
			return true
		}
	}
	norm := normalizeAckText(s)
	if norm == "" {
		return true
	}
	return isAckOnly(norm)
}

// isAckOnly recognizes single acknowledgement words and short combinations
// such as "好的谢谢" or "哎呀好滴", while leaving actionable sentences intact.
func isAckOnly(norm string) bool {
	if norm == "" {
		return true
	}
	if _, ok := ackWords[norm]; ok {
		return true
	}
	if laughRe.MatchString(norm) {
		return true
	}
	rest := norm
	for _, interj := range ackInterjections {
		for strings.HasPrefix(rest, interj) && len(rest) > len(interj) {
			rest = rest[len(interj):]
		}
	}
	if rest != norm {
		if _, ok := ackWords[rest]; ok {
			return true
		}
		if laughRe.MatchString(rest) {
			return true
		}
	}
	// Greedy longest-match decomposition into ack words.
	words := make([]string, 0, len(ackWords))
	for w := range ackWords {
		words = append(words, w)
	}
	sort.Slice(words, func(i, j int) bool { return len(words[i]) > len(words[j]) })
	remaining := rest
	matched := false
	for remaining != "" {
		progressed := false
		for _, w := range words {
			if strings.HasPrefix(remaining, w) {
				remaining = remaining[len(w):]
				matched = true
				progressed = true
				break
			}
		}
		if !progressed {
			return false
		}
	}
	return matched
}

// IsNoiseMessage reports whether one decoded message should be dropped.
// Structured local_type=49 noise subtypes (transfers, red packets, video
// channels, activity cards) are dropped deterministically while parsed quote
// replies, files, links/mini-programs and merged forwards pass through with
// their readable DisplayText.
func (f *NoiseFilter) IsNoiseMessage(m wechat.Message) bool {
	if m.AppMsgNoise {
		return true
	}
	return f.IsNoiseContent(m.Content, m.Type)
}

// FilterResult reports filtering results for one conversation batch.
type FilterResult struct {
	Actionable    []wechat.Message
	Total         int
	NoiseDropped  int
	SystemDropped int
}

// Filter removes noise messages while preserving chronological order.
func (f *NoiseFilter) Filter(msgs []wechat.Message) FilterResult {
	res := FilterResult{
		Actionable: make([]wechat.Message, 0, len(msgs)),
		Total:      len(msgs),
	}
	for _, m := range msgs {
		if m.Type == 10000 || m.Type == 10002 || m.Type == 47 {
			res.SystemDropped++
			continue
		}
		if f.IsNoiseMessage(m) {
			res.NoiseDropped++
			continue
		}
		res.Actionable = append(res.Actionable, m)
	}
	return res
}

// FilterMessages returns only actionable (non-noise) messages.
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

// DigestOptions bounds the conversation digest sent to the LLM.
type DigestOptions struct {
	MaxLines     int // default 24
	MaxRunes     int // default 3200
	MaxLineRunes int // default 240
	Location     *time.Location
}

// BuildDigest formats filtered messages with explicit speaker role labels:
// [我] for self messages and [对方: 名称] for others.
func BuildDigest(sessionName string, isGroup bool, msgs []wechat.Message, opts ...DigestOptions) string {
	if len(msgs) == 0 {
		return ""
	}
	o := DigestOptions{MaxLines: 24, MaxRunes: 3200, MaxLineRunes: 240, Location: time.Local}
	if len(opts) > 0 {
		opts[0].applyDefaults(&o)
	}
	name := digestSessionName(sessionName)
	lines := make([]string, 0, len(msgs))
	for _, m := range msgs {
		line, ok := digestLine(m, name, isGroup, o.Location, o.MaxLineRunes)
		if !ok {
			continue
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > o.MaxLines {
		lines = lines[len(lines)-o.MaxLines:]
	}
	body := strings.Join(lines, "\n")
	if r := []rune(body); len(r) > o.MaxRunes {
		body = "…" + string(r[len(r)-o.MaxRunes+1:])
	}
	kind := "私聊"
	if isGroup {
		kind = "群聊"
	}
	return fmt.Sprintf("会话名称：%s（%s）\n最新消息（已按真实发件人标明 [我] 与 [对方: 名称]）：\n%s", name, kind, body)
}

func digestSessionName(sessionName string) string {
	name := strings.TrimSpace(sessionName)
	if name == "" {
		name = "未知会话"
	}
	return name
}

func digestLine(m wechat.Message, name string, isGroup bool, loc *time.Location, maxLineRunes int) (string, bool) {
	text := strings.Join(strings.Fields(strings.ReplaceAll(m.Content, "\n", " ")), " ")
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
	role := roleLabel(m, name, isGroup)
	if isGroup {
		switch {
		case m.AtSelf:
			role += " [@了我]"
		case m.AtAll:
			role += " [@所有人]"
		case m.AtOthers != "":
			role += " [仅@他人: " + m.AtOthers + "]"
		}
	}
	if m.Time > 0 {
		ts := time.Unix(m.Time, 0).In(loc).Format("01-02 15:04")
		return fmt.Sprintf("[%s] %s: %s", ts, role, text), true
	}
	return fmt.Sprintf("%s: %s", role, text), true
}

// chunkDigestBatches partitions messages into chronological batches that each
// fit inside BuildDigest's default MaxLines/MaxRunes bounds without dropping
// any whole message. This lets the orchestrator advance a session watermark
// only past messages actually included in a successful LLM extraction.
func chunkDigestBatches(sessionName string, isGroup bool, msgs []wechat.Message) [][]wechat.Message {
	if len(msgs) == 0 {
		return nil
	}
	const (
		maxLines     = 24
		maxRunes     = 3200
		maxLineRunes = 240
	)
	name := digestSessionName(sessionName)
	batches := make([][]wechat.Message, 0, (len(msgs)+maxLines-1)/maxLines)
	var cur []wechat.Message
	cost := 0
	for _, m := range msgs {
		line, ok := digestLine(m, name, isGroup, time.Local, maxLineRunes)
		lc := 0
		if ok {
			lc = utf8.RuneCountInString(line) + 1 // + newline separator
		}
		if len(cur) > 0 && (len(cur) >= maxLines || (lc > 0 && cost+lc > maxRunes)) {
			batches = append(batches, cur)
			cur = nil
			cost = 0
		}
		cur = append(cur, m)
		cost += lc
	}
	if len(cur) > 0 {
		batches = append(batches, cur)
	}
	return batches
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
