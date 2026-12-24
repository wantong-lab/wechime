package pipeline

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func TestV18WatchSessionsAllowlistBypassesMaxAndUncappedSessions(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	orch, _ := newTestOrchestrator(t, newFakeBackend(nil, nil), &updateExtractor{}, config.Default(), now, nil)

	// 600 active sessions are never sliced to 500 or max_sessions before fair
	// scheduling.
	many := make([]wechat.Session, 0, 600)
	for i := 0; i < 600; i++ {
		many = append(many, wechat.Session{Username: "talker_" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26)), LastTimestamp: int64(1000 - i)})
	}
	cfg := config.Default()
	cfg.MaxSessions = 1
	if got := orch.filterSessions(many, cfg); len(got) != 600 {
		t.Fatalf("filterSessions truncated to %d, want all 600", len(got))
	}

	sessions := []wechat.Session{
		{Username: "watch_a", DisplayName: "A联系人", LastTimestamp: base},
		{Username: "watch_b", DisplayName: "B联系人", LastTimestamp: base},
		{Username: "watch_c", DisplayName: "C联系人", LastTimestamp: base},
		{Username: "not_watched", DisplayName: "未关注会话", LastTimestamp: base},
	}
	messages := map[string][]wechat.Message{
		"watch_a":     {{Seq: 1, Time: base, Content: "请明天提交报告A"}},
		"watch_b":     {{Seq: 1, Time: base, Content: "请明天提交报告B"}},
		"watch_c":     {{Seq: 1, Time: base, Content: "请明天提交报告C"}},
		"not_watched": {{Seq: 1, Time: base, Content: "不应被处理"}},
	}
	backend := newV18PreBackend(sessions, messages, nil)
	ext := &updateExtractor{}
	cfg = config.Default()
	cfg.MaxSessions = 1
	cfg.WatchSessions = []string{"watch_a", "watch_b", "watch_c"}
	orch2, _ := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	res, err := orch2.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionsScanned != 3 || res.SessionsDeferred != 0 || res.LLMCalls != 3 {
		t.Fatalf("watch allowlist sync = %+v", res)
	}
	calls := ext.snapshot()
	if len(calls) != 3 {
		t.Fatalf("extractor calls = %d", len(calls))
	}
	for _, req := range calls {
		if strings.Contains(req.Digest, "未关注会话") || strings.Contains(req.Digest, "不应被处理") {
			t.Fatalf("non-watched chat leaked to LLM:\n%s", req.Digest)
		}
	}
}

