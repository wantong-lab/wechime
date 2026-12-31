package pipeline

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"wx-todo-studio/core/internal/store"
)

// LeadTime is the computed deadline / advance-alert metadata for a task.
type LeadTime struct {
	HasDeadline         bool     `json:"has_deadline"`
	DeadlineISO         string   `json:"deadline_iso"`
	DeadlineDate        string   `json:"deadline_date"`
	DeadlineTime        string   `json:"deadline_time"`
	DeadlineDisplay     string   `json:"deadline_display"`
	DeadlineAt          int64    `json:"deadline_at,omitempty"`
	LeadDays            int      `json:"lead_days"`
	LeadCategory        string   `json:"lead_category"`
	EarlyStartDate      string   `json:"early_start_date"`
	DaysLeft            *int     `json:"days_left,omitempty"`
	HoursLeft           *float64 `json:"hours_left,omitempty"`
	IsExpired           bool     `json:"is_expired"`
	IsInAdvanceWindow   bool     `json:"is_in_advance_window"`
	AdvanceBucket       string   `json:"advance_bucket"`
	AdvanceBadge        string   `json:"advance_badge"`
	EffectiveActionDate string   `json:"effective_action_date"`
}

// 7-day lead category keywords: competitions, projects, reports, theses, defenses.
var lead7Keywords = []string{
	"竞赛", "大赛", "比赛", "赛事", "项目", "报告", "论文", "答辩",
	"开题", "毕设", "毕业设计", "课程设计", "作品",
	"冬令营", "夏令营", "创业营", "挑战杯", "蓝桥杯", "美赛", "kaggle",
	"三创赛", "黑客松", "hackathon", "ppt", "presentation",
}

// 3-day lead category keywords: exams, reviews, registrations, deadlines, meetings.
var lead3Keywords = []string{
	"考试", "评审", "报名", "截止", "会议", "面试", "四级", "六级",
	"口语", "上机", "抢票", "抢课", "续费", "到期", "打印", "汇报",
	"填表", "补录", "缴费", "测验", "月考", "期中", "期末", "笔试", "讨论会",
}

var weekdayMap = map[string]int{
	"一": 0, "二": 1, "三": 2, "四": 3, "五": 4, "六": 5, "日": 6, "天": 6, "末": 5,
}

var cnDigitMap = map[rune]int{
	'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
	'五': 5, '六': 6, '七': 7, '八': 8, '九': 9, '十': 10,
}

