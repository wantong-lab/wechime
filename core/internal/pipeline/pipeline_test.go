package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func TestNoiseFilterDeterministic(t *testing.T) {
	f := NewNoiseFilter()
	noise := []wechat.Message{
		{Content: ""}, {Content: "   "}, {Content: "收到"}, {Content: "好的！"},
		{Content: "嗯"}, {Content: "OK"}, {Content: "ok!"}, {Content: "谢谢"},
		{Content: "👍"}, {Content: "👍👍"}, {Content: "[动画表情]"}, {Content: "[图片]"},
		{Content: "哈哈哈哈哈"}, {Content: "？？？"}, {Content: "哎呀好滴"},
		{Content: "系统提示", Type: 10000}, {Content: "撤回了一条消息", Type: 10002},
		{Content: "[动画表情]", Type: 47}, {Content: "返现 ¥5 立即购买"},
	}
	for i, m := range noise {
		if !f.IsNoiseMessage(m) {
			t.Errorf("message %d %+v should be noise", i, m)
		}
	}
	keep := []wechat.Message{
		{Content: "明天下午三点前提交项目报告"},
		{Content: "好的，明天见"},
		{Content: "👍 记得带材料"},
		{Content: "[文件] 报告.pdf"},
		{Content: "收到通知，明天开会"},
		{Content: "？？", Type: 10000}, // system type dropped regardless
	}
	for i, m := range keep[:5] {
		if f.IsNoiseMessage(m) {
			t.Errorf("message %d %q should be actionable", i, m.Content)
		}
	}
	fr := f.Filter(append(append([]wechat.Message{}, noise...), keep[:5]...))
	// 3-way classification: 5 actionable, 6 context_only (收到/好的/嗯/OK/ok/哎呀好滴),
	// 10 pure noise, 3 system.
	if len(fr.Actionable) != 5 || len(fr.ContextOnly) != 6 || len(fr.Kept) != 11 ||
		fr.SystemDropped != 3 || fr.NoiseDropped != 10 || fr.ContextDropped != 6 {
		t.Fatalf("filter counts: actionable=%d context=%d kept=%d system=%d noise=%d ctxdrop=%d",
			len(fr.Actionable), len(fr.ContextOnly), len(fr.Kept), fr.SystemDropped, fr.NoiseDropped, fr.ContextDropped)
	}
	// Strong self-commitments stay actionable; weak acks are context_only.
	for _, m := range []wechat.Message{{Content: "收到"}, {Content: "好的"}, {Content: "OK"}, {Content: "没问题"}} {
		if got := ClassifyMessage(m); got != ClassContextOnly {
			t.Errorf("ClassifyMessage(%q) = %v, want context_only", m.Content, got)
		}
	}
	for _, m := range []wechat.Message{{Content: "谢谢"}, {Content: "辛苦了"}, {Content: "哈哈"}, {Content: "哦"}} {
		if got := ClassifyMessage(m); got != ClassNoise {
			t.Errorf("ClassifyMessage(%q) = %v, want noise", m.Content, got)
		}
	}
	for _, m := range []wechat.Message{{Content: "我来处理"}, {Content: "我负责这个"}, {Content: "我测一下"}} {
		if got := ClassifyMessage(m); got != ClassActionable {
			t.Errorf("ClassifyMessage(%q) = %v, want actionable", m.Content, got)
		}
	}

	if !f.IgnoreTalker("gh_123abc", "公众号") || !f.IgnoreTalker("weixin", "微信") || !f.IgnoreTalker("filehelper", "文件传输助手") || !f.IgnoreTalker("x@openim", "") {
		t.Fatal("official accounts should be ignored")
	}
	if !f.IgnoreTalker("wxid_shop", "官方福利官") {
		t.Fatal("ad name should be ignored")
	}
	if f.IgnoreTalker("wxid_friend", "小明") || f.IgnoreTalker("123@chatroom", "项目群") {
		t.Fatal("normal contacts should not be ignored")
	}
	cfg := NoiseFilterConfig{
		ExtraIgnoredAccounts: []string{"wxid_noisy"},
		IgnoredNameKeywords:  []string{"广告"},
		AllowedAccounts:      []string{"gh_allowed"},
	}
	f2 := NewNoiseFilter(cfg)
	if !f2.IgnoreTalker("wxid_noisy", "x") || !f2.IgnoreTalker("gh_x", "x") || !f2.IgnoreTalker("wxid_ok", "纯广告号") {
		t.Fatal("custom ignored rules failed")
	}
	if f2.IgnoreTalker("gh_allowed", "x") {
		t.Fatal("explicitly allowed account still ignored")
	}
	f3 := NewNoiseFilter(NoiseFilterConfig{DisableOfficialRule: true})
	if f3.IgnoreTalker("gh_123", "x") {
		t.Fatal("official rule should be disabled")
	}
}

func TestBuildDigestRolesAndBounds(t *testing.T) {
	msgs := []wechat.Message{
		{Time: 1700000000, Content: "  第一行\n第二行  ", Sender: ""},
		{Time: 1700000060, Content: "我来回复", IsSelf: true},
		{Time: 1700000120, Content: "张三说", Sender: "张三"},
	}
	digest := BuildDigest("项目群", true, msgs)
	if !strings.Contains(digest, "项目群（群聊）") {
		t.Fatalf("digest header missing: %s", digest)
	}
	if !strings.Contains(digest, "[对方: 项目群]: 第一行 第二行") {
		t.Fatalf("private/fallback role missing: %s", digest)
	}
	if !strings.Contains(digest, "[我]: 我来回复") {
		t.Fatalf("self role missing: %s", digest)
	}
	if !strings.Contains(digest, "[对方: 张三]: 张三说") {
		t.Fatalf("sender role missing: %s", digest)
	}
	// MaxLines keeps the newest lines.
	var many []wechat.Message
	for i := 0; i < 40; i++ {
		many = append(many, wechat.Message{Content: fmt.Sprintf("msg-%02d", i)})
	}
	d := BuildDigest("chat", false, many, DigestOptions{MaxLines: 5, MaxRunes: 200})
	if strings.Contains(d, "msg-00") || !strings.Contains(d, "msg-39") || !strings.Contains(d, "msg-35") {
		t.Fatalf("line clipping wrong: %s", d)
	}
	if BuildDigest("chat", false, nil) != "" {
		t.Fatal("empty messages should yield empty digest")
	}
}