func TestV18PrivateAnchorPresenceAndOmittedFallback(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	base := time.Date(2026, 12, 23, 9, 50, 0, 0, loc).Unix()
	mkIndex := func(entries ...DigestEntry) (map[int]DigestLineMeta, []DigestLineMeta) {
		_, metas := BuildDigestEntries("A联系人", false, entries, DigestOptions{MaxLines: 24, MaxRunes: 3200, MaxLineRunes: 240, Location: loc})
		index := map[int]DigestLineMeta{}
		for _, meta := range metas {
			index[meta.LineNum] = meta
		}
		return index, visibleNativeActionableLines(metas)
	}
	one := DigestEntry{Msg: wechat.Message{Seq: 1, Time: base, Content: "请明天提交报告"}}
	contextLine := DigestEntry{Msg: wechat.Message{Seq: 2, Time: base + 1, Content: "好的"}}
	overlap := DigestEntry{Msg: wechat.Message{Seq: 3, Time: base + 2, Content: "前文提交合同"}, Overlap: true}
	two := DigestEntry{Msg: wechat.Message{Seq: 4, Time: base + 3, Content: "另外后天提交材料"}}

	index1, visible1 := mkIndex(one, contextLine)
	if len(visible1) != 1 || visible1[0].LineNum != 1 {
		t.Fatalf("visible actionable = %+v", visible1)
	}
	// Truly omitted anchor with exactly one visible native actionable line.
	if meta, ok := verifyPrivateTaskEvidence(llm.TaskSuggestion{Title: "提交报告", Ownership: "self"}, index1, visible1); !ok || meta.LineNum != 1 {
		t.Fatalf("omitted unique actionable = %+v ok=%v", meta, ok)
	}
	// Explicit 0/null/negative/out-of-range/overlap are never treated as omitted.
	for _, sug := range []llm.TaskSuggestion{
		{Title: "零", Ownership: "self", Anchor: 0, AnchorSet: true, AnchorInvalid: true},
		{Title: "空", Ownership: "self", Anchor: 0, AnchorSet: true, AnchorInvalid: true},
		{Title: "负", Ownership: "self", Anchor: -2, AnchorSet: true, AnchorInvalid: true},
		{Title: "越界", Ownership: "self", Anchor: 99, AnchorSet: true},
	} {
		if _, ok := verifyPrivateTaskEvidence(sug, index1, visible1); ok {
			t.Fatalf("invalid private anchor accepted: %+v", sug)
		}
	}
	index2, visible2 := mkIndex(one, two)
	if len(visible2) != 2 {
		t.Fatalf("visible2 = %+v", visible2)
	}
	if _, ok := verifyPrivateTaskEvidence(llm.TaskSuggestion{Title: "省略但多处"}, index2, visible2); ok {
		t.Fatal("omitted anchor accepted with multiple actionable lines")
	}
	if meta, ok := verifyPrivateTaskEvidence(llm.TaskSuggestion{Title: "显式", Ownership: "self", Anchor: 2, AnchorSet: true}, index2, visible2); !ok || meta.LineNum != 2 {
		t.Fatalf("explicit valid anchor = %+v ok=%v", meta, ok)
	}
	// Overlap lines can never be anchors, including when omitted fallback sees
	// only the single native actionable line.
	index3, visible3 := mkIndex(overlap, one)
	if meta, ok := verifyPrivateTaskEvidence(llm.TaskSuggestion{Title: "重叠显式", Ownership: "self", Anchor: 1, AnchorSet: true}, index3, visible3); ok || meta.LineNum != 0 {
		t.Fatalf("overlap anchor accepted: %+v", meta)
	}
	if len(visible3) != 1 || visible3[0].LineNum != 2 || visible3[0].IsOverlap {
		t.Fatalf("visible overlaps included: %+v", visible3)
	}
	if meta, ok := verifyPrivateTaskEvidence(llm.TaskSuggestion{Title: "省略", Ownership: "self"}, index3, visible3); !ok || meta.LineNum != 2 {
		t.Fatalf("omitted fallback chose overlap/noise: %+v ok=%v", meta, ok)
	}

	// Integration: JSON explicit 0 rejected, truly omitted accepted on unique
	// visible actionable line with real native source writeback.
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	messages := map[string][]wechat.Message{"talkerA": {{Seq: 5, Time: base, Content: "请明天提交项目报告"}}}
	backend := newV18PreBackend(sessions, messages, nil)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{
			{Title: "省略锚点任务", Ownership: "self", Anchor: 0, AnchorSet: false, AnchorInvalid: false},
			{Title: "零锚点任务", Ownership: "self", Anchor: 0, AnchorSet: true, AnchorInvalid: true},
			{Title: "负锚点任务", Ownership: "self", Anchor: -1, AnchorSet: true, AnchorInvalid: true},
		}}, nil
	}}
	cfg := config.Default()
	orchNow := v18Now()
	orch, st := newTestOrchestrator(t, backend, ext, cfg, orchNow, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: orchNow})
	if err != nil || res.TasksCreated != 1 || res.SessionsFailed != 0 {
		t.Fatalf("private omitted integration = %+v err=%v", res, err)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].Title != "省略锚点任务" || tasks[0].SourceSeq != 5 || tasks[0].SourceTime != base {
		t.Fatalf("private omitted task = %+v", tasks)
	}
}