var (
	nonDeadlineAfterRe     = regexp.MustCompile(`^\s*(?:刚)?(?:发布|推送|上传|刚发|通知|反馈|转账|激活|已交|刚上传|开放|开启|启动|开赛|发来|公示|预告|已咨询)`)
	nonDeadlineBeforeRe    = regexp.MustCompile(`(?:已于|于|参考上届|往届|上届|去年)[（(]?\s*$`)
	nonDateUnitAfterRe     = regexp.MustCompile(`(?i)^\s*(?:月|年|万|元|块|人|小时|h\b|次|天|%|折|页|题|篇|组|周|届)`)
	timeAfterNonDeadlineRe = regexp.MustCompile(`^\s*(?:刚)?(?:上传|发|说|提醒|推送|发布|预告|回复|激活|开会)`)
	// "开会前/开会之前/开会以前" is a deadline anchor, not a publish/meeting
	// timestamp that should be skipped.
	deadlineMeetingAnchorRe = regexp.MustCompile(`^\s*(?:刚)?开会\s*(?:之前|以前|前)`)

	isoDateRe = regexp.MustCompile(`(20\d{2})\s*[-/.年]\s*(\d{1,2})\s*[-/.月]\s*(\d{1,2})\s*日?(?:\s*[~～\-至到]\s*(?:(20\d{2})\s*[-/.年]\s*)?(?:(\d{1,2})\s*[-/.月]\s*)?(\d{1,2})\s*日?)?`)
	cnDateRe  = regexp.MustCompile(`(\d{1,2})\s*月\s*(\d{1,2})\s*[日号]?(?:\s*[~～\-至到]\s*(?:(\d{1,2})\s*月\s*)?(\d{1,2})\s*[日号]?)?`)
	mdDateRe  = regexp.MustCompile(`(\d{1,2})[-/](\d{1,2})(?:\s*[~～]\s*(?:(\d{1,2})[-/])?(\d{1,2}))?`)

	timeRangeRe  = regexp.MustCompile(`(上午|早上|中午|下午|晚上|今晚|明晚|晚间)?\s*(\d{1,2})\s*[:：]\s*(\d{2})\s*[-~～至到]\s*(\d{1,2})\s*[:：]\s*(\d{2})`)
	singleTimeRe = regexp.MustCompile(`(上午|早上|中午|下午|晚上|今晚|明晚|晚间)?\s*(\d{1,2})\s*[:：]\s*(\d{2})`)
	cnClockRe    = regexp.MustCompile(`(上午|早上|中午|下午|晚上|今晚|明晚|晚间)?\s*([一二三四五六七八九十两\d]{1,3})\s*点(半|([一二三四五六七八九十\d]{1,2})分?)?`)

	relativeTodayRe          = regexp.MustCompile(`(今天|今晚|今日|今早|今下午|当天)`)
	relativeTomorrow         = regexp.MustCompile(`(明天|明晚|明日|明早)`)
	relativeDayAfterTomorrow = regexp.MustCompile(`(大后天|后天)`)
	weekdayRe                = regexp.MustCompile(`(本|这|下)?(?:周|星期)([一二三四五六日天末])`)
)

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func dateAt(y int, m time.Month, d int, loc *time.Location) (time.Time, bool) {
	if m < 1 || m > 12 || d < 1 || d > 31 {
		return time.Time{}, false
	}
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if t.Year() != y || t.Month() != m || t.Day() != d {
		return time.Time{}, false
	}
	return t, true
}

func daysBetween(a, b time.Time) int {
	au := time.Date(a.Year(), a.Month(), a.Day(), 0, 0, 0, 0, time.UTC)
	bu := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	return int(bu.Sub(au) / (24 * time.Hour))
}

func inferYear(month, day int, ref time.Time) (time.Time, bool) {
	loc := ref.Location()
	cand, ok := dateAt(ref.Year(), time.Month(month), day, loc)
	if !ok {
		return time.Time{}, false
	}
	diff := daysBetween(cand, ref) // ref - cand: positive when candidate is in the past
	if diff > 180 {
		if next, ok := dateAt(ref.Year()+1, time.Month(month), day, loc); ok {
			return next, true
		}
		return cand, true
	}
	if diff < -180 {
		if prev, ok := dateAt(ref.Year()-1, time.Month(month), day, loc); ok {
			return prev, true
		}
		return cand, true
	}
	return cand, true
}

func isNonDeadlineContext(text string, start, end int) bool {
	afterEnd := end + 16
	if afterEnd > len(text) {
		afterEnd = len(text)
	}
	after := text[end:afterEnd]
	afterSkipTime := timePrefixRe.ReplaceAllString(after, "")
	if nonDeadlineAfterRe.MatchString(after) || nonDeadlineAfterRe.MatchString(afterSkipTime) {
		return true
	}
	beforeStart := start - 10
	if beforeStart < 0 {
		beforeStart = 0
	}
	before := text[beforeStart:start]
	if nonDeadlineBeforeRe.MatchString(before) {
		if strings.Contains(before, "参考上届") || strings.Contains(before, "往届") || strings.Contains(before, "上届") || strings.Contains(before, "去年") {
			return true
		}
		after28End := end + 28
		if after28End > len(text) {
			after28End = len(text)
		}
		after28 := text[end:after28End]
		for _, kw := range []string{"上传", "发布", "推送", "提交", "婉拒", "回复", "转出", "转账"} {
			if strings.Contains(after28, kw) {
				return true
			}
		}
	}
	return false
}

var timePrefixRe = regexp.MustCompile(`^\s*\d{1,2}[:：]\d{2}`)