func TestLeadTimeParsingAndClassification(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc) // Wednesday
	created := now

	clsCases := []struct {
		title string
		days  int
		cat   string
	}{
		{"蓝桥杯竞赛", 7, "competition"},
		{"课程项目展示", 7, "competition"},
		{"提交调研报告", 7, "competition"},
		{"毕业论文初稿", 7, "competition"},
		{"项目答辩PPT", 7, "competition"},
		{"期末考试", 3, "registration"},
		{"课程评审", 3, "registration"},
		{"活动报名", 3, "registration"},
		{"材料截止", 3, "registration"},
		{"课题会议", 3, "registration"},
		{"取快递", 0, "standard"},
		{"", 0, "standard"},
	}
	for _, tc := range clsCases {
		days, cat := ClassifyLeadDays(tc.title, "", "")
		if days != tc.days || cat != tc.cat {
			t.Errorf("ClassifyLeadDays(%q) = (%d,%q), want (%d,%q)", tc.title, days, cat, tc.days, tc.cat)
		}
	}

	// 本周五 18:00 without keyword -> lead 0, normal bucket, future.
	lt := ParseLeadTime("本周五 18:00", "普通事项", "", created, now)
	if !lt.HasDeadline || lt.DeadlineDate != "2026-12-25" || lt.DeadlineTime != "18:00" || lt.DeadlineISO != "2026-12-25T18:00:00" {
		t.Fatalf("weekday parse: %+v", lt)
	}
	if lt.LeadDays != 0 || lt.IsInAdvanceWindow || lt.AdvanceBucket != "normal" || *lt.DaysLeft != 2 {
		t.Fatalf("weekday lead: %+v", lt)
	}
	if lt.AdvanceBadge != "📅 剩 2 天（12-25起提前提醒）" {
		t.Fatalf("badge: %q", lt.AdvanceBadge)
	}

	// Project defense 7-day advance pin.
	lt = ParseLeadTime("本周五 18:00", "项目答辩", "", created, now)
	if lt.LeadDays != 7 || lt.LeadCategory != "competition" || lt.EarlyStartDate != "2026-12-18" || !lt.IsInAdvanceWindow || lt.AdvanceBucket != "advance_pin" {
		t.Fatalf("advance pin: %+v", lt)
	}
	if lt.AdvanceBadge != "⏰ 提前预警 · 剩 2 天（提前7天置顶）" {
		t.Fatalf("advance badge: %q", lt.AdvanceBadge)
	}

	// Due today with explicit time.
	lt = ParseLeadTime("今天 23:00", "考试报名", "", created, now)
	if lt.DeadlineDate != "2026-12-23" || lt.DeadlineTime != "23:00" || lt.LeadDays != 3 || *lt.DaysLeft != 0 {
		t.Fatalf("today parse: %+v", lt)
	}
	if lt.IsExpired || !lt.IsInAdvanceWindow || lt.AdvanceBucket != "advance_pin" || *lt.HoursLeft != 13 {
		t.Fatalf("today state: %+v", lt)
	}
	if lt.AdvanceBadge != "🚨 今天截止 · 剩 13 小时" {
		t.Fatalf("today badge: %q", lt.AdvanceBadge)
	}

	// ISO date with time range: expiry uses end time, display uses start.
	lt = ParseLeadTime("2026-12-30 14:30-16:00", "会议", "", created, now)
	if lt.DeadlineDate != "2026-12-30" || lt.DeadlineTime != "14:30" || lt.DeadlineISO != "2026-12-30T14:30:00" {
		t.Fatalf("range parse: %+v", lt)
	}
	wantExp := time.Date(2026, 12, 30, 16, 0, 0, 0, loc).Unix()
	if lt.DeadlineAt != wantExp {
		t.Fatalf("range expiry = %d, want %d", lt.DeadlineAt, wantExp)
	}

	// Chinese date + Chinese clock with year inference.
	lt = ParseLeadTime("1月5日 上午9点", "报告", "", created, now)
	if lt.DeadlineDate != "2027-01-05" || lt.DeadlineTime != "09:00" || lt.LeadDays != 7 {
		t.Fatalf("cn date parse: %+v", lt)
	}
	lt = ParseLeadTime("明天晚上七点半", "开会", "", created, now)
	if lt.DeadlineDate != "2026-12-24" || lt.DeadlineTime != "19:30" {
		t.Fatalf("cn clock parse: %+v", lt)
	}
	lt = ParseLeadTime("下午3点半", "x", "", created, now)
	if lt.HasDeadline {
		t.Fatalf("time without date should not be deadline: %+v", lt)
	}
	lt = ParseLeadTime("明天下午3点半见", "x", "", created, now)
	if lt.DeadlineTime != "15:30" {
		t.Fatalf("afternoon clock: %+v", lt)
	}

	// Relative words anchor on created date, not today.
	oldCreated := time.Date(2026, 12, 20, 9, 0, 0, 0, loc)
	lt = ParseLeadTime("明天 10:00", "x", "", oldCreated, now)
	if lt.DeadlineDate != "2026-12-21" || !lt.IsExpired || lt.AdvanceBucket != "expired" || lt.AdvanceBadge != "⛔ 已截止" {
		t.Fatalf("created anchor/expired: %+v", lt)
	}
	// 大后天 / 下周.
	lt = ParseLeadTime("大后天", "x", "", created, now)
	if lt.DeadlineDate != "2026-12-26" {
		t.Fatalf("大后天: %+v", lt)
	}
	lt = ParseLeadTime("下周一 09:00", "x", "", created, now)
	if lt.DeadlineDate != "2026-12-28" || lt.DeadlineTime != "09:00" {
		t.Fatalf("下周一: %+v", lt)
	}

	// Non-deadline context and invalid dates.
	for _, txt := range []string{
		"已于 12-20 上传", "12-20 发布通知", "参考上届 12-01", "2026-01-01 上传",
		"13-40", "010-1234-5678", "共 5 元", "截止日期暂未定",
	} {
		lt := ParseLeadTime(txt, "普通", "", created, now)
		if lt.HasDeadline {
			t.Errorf("text %q parsed as deadline: %+v", txt, lt)
		}
		if lt.AdvanceBucket != "normal" || lt.LeadCategory != "none" {
			t.Errorf("no-deadline metadata %q: %+v", txt, lt)
		}
	}

	// MM-DD range: start for tasks, end for opportunity lookups.
	d, _, ok := extractDateFromText("12-30~31", dateOnly(now), dateOnly(now), "start")
	if !ok || d.Format("2006-01-02") != "2026-12-30" {
		t.Fatalf("range start: %v %v", d, ok)
	}
	d, _, ok = extractDateFromText("12-30~01-01", dateOnly(now), dateOnly(now), "end")
	if !ok || d.Format("2006-01-02") != "2027-01-01" {
		t.Fatalf("range end: %v %v", d, ok)
	}
}