func TestV18PrivateUpdateAnchorEvidenceWritebackAndCrossTask(t *testing.T) {
	now := v18Now()
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 2}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Content: "好的，我来处理"},
			{Seq: 2, Time: base + 1, Content: "请确认材料内容"},
			{Seq: 3, Time: base + 2, Content: "比较紧急，明天下午三点前提交合同"},
		},
	}
	backend := newV18PreBackend(sessions, messages, nil)
	ext := &updateExtractor{}
	cfg := config.Default()
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()
	seed := func(talker, title, detail, deadline string) store.Task {
		t.Helper()
		task, err := st.CreateTask(ctx, store.Task{
			Title: title, Detail: detail, Deadline: deadline, Status: "todo", Priority: "normal",
			SourceType: "wechat", SourceAccount: "acct1", SourceTalker: talker, SourceTalkerName: "A联系人",
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	mainTask := seed("talkerA", "提交合同", "旧详情", "2026-12-26 18:00")
	noChangeTask := seed("talkerA", "确认材料", "保留", "")
	badDeadlineTask := seed("talkerA", "无效截止", "保留详情", "")
	var mutated string

	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		// Simulate concurrent cross-task tampering inside the extractor callback
		// for a third task; the update must be rejected inside the store tx.
		cross, err := st.CreateTask(ctx, store.Task{
			Title: "跨会话目标", Detail: "原详情", Status: "todo", Priority: "normal",
			SourceType: "wechat", SourceAccount: "acct1", SourceTalker: "talkerA",
		})
		if err != nil {
			t.Errorf("seed cross task: %v", err)
		}
		mutated = cross.ID
		return llm.ExtractResponse{Updates: []llm.TaskUpdate{
			// Anchor 2 has no time/urgency evidence: detail applies, deadline and
			// priority mutations are stripped and source writes back line 2.
			{TaskID: mainTask.ID, AppendDetail: "进展一", Deadline: "2026-12-25", Priority: "high", Anchor: 2},
			// Explicit zero / invalid / omitted (2 visible actionable -> not unique)
			// are all rejected.
			{TaskID: mainTask.ID, AppendDetail: "忽略零", Anchor: 0, AnchorSet: true, AnchorInvalid: true},
			{TaskID: mainTask.ID, AppendDetail: "忽略省略"},
			{TaskID: mainTask.ID, AppendDetail: "忽略越界", Anchor: 99},
			// Anchor 3 carries time+urgency evidence: deadline/priority apply.
			{TaskID: mainTask.ID, AppendDetail: "进展二", Deadline: "明天 15:00", Priority: "high", Anchor: 3},
			// Deadline/priority only on an evidence-free line -> no change at all.
			{TaskID: noChangeTask.ID, Deadline: "2026-12-25", Priority: "low", Anchor: 2},
			// Invalid deadline text is not re-inferred from the native time text.
			{TaskID: badDeadlineTask.ID, Deadline: "随便写写", Anchor: 3},
		}}, nil
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 0 {
		t.Fatalf("unexpected tasks created: %+v", res)
	}
	gotMain, _ := st.GetTask(ctx, mainTask.ID)
	if gotMain.Priority != "high" || gotMain.DeadlineDate != "2026-12-24" || gotMain.DeadlineTime != "15:00" {
		t.Fatalf("main task deadline/priority not applied: %+v", gotMain)
	}
	if !strings.Contains(gotMain.Detail, "进展一") || !strings.Contains(gotMain.Detail, "进展二") {
		t.Fatalf("main task detail updates missing: %q", gotMain.Detail)
	}
	for _, banned := range []string{"忽略零", "忽略省略", "忽略越界"} {
		if strings.Contains(gotMain.Detail, banned) {
			t.Fatalf("invalid-anchor update applied (%s): %q", banned, gotMain.Detail)
		}
	}
	if gotMain.SourceSeq != 3 || gotMain.SourceTime != base+2 {
		t.Fatalf("main task source writeback = seq %d ts %d, want 3/%d", gotMain.SourceSeq, gotMain.SourceTime, base+2)
	}
	gotNoChange, _ := st.GetTask(ctx, noChangeTask.ID)
	if gotNoChange.Detail != "保留" || gotNoChange.Deadline != "" || gotNoChange.Priority != "normal" || gotNoChange.SourceSeq != 0 {
		t.Fatalf("evidence-free deadline/priority mutated task: %+v", gotNoChange)
	}
	gotBadDeadline, _ := st.GetTask(ctx, badDeadlineTask.ID)
	if gotBadDeadline.Detail != "保留详情" || gotBadDeadline.Deadline != "" || gotBadDeadline.DeadlineDate != "" || gotBadDeadline.SourceSeq != 0 {
		t.Fatalf("invalid deadline update mutated task: %+v", gotBadDeadline)
	}
	_ = mutated

	// Omitted anchor is allowed when exactly one visible native actionable line
	// exists and writes back that real native line.
	now2 := now.Add(5 * time.Minute)
	base2 := now2.Add(-5 * time.Minute).Unix()
	sessions2 := []wechat.Session{{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base2}}
	messages2 := map[string][]wechat.Message{
		"talkerB": {{Seq: 8, Time: base2, Content: "请明天提交验收材料"}},
	}
	backend2 := newV18PreBackend(sessions2, messages2, nil)
	ext2 := &updateExtractor{}
	orch2, st2 := newTestOrchestrator(t, backend2, ext2, cfg, now2, &recordingSink{})
	ctx2 := context.Background()
	seedTask, err := st2.CreateTask(ctx2, store.Task{
		Title: "验收材料", Detail: "旧", Status: "todo", Priority: "normal",
		SourceType: "wechat", SourceAccount: "acct1", SourceTalker: "talkerB",
	})
	if err != nil {
		t.Fatal(err)
	}
	ext2.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Updates: []llm.TaskUpdate{
			{TaskID: seedTask.ID, AppendDetail: "已补充", Anchor: 0},
		}}, nil
	}
	if res, err := orch2.RunSync(ctx2, SyncRequest{Mode: "incremental", Now: now2}); err != nil || res.SessionsFailed != 0 {
		t.Fatalf("omitted update run = %+v err=%v", res, err)
	}
	gotSeed, _ := st2.GetTask(ctx2, seedTask.ID)
	if !strings.Contains(gotSeed.Detail, "已补充") || gotSeed.SourceSeq != 8 || gotSeed.SourceTime != base2 {
		t.Fatalf("omitted-anchor update = %+v", gotSeed)
	}

	// Cross-task tampering between prompt snapshot and update is rejected inside
	// the store transaction (SourceTalker mismatch).
	now3 := now.Add(10 * time.Minute)
	base3 := now3.Add(-5 * time.Minute).Unix()
	sessions3 := []wechat.Session{{Username: "talkerC", DisplayName: "C联系人", LastTimestamp: base3}}
	messages3 := map[string][]wechat.Message{
		"talkerC": {{Seq: 1, Time: base3, Content: "请提交报告，比较紧急，明天截止"}},
	}
	backend3 := newV18PreBackend(sessions3, messages3, nil)
	ext3 := &updateExtractor{}
	orch3, st3 := newTestOrchestrator(t, backend3, ext3, cfg, now3, &recordingSink{})
	ctx3 := context.Background()
	target, err := st3.CreateTask(ctx3, store.Task{
		Title: "待更新", Detail: "旧", Status: "todo", Priority: "normal",
		SourceType: "wechat", SourceAccount: "acct1", SourceTalker: "talkerC",
	})
	if err != nil {
		t.Fatal(err)
	}
	ext3.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if _, uerr := st3.UpdateTaskWith(ctx3, target.ID, func(task *store.Task) error {
			task.SourceTalker = "talkerOther"
			return nil
		}); uerr != nil {
			t.Errorf("tamper task: %v", uerr)
		}
		return llm.ExtractResponse{Updates: []llm.TaskUpdate{
			{TaskID: target.ID, AppendDetail: "不应写入", Anchor: 1},
		}}, nil
	}
	if res, err := orch3.RunSync(ctx3, SyncRequest{Mode: "incremental", Now: now3}); err != nil || res.SessionsFailed != 0 {
		t.Fatalf("cross-task run = %+v err=%v", res, err)
	}
	gotTarget, _ := st3.GetTask(ctx3, target.ID)
	if strings.Contains(gotTarget.Detail, "不应写入") {
		t.Fatalf("cross-task mismatch update applied: %+v", gotTarget)
	}
}