func matchGroup(text string, loc []int, group int) string {
	idx := group * 2
	if idx+1 >= len(loc) || loc[idx] < 0 {
		return ""
	}
	return text[loc[idx]:loc[idx+1]]
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// extractDateFromText returns the chosen date, a snippet for time parsing, and ok.
func extractDateFromText(text string, today, relRef time.Time, rangeMode string) (time.Time, string, bool) {
	loc := today.Location()

	// 1. Explicit YYYY-MM-DD / YYYY年M月D日 with optional range.
	for _, m := range isoDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[0], m[1]
		if start > 0 && isDigitByte(text[start-1]) {
			continue
		}
		if isNonDeadlineContext(text, start, end) {
			continue
		}
		ys := matchGroup(text, m, 1)
		ms := matchGroup(text, m, 2)
		ds := matchGroup(text, m, 3)
		y, _ := strconv.Atoi(ys)
		mo, _ := strconv.Atoi(ms)
		da, _ := strconv.Atoi(ds)
		startD, ok := dateAt(y, time.Month(mo), da, loc)
		if !ok {
			continue
		}
		chosen := startD
		if rangeMode == "end" && matchGroup(text, m, 6) != "" {
			ey := y
			if v := matchGroup(text, m, 4); v != "" {
				ey, _ = strconv.Atoi(v)
			}
			em := mo
			if v := matchGroup(text, m, 5); v != "" {
				em, _ = strconv.Atoi(v)
			}
			ed, _ := strconv.Atoi(matchGroup(text, m, 6))
			if endD, ok2 := dateAt(ey, time.Month(em), ed, loc); ok2 && !endD.Before(startD) {
				chosen = endD
			}
		}
		snipEnd := end + 26
		if snipEnd > len(text) {
			snipEnd = len(text)
		}
		return chosen, text[start:snipEnd], true
	}

	// 2. Chinese M月D日 with optional range.
	for _, m := range cnDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[0], m[1]
		if start > 0 && isDigitByte(text[start-1]) {
			continue
		}
		if isNonDeadlineContext(text, start, end) {
			continue
		}
		mo, _ := strconv.Atoi(matchGroup(text, m, 1))
		da, _ := strconv.Atoi(matchGroup(text, m, 2))
		if mo < 1 || mo > 12 || da < 1 || da > 31 {
			continue
		}
		startD, ok := inferYear(mo, da, today)
		if !ok {
			continue
		}
		chosen := startD
		if rangeMode == "end" && matchGroup(text, m, 4) != "" {
			em := mo
			if v := matchGroup(text, m, 3); v != "" {
				em, _ = strconv.Atoi(v)
			}
			ed, _ := strconv.Atoi(matchGroup(text, m, 4))
			if endD, ok2 := inferYear(em, ed, today); ok2 && !endD.Before(startD) {
				chosen = endD
			}
		}
		snipEnd := end + 26
		if snipEnd > len(text) {
			snipEnd = len(text)
		}
		return chosen, text[start:snipEnd], true
	}

	// 3. Short MM-DD or MM/DD with optional ~range.
	for _, m := range mdDateRe.FindAllStringSubmatchIndex(text, -1) {
		start, end := m[0], m[1]
		if start > 0 {
			prev := text[start-1]
			if isDigitByte(prev) || prev == '-' || prev == '/' {
				continue
			}
		}
		if end < len(text) && isDigitByte(text[end]) {
			continue
		}
		if end < len(text) && (text[end] == '-' || text[end] == '/') {
			continue
		}
		after := text[end:]
		if len(after) > 8 {
			after = after[:8]
		}
		if nonDateUnitAfterRe.MatchString(after) {
			continue
		}
		if isNonDeadlineContext(text, start, end) {
			continue
		}
		mo, _ := strconv.Atoi(matchGroup(text, m, 1))
		da, _ := strconv.Atoi(matchGroup(text, m, 2))
		if mo < 1 || mo > 12 || da < 1 || da > 31 {
			continue
		}
		startD, ok := inferYear(mo, da, today)
		if !ok {
			continue
		}
		chosen := startD
		if rangeMode == "end" && matchGroup(text, m, 4) != "" {
			em := mo
			if v := matchGroup(text, m, 3); v != "" {
				em, _ = strconv.Atoi(v)
			}
			ed, _ := strconv.Atoi(matchGroup(text, m, 4))
			if endD, ok2 := inferYear(em, ed, today); ok2 && !endD.Before(startD) {
				chosen = endD
			}
		}
		snipEnd := end + 24
		if snipEnd > len(text) {
			snipEnd = len(text)
		}
		return chosen, text[start:snipEnd], true
	}

	// 4. Relative Chinese date phrases (anchored on created date when known).
	rel := dateOnly(relRef)
	if relativeTodayRe.MatchString(text) {
		return rel, text, true
	}
	if relativeTomorrow.MatchString(text) {
		return rel.AddDate(0, 0, 1), text, true
	}
	if strings.Contains(text, "大后天") {
		return rel.AddDate(0, 0, 3), text, true
	}
	if strings.Contains(text, "后天") {
		return rel.AddDate(0, 0, 2), text, true
	}
	if m := weekdayRe.FindStringSubmatch(text); len(m) == 3 {
		prefix := m[1]
		target, ok := weekdayMap[m[2]]
		if ok {
			wd := int(rel.Weekday()+6) % 7 // Monday=0
			monday := rel.AddDate(0, 0, -wd)
			switch prefix {
			case "本", "这":
				return monday.AddDate(0, 0, target), text, true
			case "下":
				return monday.AddDate(0, 0, 7+target), text, true
			default:
				diff := (target - wd + 7) % 7
				return rel.AddDate(0, 0, diff), text, true
			}
		}
	}
	return time.Time{}, "", false
}