func TestApplyLeadTimeAndEnrichTask(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	task := store.Task{
		Title:     "提交项目报告",
		Deadline:  "2026-12-25 18:00",
		CreatedAt: now.Unix(),
		Status:    "todo",
	}
	ApplyLeadTime(&task, now)
	if task.DeadlineDate != "2026-12-25" || task.LeadDays != 7 || task.EarlyStartDate != "2026-12-18" ||
		task.AdvanceBucket != "advance_pin" || !task.IsInAdvanceWindow || task.AdvanceBadge == "" {
		t.Fatalf("apply lead time: %+v", task)
	}
	// Re-enrich from stored fields without reparsing.
	task2 := task
	task2.Status = "done"
	EnrichTask(&task2, now)
	if task2.AdvanceBucket != "normal" || task2.IsInAdvanceWindow || task2.AdvanceBadge != "" {
		t.Fatalf("done enrich: %+v", task2)
	}
	// Undated enrich safe.
	undated := store.Task{Title: "买菜", Status: "todo"}
	EnrichTask(&undated, now)
	if undated.IsExpired || undated.AdvanceBucket != "normal" || undated.DaysLeft != nil {
		t.Fatalf("undated enrich: %+v", undated)
	}
}

func TestDedupNormalizationAndFuzzy(t *testing.T) {
	h1 := DedupHash("acct", "talker1", "提交 项目报告！", "2026-12-25")
	h2 := DedupHash("acct", "talker1", "提交项目报告", "2026-12-25")
	if h1 != h2 {
		t.Fatal("normalized titles should hash equally")
	}
	if h1 == DedupHash("acct", "talker2", "提交项目报告", "2026-12-25") ||
		h1 == DedupHash("acct", "talker1", "提交项目报告", "2026-12-26") ||
		h1 == DedupHash("acct2", "talker1", "提交项目报告", "2026-12-25") {
		t.Fatal("hash must scope account, talker and deadline window")
	}
	existing := []DedupCandidate{{Title: "提交实验报告", DeadlineDate: "2026-12-25"}}
	if !IsFuzzyDuplicate("提交 实验报告", "2026-12-25", existing) {
		t.Fatal("exact normalized duplicate missed")
	}
	if !IsFuzzyDuplicate("提交实验报告电子版", "2026-12-25", existing) {
		t.Fatal("containment duplicate missed")
	}
	if !IsFuzzyDuplicate("提交实验报告了", "2026-12-25", existing) {
		t.Fatal("similarity duplicate missed")
	}
	if IsFuzzyDuplicate("提交实验报告", "2026-12-26", existing) {
		t.Fatal("different deadline window must not dedup")
	}
	if IsFuzzyDuplicate("买牛奶", "2026-12-25", existing) {
		t.Fatal("unrelated title deduped")
	}
	if !IsFuzzyDuplicate("开会", "", []DedupCandidate{{Title: "开会", DeadlineDate: ""}}) {
		t.Fatal("short exact duplicate missed")
	}
	if IsFuzzyDuplicate("开会", "", []DedupCandidate{{Title: "买菜", DeadlineDate: ""}}) {
		t.Fatal("short unrelated deduped")
	}
	if NormalizeTitle("  Hello, World！ ") != "helloworld" {
		t.Fatalf("normalize: %q", NormalizeTitle("  Hello, World！ "))
	}
}

// --- Orchestrator tests with a controllable fake backend/extractor ---

type fakeBackend struct {
	mu           sync.Mutex
	sessions     []wechat.Session
	messages     map[string][]wechat.Message
	decryptErr   error
	decryptCalls int
	queries      map[string][]wechat.MessageQuery
	accountDir   string
}

func newFakeBackend(sessions []wechat.Session, messages map[string][]wechat.Message) *fakeBackend {
	return &fakeBackend{sessions: sessions, messages: messages, queries: map[string][]wechat.MessageQuery{}}
}

