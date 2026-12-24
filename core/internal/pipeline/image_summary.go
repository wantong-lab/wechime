package pipeline

import (
	"regexp"
	"strings"
	"unicode"

	"wx-todo-studio/core/internal/redact"
)

const (
	imageSummaryDefaultMaxRunes    = 240
	imageSummaryStructuredMaxRunes = 500
	imageSummaryCredentialPhrase   = "已提供远程/临时凭证（请查看原图）"
)

var (
	// imageSummaryCredentialRe replaces labelled remote-assist/verification
	// codes and temporary passwords with the fixed placeholder phrase.
	imageSummaryCredentialRe = regexp.MustCompile(`(?i)(?:远程(?:协助|控制|桌面)?(?:码|密码|口令)|验证码|校验码|动态码|一次性密码|临时密码|临时口令|提取码|登录码)\s*(?:是|为)?\s*[:：]?\s*[A-Za-z0-9_-](?:\s?[A-Za-z0-9_-]){3,15}`)

	// imageSummaryStructuralRe strips chat-digest structural tokens that OCR
	// text could spoof (#N line numbers, [我], [@了我], [对方: ...], ...).
	imageSummaryStructuralRe = regexp.MustCompile(`(?i)#\d+|\[(?:我|前文|@了我|@所有人|短回复)\]|\[对方[^\]]*\]|\[仅@他人[^\]]*\]|\[图片摘要:[^\]]*\]`)

	// imageSummaryStructuredMarkerRe detects multi-item notices where up to 500
	// runes are allowed instead of the default 240.
	imageSummaryStructuredMarkerRe = regexp.MustCompile(`(?:^|[\s；;，,])(?:\d{1,2}[.、)）]|[（(]\d{1,2}[）)]|[一二三四五六七八九十]+[、.]|[①②③④⑤⑥⑦⑧⑨⑩]|[-•·]\s*)`)

	// imagePureErrorRe signals error dialogs / failure prompts.
	imagePureErrorRe = regexp.MustCompile(`(?i)(错误|失败|异常|过期|失效|未授权|无权限|拒绝访问|无法访问|无法打开|无法登录|无法连接|连接失败|登录失败|网络超时|请重试|错误码|errno|\berror\b|\bfailed\b|\bdenied\b|\binvalid\b|\bexpired\b|\btimeout\b)`)

	// imageActionableRequestRe signals an actionable request / goal / deadline
	// inside a caption; pure error dialogs without these stay non-actionable.
	imageActionableRequestRe = regexp.MustCompile(`(提交|报送|上交|完成|准备|整理|撰写|编写|上传|报名|参加|预约|续期|续费|办理|缴费|回复|确认|跟进|安排|联系|发送|填写|处理|修复|更新|开会|会议|交作业|交材料|取件|领取|打印|答辩|考试|截止|deadline|to[\s-]?do)`)

	imageBareCodeRe = regexp.MustCompile(`(?i)^[\s:：\-]*[A-Za-z0-9_-]{4,12}[\s]*$`)
)

// sanitizeImageSummary scrubs secret tokens BEFORE truncation, replaces
// credential values, collapses control chars/newlines into a single line and
// strips fake digest structural prefixes/tokens. Multi-item structured notices
// may use up to 500 runes; all other summaries are capped at 240 runes.
func sanitizeImageSummary(raw string) string {
	s := redact.Scrub(raw)
	if s == "" {
		return ""
	}
	s = imageSummaryCredentialRe.ReplaceAllString(s, imageSummaryCredentialPhrase)
	s = imageSummaryStructuralRe.ReplaceAllString(s, " ")
	var b strings.Builder
	b.Grow(len(s))
	lastSpace := false
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		b.WriteRune(r)
		lastSpace = false
	}
	s = strings.TrimSpace(b.String())
	if s == "" {
		return ""
	}
	// Strip any remaining leading structural-looking punctuation/brackets.
	s = strings.TrimLeft(s, " -•·\t")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	limit := imageSummaryDefaultMaxRunes
	if len(imageSummaryStructuredMarkerRe.FindAllStringIndex(s, 2)) >= 2 {
		limit = imageSummaryStructuredMaxRunes
	}
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit])
	}
	return s
}

// isPureImageNoiseSummary reports whether an objective image caption is only
// a pure error dialog, bare code/credential notice or empty description
// without any actionable goal/request. Such captions never become standalone
// tasks (they are dropped when alone and can only serve as context alongside
// actionable text).
func isPureImageNoiseSummary(summary string) bool {
	t := strings.TrimSpace(summary)
	if t == "" {
		return true
	}
	if imageActionableRequestRe.MatchString(t) {
		return false
	}
	if imagePureErrorRe.MatchString(t) {
		return true
	}
	if strings.Contains(t, imageSummaryCredentialPhrase) ||
		strings.Contains(t, "验证码") ||
		strings.Contains(t, "临时密码") ||
		strings.Contains(t, "远程协助码") ||
		strings.Contains(t, "远程控制码") ||
		strings.Contains(t, "凭证") {
		return true
	}
	if imageBareCodeRe.MatchString(t) {
		return true
	}
	return false
}