func parseCNNumber(token string) (int, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(token); err == nil {
		return n, true
	}
	runes := []rune(token)
	if len(runes) == 1 {
		if v, ok := cnDigitMap[runes[0]]; ok {
			return v, true
		}
		return 0, false
	}
	if runes[0] == '十' && len(runes) == 2 {
		if v, ok := cnDigitMap[runes[1]]; ok {
			return 10 + v, true
		}
		return 0, false
	}
	if len(runes) == 2 && runes[1] == '十' {
		if v, ok := cnDigitMap[runes[0]]; ok {
			return v * 10, true
		}
		return 0, false
	}
	if len(runes) == 3 && runes[1] == '十' {
		a, ok1 := cnDigitMap[runes[0]]
		b, ok2 := cnDigitMap[runes[2]]
		if ok1 && ok2 {
			return a*10 + b, true
		}
	}
	return 0, false
}

type hm struct{ h, m int }

func adjustPeriod(period string, h int) int {
	switch period {
	case "下午", "晚上", "今晚", "明晚", "晚间":
		if h >= 1 && h <= 11 {
			return h + 12
		}
	case "中午":
		if h >= 1 && h <= 5 {
			return h + 12
		}
	}
	return h
}

func validHM(h, m int) bool {
	return h >= 0 && h <= 23 && m >= 0 && m <= 59
}

// timeFollowedByNonDeadline reports whether the clock ending at end is followed
// by a publish/meeting-style non-deadline context. An explicit "开会前/之前/以前"
// deadline anchor is preserved instead of filtered.
func timeFollowedByNonDeadline(text string, end int) bool {
	afterEnd := end + 24
	if afterEnd > len(text) {
		afterEnd = len(text)
	}
	after := text[end:afterEnd]
	if deadlineMeetingAnchorRe.MatchString(after) {
		return false
	}
	return timeAfterNonDeadlineRe.MatchString(after)
}