func (f *fakeBackend) ResolveAccount(wxid string) (*wechat.Account, error) {
	return &wechat.Account{Wxid: "acct1", DBStorageDir: "/nonexistent", AccountDir: f.accountDir}, nil
}

func (f *fakeBackend) DecryptAccount(ctx context.Context, wxid string, opts wechat.DecryptOptions) (*wechat.DecryptReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decryptCalls++
	if f.decryptErr != nil {
		return nil, f.decryptErr
	}
	return &wechat.DecryptReport{OK: true, Account: "acct1"}, nil
}

func (f *fakeBackend) ListSessions(ctx context.Context, wxid string) ([]wechat.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]wechat.Session(nil), f.sessions...), nil
}

func (f *fakeBackend) GetMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) ([]wechat.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries[talker] = append(f.queries[talker], q)
	msgs := append([]wechat.Message(nil), f.messages[talker]...)
	sort.SliceStable(msgs, func(i, j int) bool {
		if msgs[i].Time != msgs[j].Time {
			return msgs[i].Time < msgs[j].Time
		}
		return msgs[i].Seq < msgs[j].Seq
	})
	out := make([]wechat.Message, 0, len(msgs))
	for _, m := range msgs {
		if q.WatermarkTS > 0 {
			if !(m.Time > q.WatermarkTS || (m.Time == q.WatermarkTS && m.Seq > q.WatermarkSeq)) {
				continue
			}
		}
		if q.StartTime > 0 && m.Time < q.StartTime {
			continue
		}
		if q.EndTime > 0 && m.Time > q.EndTime {
			continue
		}
		if q.AfterSeq > 0 && m.Seq <= q.AfterSeq {
			continue
		}
		out = append(out, m)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		if q.Latest {
			out = out[len(out)-q.Limit:]
		} else {
			out = out[:q.Limit]
		}
	}
	return out, nil
}

func (f *fakeBackend) addMessage(talker string, m wechat.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messages[talker] = append(f.messages[talker], m)
}

func (f *fakeBackend) updateSession(talker string, lastTS int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.sessions {
		if f.sessions[i].Username == talker {
			f.sessions[i].LastTimestamp = lastTS
		}
	}
}

type fakeExtractor struct {
	mu      sync.Mutex
	calls   []llm.ExtractRequest
	failErr map[string]error // by digest substring
	reply   func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error)
	delay   time.Duration
}

func (e *fakeExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	if e.delay > 0 {
		select {
		case <-time.After(e.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	e.mu.Lock()
	e.calls = append(e.calls, req)
	fail := e.failErr
	reply := e.reply
	e.mu.Unlock()
	for substr, err := range fail {
		if substr != "" && strings.Contains(req.Digest, substr) {
			return nil, err
		}
	}
	if reply != nil {
		return reply(req)
	}
	return []llm.TaskSuggestion{}, nil
}

func (e *fakeExtractor) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.calls)
}

type recordingSink struct {
	mu     sync.Mutex
	events []string
	data   []map[string]any
}

func (s *recordingSink) Publish(event string, data any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	if m, ok := data.(map[string]any); ok {
		cp := map[string]any{}
		for k, v := range m {
			cp[k] = v
		}
		s.data = append(s.data, cp)
	}
}

func (s *recordingSink) has(event string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e == event {
			return true
		}
	}
	return false
}