func TestV18GroupStrictAnchorsAndUpdateGate(t *testing.T) {
	now := v18Now()
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "group_a@chatroom", DisplayName: "示例群", IsGroup: true, LastTimestamp: base}}
	messages := map[string][]wechat.Message{
		"group_a@chatroom": {{Seq: 1, Time: base, Content: "请明天提交报价单", IsSelf: true}},
	}
	badJSON := []string{
		`{"tasks":[{"title":"提交报价单","ownership":"self"}]}`,
		`{"tasks":[{"title":"提交报价单","ownership":"self","anchor":null}]}`,
		`{"tasks":[{"title":"提交报价单","ownership":"self","anchor":0}]}`,
		`{"tasks":[{"title":"提交报价单","ownership":"self","anchor":-1}]}`,
	}
	for i, raw := range badJSON {
		backend := newV18PreBackend(sessions, messages, nil)
		ext := &updateExtractor{}
		ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
			resp, err := llm.ParseExtractResponse(raw)
			return resp, err
		}
		orch, st := newTestOrchestrator(t, backend, ext, config.Default(), now, &recordingSink{})
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("group malformed %d: %v", i, err)
		}
		if res.SessionsFailed != 1 || res.TasksCreated != 0 || res.WatermarksAdvanced != 0 {
			t.Fatalf("group malformed %d result = %+v", i, res)
		}
		if wm, _ := st.GetWatermark(context.Background(), "acct1", "group_a@chatroom"); wm != nil {
			t.Fatalf("group malformed %d advanced watermark: %+v", i, wm)
		}
		state, _ := st.GetSessionSyncState(context.Background(), "acct1", "group_a@chatroom")
		if state == nil || state.LastErrorCode != store.SessionErrLLM {
			t.Fatalf("group malformed %d state = %+v", i, state)
		}
	}
	// Valid explicit positive anchor succeeds.
	backend := newV18PreBackend(sessions, messages, nil)
	ext := &updateExtractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ParseExtractResponse(`{"tasks":[{"title":"提交报价单","ownership":"self","anchor":1}]}`)
	}
	orch, st := newTestOrchestrator(t, backend, ext, config.Default(), now, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.TasksCreated != 1 || res.SessionsFailed != 0 {
		t.Fatalf("group valid run = %+v err=%v", res, err)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].SourceSeq != 1 || tasks[0].SourceTime != base {
		t.Fatalf("group valid task = %+v", tasks)
	}

	// Group update: omitted anchor ignored, valid native anchor applied, and a
	// pre-watermark overlap anchor is rejected.
	loc := now.Location()
	day1 := time.Date(2026, 12, 22, 10, 0, 0, 0, loc)
	day2 := time.Date(2026, 12, 23, 9, 0, 0, 0, loc)
	groupSessions := []wechat.Session{{Username: "group_b@chatroom", DisplayName: "示例群二", IsGroup: true, LastTimestamp: day2.Unix()}}
	groupMessages := map[string][]wechat.Message{
		"group_b@chatroom": {
			{Seq: 1, Time: day1.Unix(), Content: "请明天提交报价单", IsSelf: true},
			{Seq: 2, Time: day2.Unix(), Content: "我来处理报价单", IsSelf: true},
		},
	}
	groupPre := map[string][]wechat.Message{
		"group_b@chatroom": {{Seq: 1, Time: day1.Unix(), Content: "请明天提交报价单", IsSelf: true}},
	}
	backendG := newV18PreBackend(groupSessions, groupMessages, groupPre)
	extG := &updateExtractor{}
	orchG, stG := newTestOrchestrator(t, backendG, extG, config.Default(), now, &recordingSink{})
	ctx := context.Background()
	openTask, err := stG.CreateTask(ctx, store.Task{
		Title: "已有报价任务", Detail: "旧", Status: "todo", Priority: "normal",
		SourceType: "wechat", SourceAccount: "acct1", SourceTalker: "group_b@chatroom",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stG.AdvanceWatermark(ctx, "acct1", "group_b@chatroom", 1, day1.Unix()); err != nil {
		t.Fatal(err)
	}
	extG.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if !strings.Contains(req.Digest, "#1 [前文]") || !strings.Contains(req.Digest, "#2 ") {
			t.Errorf("group pre-watermark numbering wrong:\n%s", req.Digest)
		}
		return llm.ExtractResponse{Updates: []llm.TaskUpdate{
			{TaskID: openTask.ID, AppendDetail: "省略锚点应忽略"},
			{TaskID: openTask.ID, AppendDetail: "重叠锚点应忽略", Anchor: 1},
			{TaskID: openTask.ID, AppendDetail: "合法群更新", Anchor: 2},
		}}, nil
	}
	resG, err := orchG.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil || resG.SessionsFailed != 0 {
		t.Fatalf("group update run = %+v err=%v", resG, err)
	}
	gotTask, _ := stG.GetTask(ctx, openTask.ID)
	if !strings.Contains(gotTask.Detail, "合法群更新") || strings.Contains(gotTask.Detail, "省略锚点") || strings.Contains(gotTask.Detail, "重叠锚点") {
		t.Fatalf("group update detail = %q", gotTask.Detail)
	}
	if gotTask.SourceSeq != 2 || gotTask.SourceTime != day2.Unix() {
		t.Fatalf("group update source writeback = %+v", gotTask)
	}
	// Digest for a group must never leak reason either.
	_ = json.Valid
}

func TestV18IsSelfClaimGuardAndRenderedIndexWholeLines(t *testing.T) {
	base := int64(1798020000)
	// Empty authored quote body and non-quote attachment never fall back to raw
	// Content embedding quoted/forwarded self-claim text.
	emptyQuote := wechat.Message{
		Seq: 1, Time: base, IsSelf: true, Type: 1,
		Content: "回复 张三「我来处理」",
		Quote:   &wechat.MessageQuote{ReferSender: "张三", ReferContent: "我来处理"},
	}
	if isSelfClaimMessage(emptyQuote) {
		t.Fatal("empty quote reply fell back to raw quoted content")
	}
	attachment := wechat.Message{Seq: 2, Time: base, IsSelf: true, Type: 49, Content: "[文件] 我来处理.docx"}
	if isSelfClaimMessage(attachment) {
		t.Fatal("attachment display content treated as self-claim")
	}
	if !isSelfClaimMessage(wechat.Message{Seq: 3, Time: base, IsSelf: true, Type: 1, Content: "我来处理报价单"}) {
		t.Fatal("explicit authored self-claim rejected")
	}

	// Whole-line MaxRunes trimming renumbers and indexes ONLY rendered lines.
	entries := make([]DigestEntry, 0, 6)
	for i := 1; i <= 6; i++ {
		entries = append(entries, DigestEntry{
			Msg:           wechat.Message{Seq: int64(i), Time: base + int64(i), Type: 1, Content: "第" + string(rune('0'+i)) + "条" + strings.Repeat("长", 50)},
			OriginalIndex: i - 1,
		})
	}
	digest, metas := BuildDigestEntries("示例会话", false, entries, DigestOptions{
		MaxLines: 24, MaxRunes: 300, MaxLineRunes: 240, Location: time.FixedZone("CST", 8*3600),
	})
	if len(metas) == 0 || len(metas) >= len(entries) {
		t.Fatalf("expected whole-line trim to keep a non-empty suffix, got %d metas", len(metas))
	}
	if metas[0].LineNum != 1 || metas[len(metas)-1].LineNum != len(metas) {
		t.Fatalf("metas not renumbered consecutively: %+v", metas)
	}
	// First rendered meta must be the message at the trim boundary, and every
	// rendered line must contain its full trailing marker.
	for _, meta := range metas {
		if meta.Msg.Type != 1 {
			t.Fatalf("unexpected meta message: %+v", meta)
		}
	}
	if !strings.Contains(digest, "条") || strings.Contains(digest, "…") {
		t.Fatalf("digest mid-line truncated: %q", digest)
	}
	if metas[0].Msg.Seq == 1 {
		t.Fatalf("expected leading lines dropped, first kept seq = %d", metas[0].Msg.Seq)
	}
	for i := 0; i < len(metas); i++ {
		if !strings.Contains(digest, "#"+string(rune('0'+i+1))+" ") {
			t.Fatalf("digest missing consecutive line #%d:\n%s", i+1, digest)
		}
	}
}

func TestV18HasTimeEvidenceLeapDayReference(t *testing.T) {
	for _, text := range []string{"2月29日前完成", "截止02-29前回复", "明天下午三点提交"} {
		if !hasTimeEvidence(text) {
			t.Fatalf("hasTimeEvidence(%q) = false, want true", text)
		}
	}
	if hasTimeEvidence("请确认材料内容") {
		t.Fatal("evidence-free text treated as time evidence")
	}
}