// extractTimePair extracts (start, end) clock times from text.
func extractTimePair(text string) (*hm, *hm) {
	if text == "" {
		return nil, nil
	}
	// 1. Explicit time range HH:MM-HH:MM.
	if m := timeRangeRe.FindStringSubmatch(text); len(m) == 6 {
		period := m[1]
		sh, _ := strconv.Atoi(m[2])
		sm, _ := strconv.Atoi(m[3])
		eh, _ := strconv.Atoi(m[4])
		em, _ := strconv.Atoi(m[5])
		sh = adjustPeriod(period, sh)
		eh = adjustPeriod(period, eh)
		if eh == 24 && em == 0 {
			eh, em = 23, 59
		}
		if validHM(sh, sm) && validHM(eh, em) {
			return &hm{sh, sm}, &hm{eh, em}
		}
	}
	// 2. Single explicit HH:MM, skipping publish/upload timestamps.
	for _, m := range singleTimeRe.FindAllStringSubmatchIndex(text, -1) {
		if timeFollowedByNonDeadline(text, m[1]) {
			continue
		}
		period := ""
		if m[2] >= 0 {
			period = text[m[2]:m[3]]
		}
		h, _ := strconv.Atoi(text[m[4]:m[5]])
		mi, _ := strconv.Atoi(text[m[6]:m[7]])
		if h == 24 && mi == 0 {
			return &hm{23, 59}, &hm{23, 59}
		}
		h = adjustPeriod(period, h)
		if validHM(h, mi) {
			return &hm{h, mi}, &hm{h, mi}
		}
	}
	// 3. Chinese clock hour (晚上七点 / 下午3点半 / 19点), skipping
	// publish/meeting timestamps and continuing to the next valid clock.
	for _, m := range cnClockRe.FindAllStringSubmatchIndex(text, -1) {
		if timeFollowedByNonDeadline(text, m[1]) {
			continue
		}
		period := ""
		if m[2] >= 0 {
			period = text[m[2]:m[3]]
		}
		h, ok := parseCNNumber(text[m[4]:m[5]])
		if !ok {
			continue
		}
		mi := 0
		suffix := ""
		if m[6] >= 0 {
			suffix = text[m[6]:m[7]]
		}
		if suffix == "半" {
			mi = 30
		} else if m[8] >= 0 {
			if v, ok2 := parseCNNumber(text[m[8]:m[9]]); ok2 {
				mi = v
			}
		}
		h = adjustPeriod(period, h)
		if validHM(h, mi) {
			return &hm{h, mi}, &hm{h, mi}
		}
	}
	return nil, nil
}

// canonicalDeadlineTimePhrase returns the first valid clock expression selected
// by extractTimePair (reusing its publish/upload timestamp filter) in a fixed
// HH:MM or HH:MM-HH:MM form for restored deadline text.
func canonicalDeadlineTimePhrase(text string) string {
	start, end := extractTimePair(text)
	if start == nil {
		return ""
	}
	if end != nil && (end.h != start.h || end.m != start.m) {
		return fmt.Sprintf("%02d:%02d-%02d:%02d", start.h, start.m, end.h, end.m)
	}
	return fmt.Sprintf("%02d:%02d", start.h, start.m)
}

// ParseDeadlineDatetime extracts a deadline date/time from dueText/title/detail.
// created anchors relative words (今天/明天/本周五); today anchors month/day year inference.
func ParseDeadlineDatetime(dueText, title, detail string, created, now time.Time) (time.Time, time.Time, time.Time, string, bool) {
	if now.IsZero() {
		now = time.Now()
	}
	loc := now.Location()
	today := dateOnly(now)
	relRef := today
	if !created.IsZero() {
		relRef = dateOnly(created.In(loc))
	}
	var dueD time.Time
	snippet := ""
	sourceUsed := ""
	for _, src := range []struct {
		name string
		text string
	}{
		{"due", strings.TrimSpace(dueText)},
		{"title", strings.TrimSpace(title)},
		{"detail", strings.TrimSpace(detail)},
	} {
		if src.text == "" {
			continue
		}
		if d, snip, ok := extractDateFromText(src.text, today, relRef, "start"); ok {
			dueD = d
			snippet = snip
			sourceUsed = src.name
			break
		}
	}
	if dueD.IsZero() {
		return time.Time{}, time.Time{}, time.Time{}, "", false
	}
	startHM, endHM := extractTimePair(snippet)
	if startHM == nil && strings.TrimSpace(dueText) != "" {
		startHM, endHM = extractTimePair(dueText)
	}
	if startHM == nil && sourceUsed != "detail" && strings.TrimSpace(title) != "" {
		startHM, endHM = extractTimePair(title)
	}
	if startHM != nil {
		eh, em := startHM.h, startHM.m
		if endHM != nil {
			eh, em = endHM.h, endHM.m
		}
		dl := time.Date(dueD.Year(), dueD.Month(), dueD.Day(), startHM.h, startHM.m, 0, 0, loc)
		exp := time.Date(dueD.Year(), dueD.Month(), dueD.Day(), eh, em, 0, 0, loc)
		if exp.Before(dl) {
			exp = dl
		}
		return dueD, dl, exp, fmt.Sprintf("%02d:%02d", startHM.h, startHM.m), true
	}
	eod := time.Date(dueD.Year(), dueD.Month(), dueD.Day(), 23, 59, 59, 0, loc)
	return dueD, eod, eod, "", true
}