func newTestOrchestrator(t *testing.T, backend WeChatBackend, extractor TaskExtractor, cfg config.Config, now time.Time, sink EventSink) (*Orchestrator, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := secrets.NewMemoryStore()
	var factory func(ctx context.Context, c config.Config, key string) (TaskExtractor, error)
	if extractor != nil {
		factory = func(ctx context.Context, c config.Config, key string) (TaskExtractor, error) {
			if extractor == nil {
				return nil, errors.New("nil extractor")
			}
			return extractor, nil
		}
	}
	orch, err := NewOrchestrator(OrchestratorOptions{
		Store:   st,
		WeChat:  backend,
		Config:  ConfigFunc(func() config.Config { return cfg }),
		Secrets: sec,
		Events:  sink,
		Now:     func() time.Time { return now },
		NewExtractor: func(ctx context.Context, c config.Config, key string) (TaskExtractor, error) {
			if factory != nil {
				return factory(ctx, c, key)
			}
			return DefaultExtractorFactory(c, key)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = orch.Close() })
	return orch, st
}

func TestOrchestratorWatermarksNoiseAndLLMFailureRetry(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	// Messages within lookback floor (3h).
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{
		{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 2},
		{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base + 2},
		{Username: "talkerC", DisplayName: "C噪声", LastTimestamp: base + 2},
		{Username: "gh_official", DisplayName: "公众号", LastTimestamp: base + 2},
		{Username: "hidden", DisplayName: "隐藏", IsHidden: true, LastTimestamp: base + 2},
	}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Content: "明天下午三点前提交项目报告", Sender: ""},
			{Seq: 2, Time: base + 1, Content: "收到", IsSelf: true, Sender: "我"},
			{Seq: 3, Time: base + 2, Content: "好的", Sender: ""},
		},
		"talkerB": {
			{Seq: 1, Time: base, Content: "周五考试报名截止，请尽快报名"},
			{Seq: 2, Time: base + 1, Content: "好的", Sender: ""},
		},
		"talkerC": {
			{Seq: 1, Time: base, Content: "收到"},
			{Seq: 2, Time: base + 2, Content: "👍"},
		},
		"gh_official": {{Seq: 1, Time: base, Content: "明天有活动"}},
		"hidden":      {{Seq: 1, Time: base, Content: "明天有活动"}},
	}
	backend := newFakeBackend(sessions, messages)
	ext := &fakeExtractor{
		failErr: map[string]error{"B联系人": errors.New("mock llm failure")},
		reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
			if strings.Contains(req.Digest, "A联系人") {
				return []llm.TaskSuggestion{
					{Title: "提交项目报告", Detail: "明天下午三点前", Deadline: "2026-12-24 15:00", Priority: "high"},
					{Title: "买牛奶", Detail: "", Deadline: "", Priority: "normal"},
				}, nil
			}
			if strings.Contains(req.Digest, "B联系人") {
				return []llm.TaskSuggestion{{Title: "考试报名", Detail: "周五截止", Deadline: "2026-12-25", Priority: "normal"}}, nil
			}
			return []llm.TaskSuggestion{}, nil
		},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	sink := &recordingSink{}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)
	ctx := context.Background()

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.Status != "completed" || res.SessionsScanned != 3 || res.SessionsWithNew != 3 || res.SessionsFailed != 1 {
		t.Fatalf("first run result: %+v", res)
	}
	if res.TasksCreated != 2 || res.LLMCalls != 2 || res.TotalNewMessages != 7 {
		t.Fatalf("first run counts: %+v", res)
	}
	if res.WatermarksAdvanced != 2 { // A and noise-only C advanced; B failed
		t.Fatalf("watermarks advanced = %d: %+v", res.WatermarksAdvanced, res)
	}
	// Watermarks: A and C present, B absent, official/hidden absent.
	wmA, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	wmB, _ := st.GetWatermark(ctx, "acct1", "talkerB")
	wmC, _ := st.GetWatermark(ctx, "acct1", "talkerC")
	if wmA == nil || wmA.LastSeq != 3 || wmA.LastTS != base+2 {
		t.Fatalf("watermark A: %+v", wmA)
	}
	if wmB != nil {
		t.Fatalf("failed session B watermark must not advance: %+v", wmB)
	}
	if wmC == nil || wmC.LastSeq != 2 {
		t.Fatalf("noise-only session C watermark: %+v", wmC)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "gh_official"); wm != nil {
		t.Fatal("official account should be skipped")
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "hidden"); wm != nil {
		t.Fatal("hidden session should be skipped")
	}
	// Tasks created for A only; lead time computed.
	tasks, _, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks created = %d: %+v", len(tasks), tasks)
	}
	var reportTask *store.Task
	for i := range tasks {
		if tasks[i].Title == "提交项目报告" {
			reportTask = &tasks[i]
		}
	}
	if reportTask == nil || reportTask.LeadDays != 7 || reportTask.DeadlineDate != "2026-12-24" ||
		reportTask.SourceTalker != "talkerA" || reportTask.SourceAccount != "acct1" || reportTask.SourceType != "wechat" ||
		reportTask.DedupHash == "" {
		t.Fatalf("report task wrong: %+v", reportTask)
	}
	if !sink.has("sync.progress") || !sink.has("sync.completed") || !sink.has("task.changed") {
		t.Fatalf("events missing: %v", sink.events)
	}
	// Ensure LLM was not called for noise-only session C.
	if ext.callCount() != 2 {
		t.Fatalf("extractor calls = %d, want 2", ext.callCount())
	}

	// Second run: B now succeeds; A/C have no fresh messages so no LLM call.
	ext.mu.Lock()
	ext.failErr = nil
	ext.mu.Unlock()
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res2.SessionsFailed != 0 || res2.TasksCreated != 1 || res2.LLMCalls != 1 || res2.SessionsWithNew != 1 || res2.WatermarksAdvanced != 1 {
		t.Fatalf("second run result: %+v", res2)
	}
	wmB, _ = st.GetWatermark(ctx, "acct1", "talkerB")
	if wmB == nil || wmB.LastSeq != 2 || wmB.LastTS != base+1 {
		t.Fatalf("watermark B after retry: %+v", wmB)
	}
	if ext.callCount() != 3 {
		t.Fatalf("extractor calls = %d, want 3", ext.callCount())
	}
	tasks, _, _ = st.ListTasks(ctx, store.TaskFilter{})
	if len(tasks) != 3 {
		t.Fatalf("tasks after retry = %d", len(tasks))
	}

	// Third run: new message on A that fails LLM -> existing watermark preserved.
	backend.addMessage("talkerA", wechat.Message{Seq: 4, Time: base + 30, Content: "论文初稿周五前交"})
	backend.updateSession("talkerA", base+30)
	ext.mu.Lock()
	ext.failErr = map[string]error{"A联系人": errors.New("temporary failure")}
	ext.mu.Unlock()
	res3, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res3.SessionsFailed != 1 || res3.TasksCreated != 0 || res3.SessionsWithNew != 1 {
		t.Fatalf("third run: %+v", res3)
	}
	wmA2, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wmA2 == nil || wmA2.LastSeq != 3 || wmA2.LastTS != base+2 {
		t.Fatalf("existing watermark A rolled back/modified on failure: %+v", wmA2)
	}
	// Fourth run: success reprocesses queued message with a fresh suggestion.
	ext.mu.Lock()
	ext.failErr = nil
	ext.reply = func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交论文初稿", Detail: "周五前", Deadline: "2026-12-25", Priority: "normal"}}, nil
	}
	ext.mu.Unlock()
	res4, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res4.TasksCreated != 1 || res4.SessionsFailed != 0 || res4.WatermarksAdvanced != 1 {
		t.Fatalf("fourth run: %+v", res4)
	}
	wmA3, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wmA3.LastSeq != 4 || wmA3.LastTS != base+30 {
		t.Fatalf("watermark A not advanced: %+v", wmA3)
	}
	// Fifth run with another new message returning a duplicate title -> dedup, still advances.
	backend.addMessage("talkerA", wechat.Message{Seq: 5, Time: base + 60, Content: "再次提醒提交项目报告"})
	backend.updateSession("talkerA", base+60)
	ext.mu.Lock()
	ext.reply = func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交 项目报告！", Detail: "重复", Deadline: "2026-12-24 15:00", Priority: "high"}}, nil
	}
	ext.mu.Unlock()
	res5, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res5.TasksCreated != 0 || res5.TasksDeduplicated != 1 || res5.WatermarksAdvanced != 1 {
		t.Fatalf("fifth run dedup: %+v", res5)
	}
	wmA4, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wmA4.LastSeq != 5 || wmA4.LastTS != base+60 {
		t.Fatalf("watermark A after dedup: %+v", wmA4)
	}
	// Verify sync_runs persisted without chat content/secrets.
	runs, err := st.ListSyncRuns(ctx, 10)
	if err != nil || len(runs) != 5 {
		t.Fatalf("runs = %d err=%v", len(runs), err)
	}
	runJSON, _ := json.Marshal(runs)
	if strings.Contains(string(runJSON), "论文初稿") || strings.Contains(string(runJSON), "提交项目报告") {
		t.Fatalf("sync run leaked chat/task content: %s", runJSON)
	}
}