// ClassifyLeadDays returns (lead_days, lead_category) per the Phase 1 rule:
// 7 days for 竞赛/项目/报告/论文/答辩, 3 days for 考试/评审/报名/截止/会议, else 0.
func ClassifyLeadDays(title, detail, dueText string) (int, string) {
	blob := strings.ToLower(strings.Join([]string{title, dueText, detail}, " "))
	for _, kw := range lead7Keywords {
		if strings.Contains(blob, kw) {
			return 7, "competition"
		}
	}
	for _, kw := range lead3Keywords {
		if strings.Contains(blob, kw) {
			return 3, "registration"
		}
	}
	return 0, "standard"
}

// ParseLeadTime computes full lead-time metadata from task text.
func ParseLeadTime(dueText, title, detail string, created, now time.Time) LeadTime {
	if now.IsZero() {
		now = time.Now()
	}
	dueD, dlDT, expDT, timeStr, ok := ParseDeadlineDatetime(dueText, title, detail, created, now)
	if !ok {
		return LeadTime{
			HasDeadline:   false,
			LeadCategory:  "none",
			AdvanceBucket: "normal",
		}
	}
	leadDays, category := ClassifyLeadDays(title, detail, dueText)
	earlyStart := dueD.AddDate(0, 0, -leadDays)
	today := dateOnly(now)
	daysLeft := daysBetween(today, dueD)
	hoursLeft := math.Round((expDT.Sub(now).Hours())*10) / 10
	isExpired := now.After(expDT)
	isAdvance := !isExpired && !today.Before(earlyStart) && !today.After(dueD)

	dateStr := dueD.Format("2006-01-02")
	deadlineISO := dateStr
	deadlineDisplay := dateStr
	if timeStr != "" {
		deadlineISO = dlDT.Format("2006-01-02T15:04:05")
		deadlineDisplay = dateStr + " " + timeStr
	}
	bucket := "normal"
	if isExpired {
		bucket = "expired"
	} else if isAdvance {
		bucket = "advance_pin"
	}
	lt := LeadTime{
		HasDeadline:         true,
		DeadlineISO:         deadlineISO,
		DeadlineDate:        dateStr,
		DeadlineTime:        timeStr,
		DeadlineDisplay:     deadlineDisplay,
		DeadlineAt:          expDT.Unix(),
		LeadDays:            leadDays,
		LeadCategory:        category,
		EarlyStartDate:      earlyStart.Format("2006-01-02"),
		DaysLeft:            intPtr(daysLeft),
		HoursLeft:           floatPtr(hoursLeft),
		IsExpired:           isExpired,
		IsInAdvanceWindow:   isAdvance,
		AdvanceBucket:       bucket,
		EffectiveActionDate: deadlineDateOr(windowDate(isAdvance, today, dueD)),
	}
	lt.AdvanceBadge = buildAdvanceBadge(lt, false)
	return lt
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }
func windowDate(inWindow bool, today, due time.Time) string {
	if inWindow {
		return today.Format("2006-01-02")
	}
	return due.Format("2006-01-02")
}
func deadlineDateOr(date string) string { return date }