func TestOrchestratorRescanNoRollbackAndSingleFlight(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	old := now.Add(-20 * time.Hour).Unix()
	recent := now.Add(-5 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A", LastTimestamp: recent}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: old, Content: "旧消息，明天开会"},
			{Seq: 2, Time: recent, Content: "新消息，项目答辩周五"},
		},
	}
	backend := newFakeBackend(sessions, messages)
	block := make(chan struct{})
	entered := make(chan struct{}, 1)
	ext := &fakeExtractor{
		reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-block
			return []llm.TaskSuggestion{{Title: "等待任务", Detail: "", Deadline: "", Priority: "normal"}}, nil
		},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	ctx := context.Background()

	// Seed a high watermark directly to prove rescan never rolls it back.
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 50, now.Unix()+1000); err != nil {
		t.Fatal(err)
	}
	// Async StartSync acquires single-flight.
	run, err := orch.StartSync(SyncRequest{Mode: "rescan", LookbackHours: 24, Now: now})
	if err != nil {
		t.Fatalf("StartSync: %v", err)
	}
	if run.ID == "" || run.Status != "running" {
		t.Fatalf("run: %+v", run)
	}
	if _, err := orch.StartSync(SyncRequest{Mode: "incremental"}); !errors.Is(err, ErrSyncInProgress) {
		t.Fatalf("expected ErrSyncInProgress, got %v", err)
	} else {
		var ipe *SyncInProgressError
		if !errors.As(err, &ipe) || ipe.RunID != run.ID {
			t.Fatalf("in-progress error missing run id: %v", err)
		}
	}
	if _, err := orch.RunSync(ctx, SyncRequest{}); !errors.Is(err, ErrSyncInProgress) {
		t.Fatalf("RunSync during flight expected ErrSyncInProgress, got %v", err)
	}
	// Wait until extractor entered, then release and wait for completion.
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("extractor not called")
	}
	close(block)
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, err := st.GetSyncRun(ctx, run.ID)
		if err == nil && got.Status != "running" {
			if got.Status != "completed" || got.Mode != "rescan" || got.Trigger != "manual" {
				t.Fatalf("finished async run: %+v", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("async run did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Rescan fetched older messages (StartTime floor) but watermark stayed at max seed.
	wm, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wm == nil || wm.LastSeq != 50 || wm.LastTS != now.Unix()+1000 {
		t.Fatalf("rescan rolled back watermark: %+v", wm)
	}
	// Invalid mode rejected before acquiring lock.
	if _, err := orch.RunSync(ctx, SyncRequest{Mode: "bogus"}); !errors.Is(err, store.ErrInvalidInput) {
		t.Fatalf("invalid mode err = %v", err)
	}
}

func TestOrchestratorDecryptFailurePreservesWatermarks(t *testing.T) {
	now := time.Now()
	backend := newFakeBackend([]wechat.Session{{Username: "t", LastTimestamp: now.Unix()}}, map[string][]wechat.Message{"t": {{Seq: 1, Time: now.Unix(), Content: "x"}}})
	backend.decryptErr = errors.New("bad key")
	ext := &fakeExtractor{}
	orch, st := newTestOrchestrator(t, backend, ext, config.Default(), now, nil)
	if _, err := st.AdvanceWatermark(context.Background(), "acct1", "t", 1, now.Unix()); err != nil {
		t.Fatal(err)
	}
	res, err := orch.RunSync(context.Background(), SyncRequest{Now: now})
	if err == nil || res.Status != "failed" {
		t.Fatalf("expected failed sync: res=%+v err=%v", res, err)
	}
	if ext.callCount() != 0 {
		t.Fatal("LLM must not be called when decrypt fails")
	}
	wm, _ := st.GetWatermark(context.Background(), "acct1", "t")
	if wm == nil || wm.LastSeq != 1 {
		t.Fatalf("watermark changed on decrypt failure: %+v", wm)
	}
}

func TestSchedulerRules(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	backend := newFakeBackend(nil, map[string][]wechat.Message{})
	ext := &fakeExtractor{}
	cfg := config.Default()
	cfg.SyncEnabled = true
	cfg.SyncIntervalMin = 60
	cfg.QuietHoursStart = 23
	cfg.QuietHoursEnd = 6
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	sched := NewScheduler(SchedulerOptions{
		Orchestrator: orch,
		Config:       ConfigFunc(func() config.Config { return cfg }),
		Now:          func() time.Time { return now },
		Tick:         time.Millisecond,
	})
	// Initialize lastRun to now as Run() does.
	sched.mu.Lock()
	sched.lastRun = now
	sched.mu.Unlock()
	ctx := context.Background()

	// Disabled: no run.
	cfg.SyncEnabled = false
	now = now.Add(2 * time.Hour)
	if sched.maybeRun(ctx) {
		t.Fatal("disabled scheduler started run")
	}
	// Re-enabled but quiet hours (23:00-06:00): 02:00 next day is quiet.
	cfg.SyncEnabled = true
	now = time.Date(2026, 12, 24, 2, 0, 0, 0, loc)
	sched.mu.Lock()
	sched.lastRun = now.Add(-2 * time.Hour)
	sched.mu.Unlock()
	if sched.maybeRun(ctx) {
		t.Fatal("quiet hours should defer run")
	}
	// Outside quiet window and interval elapsed -> starts sync.
	now = time.Date(2026, 12, 24, 9, 0, 0, 0, loc)
	if !sched.maybeRun(ctx) {
		t.Fatal("expected scheduled sync")
	}
	// Wait for background sync to finish and record trigger.
	deadline := time.Now().Add(2 * time.Second)
	for {
		runs, _ := st.ListSyncRuns(ctx, 5)
		if len(runs) == 1 && runs[0].Status != "running" {
			if runs[0].Trigger != "schedule" {
				t.Fatalf("trigger = %q", runs[0].Trigger)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduled sync did not complete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Interval not elapsed -> no new run.
	now = now.Add(5 * time.Minute)
	if sched.maybeRun(ctx) {
		t.Fatal("interval not elapsed")
	}
	// Interval elapsed -> new run after previous completed.
	now = now.Add(60 * time.Minute)
	if !sched.maybeRun(ctx) {
		t.Fatal("expected second scheduled sync")
	}
}

func TestEnrichTasksForJSON(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	task := store.Task{Title: "项目答辩", Deadline: "今天 23:00", Status: "todo", CreatedAt: now.Unix()}
	EnrichTask(&task, now)
	if task.AdvanceBucket != "advance_pin" || task.LeadDays != 7 || task.DeadlineDate != "2026-12-23" {
		t.Fatalf("enrich: %+v", task)
	}
	b, _ := json.Marshal(task)
	if !strings.Contains(string(b), `"advance_bucket":"advance_pin"`) || !strings.Contains(string(b), `"lead_days":7`) {
		t.Fatalf("json: %s", b)
	}
}

func TestOrchestratorBatchesDigestAndPreservesBatchWatermark(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerLong", DisplayName: "长消息", LastTimestamp: base + 30}}
	msgs := make([]wechat.Message, 0, 30)
	for i := 1; i <= 30; i++ {
		msgs = append(msgs, wechat.Message{
			Talker: "talkerLong", Seq: int64(i), Time: base + int64(i),
			Content: fmt.Sprintf("任务-%02d 明天下午三点前提交项目报告", i),
		})
	}
	backend := newFakeBackend(sessions, map[string][]wechat.Message{"talkerLong": msgs})
	var callNo int32
	ext := &fakeExtractor{
		reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
			n := atomic.AddInt32(&callNo, 1)
			if n == 2 {
				return nil, errors.New("second batch LLM failure")
			}
			return []llm.TaskSuggestion{{Title: fmt.Sprintf("批量任务-%d", n), Detail: "", Deadline: "2026-12-24", Priority: "normal", Ownership: "self", Anchor: 1}}, nil
		},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	ctx := context.Background()

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalNewMessages != 30 || res.LLMCalls != 2 || res.TasksCreated != 1 || res.SessionsFailed != 1 || res.WatermarksAdvanced != 0 {
		t.Fatalf("first batched run: %+v", res)
	}
	// Any batch LLM failure must leave the session watermark preserved so the
	// whole session is retried cleanly (never advance past an unprocessed batch).
	if wm, _ := st.GetWatermark(ctx, "acct1", "talkerLong"); wm != nil {
		t.Fatalf("watermark advanced despite batch failure: %+v", wm)
	}
	ext.mu.Lock()
	if len(ext.calls) != 2 {
		ext.mu.Unlock()
		t.Fatalf("calls = %d", len(ext.calls))
	}
	d1, d2 := ext.calls[0].Digest, ext.calls[1].Digest
	ext.mu.Unlock()
	if !strings.Contains(d1, "任务-01") || !strings.Contains(d1, "任务-24") || strings.Contains(d1, "任务-25") {
		t.Fatalf("first batch digest wrong: %s", d1)
	}
	// Second batch carries the 2-line read-only [前文] overlap from batch 1.
	if !strings.Contains(d2, "[前文]") || !strings.Contains(d2, "任务-23") || !strings.Contains(d2, "任务-24") ||
		!strings.Contains(d2, "任务-25") || !strings.Contains(d2, "任务-30") {
		t.Fatalf("second batch digest wrong: %s", d2)
	}
	if strings.Contains(d1, "[前文]") {
		t.Fatalf("first batch must not contain overlap lines: %s", d1)
	}

	ext.mu.Lock()
	ext.reply = func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		anchor := 1
		if strings.Contains(req.Digest, "[前文]") {
			anchor = 3 // first native line after 2 read-only overlap lines
		}
		return []llm.TaskSuggestion{{Title: "周末买菜做饭", Detail: "", Deadline: "2026-12-25", Priority: "normal", Ownership: "self", Anchor: anchor}}, nil
	}
	ext.mu.Unlock()
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res2.TotalNewMessages != 30 || res2.LLMCalls != 2 || res2.TasksCreated != 1 || res2.TasksDeduplicated != 1 || res2.SessionsFailed != 0 || res2.WatermarksAdvanced != 1 {
		t.Fatalf("retry batched run: %+v", res2)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", "talkerLong")
	if wm == nil || wm.LastSeq != 30 || wm.LastTS != base+30 {
		t.Fatalf("watermark after batch retry: %+v", wm)
	}
	tasks, _, _ := st.ListTasks(ctx, store.TaskFilter{})
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d", len(tasks))
	}
}

func TestOrchestratorFuzzyDedupScopedByAccount(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-5 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	backend := newFakeBackend(sessions, map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Content: "明天提交项目报告"}},
	})
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交项目报告", Detail: "", Deadline: "2026-12-24", Priority: "normal"}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	ctx := context.Background()
	seed := store.Task{
		Title: "提交项目报告", Status: "todo", Priority: "normal", Platform: "macos", SourceType: "wechat",
		SourceAccount: "other_acct", SourceTalker: "talkerA", Deadline: "2026-12-24",
		CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
	}
	ApplyLeadTime(&seed, now)
	seed.DedupHash = DedupHash(seed.SourceAccount, seed.SourceTalker, seed.Title, seed.DeadlineDate)
	if _, err := st.CreateTask(ctx, seed); err != nil {
		t.Fatal(err)
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.TasksCreated != 1 || res.TasksDeduplicated != 0 {
		t.Fatalf("cross-account candidate suppressed task: %+v", res)
	}
	tasks, total, _ := st.ListTasks(ctx, store.TaskFilter{})
	if total != 2 || len(tasks) != 2 {
		t.Fatalf("expected task in both accounts, got %d: %+v", total, tasks)
	}
}

func TestOrchestratorShutdownWaitsForRunSync(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-5 * time.Minute).Unix()
	backend := newFakeBackend(
		[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
		map[string][]wechat.Message{"talkerA": {{Seq: 1, Time: base, Content: "明天提交项目报告"}}},
	)
	entered := make(chan struct{})
	release := make(chan struct{})
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		close(entered)
		<-release
		return []llm.TaskSuggestion{}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, _ := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		_, _ = orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("RunSync did not reach extractor")
	}
	shCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := orch.Shutdown(shCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown did not wait for synchronous RunSync: %v", err)
	}
	close(release)
	select {
	case <-runDone:
	case <-time.After(3 * time.Second):
		t.Fatal("RunSync did not finish after release")
	}
	// A subsequent shutdown observes completion.
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Second)
	defer cancel2()
	if err := orch.Shutdown(ctx2); err != nil {
		t.Fatalf("Shutdown after completion: %v", err)
	}
}

func TestSanitizeSyncErrorRedactsPaths(t *testing.T) {
	perr := &os.PathError{Op: "readdir", Path: "/Users/alice/Library/Application Support/xwechat_files/wxid_private", Err: os.ErrPermission}
	got := sanitizeSyncError(fmt.Errorf("list sessions: %w", perr))
	if strings.Contains(got, "alice") || strings.Contains(got, "wxid_private") || strings.Contains(got, "/Users/") {
		t.Fatalf("sanitizeSyncError leaked path: %q", got)
	}
}

func TestOrchestratorLatestWindowForRescanAndFirstSync(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-20 * time.Minute).Unix()
	newBackend := func() *fakeBackend {
		msgs := make([]wechat.Message, 0, 250)
		for i := 1; i <= 250; i++ {
			msgs = append(msgs, wechat.Message{
				Seq: int64(i), Time: base + int64(i), Content: fmt.Sprintf("明天提交项目报告-%03d", i),
			})
		}
		sess := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 250}}
		return newFakeBackend(sess, map[string][]wechat.Message{"talkerA": msgs})
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	ctx := context.Background()

	runCase := func(name string, seedWM int64, mode string) (*fakeBackend, *SyncResult, *store.Watermark) {
		t.Helper()
		backend := newBackend()
		ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
			return []llm.TaskSuggestion{}, nil
		}}
		orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
		if seedWM > 0 {
			if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", seedWM, base+seedWM); err != nil {
				t.Fatal(err)
			}
		}
		res, err := orch.RunSync(ctx, SyncRequest{Mode: mode, Now: now})
		if err != nil {
			t.Fatalf("%s RunSync: %v", name, err)
		}
		wm, _ := st.GetWatermark(ctx, "acct1", "talkerA")
		return backend, res, wm
	}

	// First incremental sync without watermark and rescan both select the newest
	// 200 messages, not the oldest 200.
	for _, tc := range []struct {
		name   string
		seedWM int64
		mode   string
	}{
		{"first incremental", 0, "incremental"},
		{"rescan without watermark", 0, "rescan"},
		{"rescan with existing watermark", 100, "rescan"},
	} {
		backend, res, wm := runCase(tc.name, tc.seedWM, tc.mode)
		qs := backend.queries["talkerA"]
		if len(qs) != 1 || !qs[0].Latest || qs[0].Limit != 200 {
			t.Fatalf("%s query = %+v, want Latest=true Limit=200", tc.name, qs)
		}
		if res.TotalNewMessages != 200 {
			t.Fatalf("%s new messages = %d, want newest 200", tc.name, res.TotalNewMessages)
		}
		if wm == nil || wm.LastSeq != 250 || wm.LastTS != base+250 {
			t.Fatalf("%s watermark = %+v, want seq 250 (newest window processed)", tc.name, wm)
		}
	}

	// Incremental sync with an existing watermark stays ascending (Latest=false).
	backend, res, wm := runCase("incremental with watermark", 100, "incremental")
	qs := backend.queries["talkerA"]
	if len(qs) != 1 || qs[0].Latest || qs[0].WatermarkTS != base+100 || qs[0].WatermarkSeq != 100 {
		t.Fatalf("watermark query = %+v", qs)
	}
	if res.TotalNewMessages != 150 || wm == nil || wm.LastSeq != 250 {
		t.Fatalf("incremental after watermark: res=%+v wm=%+v", res, wm)
	}
}