func buildAdvanceBadge(lt LeadTime, done bool) string {
	if done {
		return ""
	}
	if lt.IsExpired {
		return "⛔ 已截止"
	}
	if !lt.HasDeadline {
		return ""
	}
	daysLeft := 0
	if lt.DaysLeft != nil {
		daysLeft = *lt.DaysLeft
	}
	hoursLeft := 0.0
	if lt.HoursLeft != nil {
		hoursLeft = *lt.HoursLeft
	}
	if daysLeft == 0 {
		if hoursLeft >= 1.0 {
			return fmt.Sprintf("🚨 今天截止 · 剩 %d 小时", int(math.Round(hoursLeft)))
		}
		if hoursLeft > 0 {
			mins := int(math.Round(hoursLeft * 60))
			if mins < 1 {
				mins = 1
			}
			return fmt.Sprintf("🚨 今天截止 · 剩 %d 分钟", mins)
		}
		return "🚨 今天截止"
	}
	if lt.IsInAdvanceWindow {
		return fmt.Sprintf("⏰ 提前预警 · 剩 %d 天（提前%d天置顶）", daysLeft, lt.LeadDays)
	}
	return fmt.Sprintf("📅 剩 %d 天（%s起提前提醒）", daysLeft, lt.EarlyStartDate[5:])
}

func leadTimeFromStored(t *store.Task, now time.Time) LeadTime {
	if t == nil {
		return LeadTime{AdvanceBucket: "normal", LeadCategory: "none"}
	}
	if strings.TrimSpace(t.DeadlineDate) == "" && strings.TrimSpace(t.Deadline) == "" {
		return LeadTime{HasDeadline: false, LeadCategory: "none", AdvanceBucket: "normal"}
	}
	created := time.Time{}
	if t.CreatedAt > 0 {
		created = time.Unix(t.CreatedAt, 0).In(now.Location())
	}
	// If parsed fields were never persisted, fall back to parsing raw text.
	if strings.TrimSpace(t.DeadlineDate) == "" {
		return ParseLeadTime(t.Deadline, t.Title, t.Detail, created, now)
	}
	loc := now.Location()
	dueD, err := time.ParseInLocation("2006-01-02", t.DeadlineDate, loc)
	if err != nil {
		return ParseLeadTime(t.Deadline, t.Title, t.Detail, created, now)
	}
	timeStr := strings.TrimSpace(t.DeadlineTime)
	var dlDT, expDT time.Time
	if timeStr != "" {
		if parsed, perr := time.ParseInLocation("2006-01-02 15:04", t.DeadlineDate+" "+timeStr, loc); perr == nil {
			dlDT = parsed
			expDT = parsed
		} else {
			expDT = time.Date(dueD.Year(), dueD.Month(), dueD.Day(), 23, 59, 59, 0, loc)
		}
	} else {
		expDT = time.Date(dueD.Year(), dueD.Month(), dueD.Day(), 23, 59, 59, 0, loc)
	}
	if t.DeadlineAt > 0 {
		expDT = time.Unix(t.DeadlineAt, 0).In(loc)
	}
	if dlDT.IsZero() {
		dlDT = expDT
	}
	leadDays := t.LeadDays
	if leadDays < 0 {
		leadDays = 0
	}
	category := t.LeadCategory
	if category == "" {
		category = "none"
	}
	earlyStart := dueD.AddDate(0, 0, -leadDays)
	if t.EarlyStartDate != "" {
		if parsed, perr := time.ParseInLocation("2006-01-02", t.EarlyStartDate, loc); perr == nil {
			earlyStart = parsed
		}
	}
	today := dateOnly(now)
	daysLeft := daysBetween(today, dueD)
	hoursLeft := math.Round(expDT.Sub(now).Hours()*10) / 10
	isExpired := now.After(expDT)
	isAdvance := !isExpired && !today.Before(earlyStart) && !today.After(dueD)
	dateStr := dueD.Format("2006-01-02")
	deadlineISO := dateStr
	display := dateStr
	if timeStr != "" {
		deadlineISO = dlDT.Format("2006-01-02T15:04:05")
		display = dateStr + " " + timeStr
	}
	bucket := "normal"
	if isExpired {
		bucket = "expired"
	} else if isAdvance {
		bucket = "advance_pin"
	}
	lt := LeadTime{
		HasDeadline:         true,
		DeadlineISO:         deadlineISO,
		DeadlineDate:        dateStr,
		DeadlineTime:        timeStr,
		DeadlineDisplay:     display,
		DeadlineAt:          expDT.Unix(),
		LeadDays:            leadDays,
		LeadCategory:        category,
		EarlyStartDate:      earlyStart.Format("2006-01-02"),
		DaysLeft:            intPtr(daysLeft),
		HoursLeft:           floatPtr(hoursLeft),
		IsExpired:           isExpired,
		IsInAdvanceWindow:   isAdvance,
		AdvanceBucket:       bucket,
		EffectiveActionDate: deadlineDateOr(windowDate(isAdvance, today, dueD)),
	}
	lt.AdvanceBadge = buildAdvanceBadge(lt, false)
	return lt
}

// ApplyLeadTime parses a task's deadline text and fills both persisted and
// computed lead-time fields (used before CreateTask/UpdateTask persistence).
// Relative deadlines (明天/本周五) anchor on task.CreatedAt.
func ApplyLeadTime(t *store.Task, now time.Time) {
	if t == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	created := time.Time{}
	if t.CreatedAt > 0 {
		created = time.Unix(t.CreatedAt, 0).In(now.Location())
	}
	ApplyLeadTimeWithReference(t, created, now)
}

// ApplyLeadTimeWithReference computes lead-time metadata with an explicit
// relative-date reference (e.g. the source message time for WeChat-extracted
// tasks, or zero to anchor relative words on now / edit time).
func ApplyLeadTimeWithReference(t *store.Task, ref, now time.Time) {
	if t == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	created := time.Time{}
	if !ref.IsZero() {
		created = ref.In(now.Location())
	}
	lt := ParseLeadTime(t.Deadline, t.Title, t.Detail, created, now)
	t.DeadlineAt = lt.DeadlineAt
	t.DeadlineDate = lt.DeadlineDate
	t.DeadlineTime = lt.DeadlineTime
	t.LeadDays = lt.LeadDays
	t.LeadCategory = lt.LeadCategory
	t.EarlyStartDate = lt.EarlyStartDate
	applyComputed(t, lt, 0)
}

// EnrichTask recomputes dynamic urgency metadata on a stored task.
func EnrichTask(t *store.Task, now time.Time) {
	if t == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	var lt LeadTime
	if strings.TrimSpace(t.DeadlineDate) == "" && strings.TrimSpace(t.Deadline) != "" {
		created := time.Time{}
		if t.CreatedAt > 0 {
			created = time.Unix(t.CreatedAt, 0).In(now.Location())
		}
		lt = ParseLeadTime(t.Deadline, t.Title, t.Detail, created, now)
		t.DeadlineAt = lt.DeadlineAt
		t.DeadlineDate = lt.DeadlineDate
		t.DeadlineTime = lt.DeadlineTime
		t.LeadDays = lt.LeadDays
		t.LeadCategory = lt.LeadCategory
		t.EarlyStartDate = lt.EarlyStartDate
	} else {
		lt = leadTimeFromStored(t, now)
	}
	applyComputed(t, lt, 0)
}

func applyComputed(t *store.Task, lt LeadTime, _ int) {
	done := strings.EqualFold(strings.TrimSpace(t.Status), "done")
	t.IsExpired = lt.IsExpired
	t.DaysLeft = lt.DaysLeft
	t.HoursLeft = lt.HoursLeft
	t.AdvanceBucket = lt.AdvanceBucket
	t.AdvanceBadge = lt.AdvanceBadge
	if done {
		t.IsInAdvanceWindow = false
		t.AdvanceBucket = "normal"
		t.AdvanceBadge = ""
		return
	}
	t.IsInAdvanceWindow = lt.IsInAdvanceWindow
}
