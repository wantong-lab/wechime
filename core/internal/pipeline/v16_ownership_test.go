package pipeline

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

const v16GroupTalker = "53620460222@chatroom"

func v16Clock() (time.Time, int64) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, loc)
	return now, now.Add(-10 * time.Minute).Unix()
}

func v16GroupSession(lastTS int64) wechat.Session {
	return wechat.Session{Username: v16GroupTalker, DisplayName: "示例项目群", IsGroup: true, LastTimestamp: lastTS}
}

func v16RunGroup(t *testing.T, msgs []wechat.Message, ext TaskExtractor, cfg config.Config, now time.Time, base int64) (*SyncResult, *store.Store, *fakeExtractor) {
	t.Helper()
	backend := newFakeBackend([]wechat.Session{v16GroupSession(base + int64(len(msgs)))}, map[string][]wechat.Message{v16GroupTalker: msgs})
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	fe, _ := ext.(*fakeExtractor)
	return res, st, fe
}

// Scenario 1: Qingdao Port — FakeExtractor forces ownership:"self" on an
// @田工 message; deterministic gate must reject it (0 tasks).
func TestV16GroupOwnershipGateQingdaoPort(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{{
		Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
		Content:         "@启明星辰-田详亮 明天下午三点前提交港口安全报告",
		AtOthers:        "启明星辰-田详亮",
		HasOtherMention: true,
	}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{
			Title: "提交港口安全报告", Detail: "明天下午三点前", Deadline: "2026-12-25 15:00",
			Priority: "high", Ownership: "self", Anchor: 1,
		}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0: %+v", res.TasksCreated, res)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
	if fe.callCount() != 1 {
		t.Fatalf("LLM calls = %d, want 1", fe.callCount())
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	if !strings.Contains(digest, "[仅@他人: 启明星辰-田详亮]") {
		t.Fatalf("digest missing others-only tag:\n%s", digest)
	}
}

// Scenario 2: unresolved stranger wxid in <atuserlist> sets HasOtherMention
// even with empty AtOthers; digest shows bare [仅@他人] and gate rejects.
func TestV16GroupOwnershipGateUnresolvedStranger(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{{
		Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
		Content: "请尽快处理这份材料", HasOtherMention: true,
	}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "处理材料", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	if !strings.Contains(digest, "[仅@他人]") || strings.Contains(digest, "[仅@他人:") {
		t.Fatalf("digest unresolved others tag wrong:\n%s", digest)
	}
}

// Scenario 3: the 8th @-mentioned user is selfWxid (past the 6-name display
// cap) -> AtSelf true -> task created.
func TestV16GroupOwnershipGateSelfPastDisplayCap(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{{
		Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
		Content: "请第八位同事确认方案", AtSelf: true, HasOtherMention: true,
		AtOthers: "甲、乙、丙、丁、戊、己",
	}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "确认方案", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 1 {
		t.Fatalf("TasksCreated = %d, want 1: %+v", res.TasksCreated, res)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].SourceSeq != 1 || tasks[0].SourceTime != base {
		t.Fatalf("tasks = %+v", tasks)
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	if !strings.Contains(digest, "[@了我]") || strings.Contains(digest, "[仅@他人") {
		t.Fatalf("digest self mention tag wrong:\n%s", digest)
	}
}

// Scenario 4: others-assigned @田工 plus an unrelated IsSelf message in the
// same batch -> 0 tasks for the @田工 item even if the model lists the
// unrelated self line as support.
func TestV16GroupOwnershipGateUnrelatedSelfSupport(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
			Content: "@田工 明天前提交出口测试报告", AtOthers: "田工", HasOtherMention: true},
		{Seq: 2, Time: base + 1, Type: 1, IsSelf: true, Content: "会议室订好了"},
	}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{
			Title: "提交出口测试报告", Ownership: "self", Anchor: 1, Support: []int{2},
		}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, _ := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
}

// Scenario 5: others-assigned @田工 plus an explicit IsSelf claim in support
// ("出口我来测") -> 1 task anchored on the claim message.
func TestV16GroupOwnershipGateSelfClaimSupportAnchor(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
			Content: "@田工 明天前提交出口测试报告", AtOthers: "田工", HasOtherMention: true},
		{Seq: 2, Time: base + 1, Type: 1, IsSelf: true, Content: "出口我来测"},
	}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{
			Title: "出口测试", Ownership: "self", Anchor: 1, Support: []int{2},
		}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, _ := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 1 {
		t.Fatalf("TasksCreated = %d, want 1: %+v", res.TasksCreated, res)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	if tasks[0].SourceSeq != 2 || tasks[0].SourceTime != base+1 {
		t.Fatalf("task anchor = seq %d time %d, want claim seq 2 time %d", tasks[0].SourceSeq, tasks[0].SourceTime, base+1)
	}
}

// Scenario 6: quote reply whose ReferContent contains @所有人 while the reply
// says 通知取消 -> AtAllMeta/AtAllText false -> 0 tasks.
func TestV16QuoteReferAtAllNotAuthored(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{{
		Seq: 1, Time: base, Type: 49, Sender: "wxid_zhao", SenderName: "赵工",
		Content: "回复 王工「@所有人 明天下午三点前提交报告」：通知取消",
		Quote:   &wechat.MessageQuote{ReferSender: "王工", ReferContent: "@所有人 明天下午三点前提交报告"},
	}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交报告", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	if strings.Contains(digest, "[@所有人]") {
		t.Fatalf("quoted @所有人 leaked into digest tag:\n%s", digest)
	}
	if !strings.Contains(digest, "通知取消") {
		t.Fatalf("reply body missing from digest:\n%s", digest)
	}
}

// Scenario 7: quote reply with 240-rune ReferContent + "我来处理" reply ->
// digest preserves the reply body intact and bounds the quote snippet.
func TestV16QuoteReplyDigestPreservesReply(t *testing.T) {
	now, base := v16Clock()
	longRefer := strings.Repeat("引", 240)
	msgs := []wechat.Message{{
		Seq: 1, Time: base, Type: 49, IsSelf: true,
		Content: "回复 王工「" + longRefer + "」：我来处理",
		Quote:   &wechat.MessageQuote{ReferSender: "王工", ReferContent: longRefer},
	}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "处理引用事项", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 1 {
		t.Fatalf("TasksCreated = %d, want 1", res.TasksCreated)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 1 || tasks[0].SourceSeq != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	if !strings.Contains(digest, "我来处理") {
		t.Fatalf("reply body lost from digest:\n%s", digest)
	}
	if strings.Contains(digest, longRefer) {
		t.Fatalf("full 240-rune quote leaked into digest:\n%s", digest)
	}
	marker := "[引用 王工: "
	start := strings.Index(digest, marker)
	if start < 0 {
		t.Fatalf("digest missing bounded quote snippet:\n%s", digest)
	}
	rest := digest[start+len(marker):]
	end := strings.Index(rest, "]")
	if end < 0 {
		t.Fatalf("digest quote snippet unterminated:\n%s", digest)
	}
	if got := utf8.RuneCountInString(rest[:end]); got > 80 {
		t.Fatalf("quote snippet runes = %d, want <= 80", got)
	}
}

// Scenario 8: hallucinated / out-of-range / overlap-line anchors -> 0 tasks.
func TestV16AnchorRejections(t *testing.T) {
	now, base := v16Clock()
	msgs := make([]wechat.Message, 0, 25)
	for i := 1; i <= 25; i++ {
		msgs = append(msgs, wechat.Message{
			Seq: int64(i), Time: base + int64(i), Type: 1, IsSelf: true,
			Content: fmt.Sprintf("我来处理第%d项工作", i),
		})
	}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		if strings.Contains(req.Digest, "[前文]") {
			return []llm.TaskSuggestion{{Title: "重叠锚点任务", Ownership: "self", Anchor: 1}}, nil
		}
		return []llm.TaskSuggestion{
			{Title: "越界锚点任务", Ownership: "self", Anchor: 99},
			{Title: "缺失锚点任务", Ownership: "self", Anchor: 0},
		}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, _ := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
}

// Scenario 9: cross-account same-group updates, non-prompted task IDs and
// isolated others-mention anchors are all blocked.
func TestV16UpdatesStrictIsolation(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Content: "我来处理出口测试"},
		{Seq: 2, Time: base + 1, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
			Content: "@田工 明天提交报告", AtOthers: "田工", HasOtherMention: true},
	}
	backend := newFakeBackend([]wechat.Session{v16GroupSession(base + 2)}, map[string][]wechat.Message{v16GroupTalker: msgs})
	ext := &updateExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	ctx := context.Background()

	seed := func(account, title, detail string) store.Task {
		t.Helper()
		task, err := st.CreateTask(ctx, store.Task{
			Title: title, Detail: detail, Status: "todo", Priority: "normal",
			SourceType: "wechat", SourceAccount: account, SourceTalker: v16GroupTalker,
			SourceTalkerName: "示例项目群",
		})
		if err != nil {
			t.Fatalf("seed %s: %v", title, err)
		}
		return task
	}
	taskA := seed("acct1", "已有任务A", "旧A")
	otherAccount := seed("other_acct", "其他账号任务", "旧B")
	extras := make([]store.Task, 0, 8)
	for i := 0; i < 8; i++ {
		extras = append(extras, seed("acct1", fmt.Sprintf("额外任务%d", i), "旧"))
	}
	nonPrompted := extras[len(extras)-1]

	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			Tasks: []llm.TaskSuggestion{},
			Updates: []llm.TaskUpdate{
				{TaskID: taskA.ID, AppendDetail: "合法更新", Anchor: 1},
				{TaskID: otherAccount.ID, AppendDetail: "跨账号更新"},
				{TaskID: nonPrompted.ID, AppendDetail: "未提示任务更新"},
				{TaskID: taskA.ID, AppendDetail: "他人指派更新", Anchor: 2},
			},
		}, nil
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	calls := ext.snapshot()
	if len(calls) != 1 {
		t.Fatalf("extractor calls = %d, want 1", len(calls))
	}
	if len(calls[0].SessionOpenTasks) != 8 {
		t.Fatalf("SessionOpenTasks len = %d, want 8", len(calls[0].SessionOpenTasks))
	}
	for _, ref := range calls[0].SessionOpenTasks {
		if ref.ID == otherAccount.ID || ref.ID == nonPrompted.ID {
			t.Fatalf("prompt snapshot leaked non-prompted task: %+v", ref)
		}
	}
	gotA, _ := st.GetTask(ctx, taskA.ID)
	if !strings.Contains(gotA.Detail, "合法更新") {
		t.Fatalf("prompted task update not applied: %q", gotA.Detail)
	}
	if strings.Contains(gotA.Detail, "他人指派更新") {
		t.Fatalf("others-mention anchor update applied: %q", gotA.Detail)
	}
	gotOther, _ := st.GetTask(ctx, otherAccount.ID)
	if gotOther.Detail != "旧B" {
		t.Fatalf("cross-account update applied: %q", gotOther.Detail)
	}
	gotNonPrompted, _ := st.GetTask(ctx, nonPrompted.ID)
	if gotNonPrompted.Detail != "旧" {
		t.Fatalf("non-prompted task update applied: %q", gotNonPrompted.Detail)
	}
}

// Scenario 10: group screenshot without any self-relevance signal is skipped
// before image read / vision LLM call -> 0 tasks.
func TestV16GroupVisionGating(t *testing.T) {
	now, base := v16Clock()
	const imgID = "12121212121212121212121212121212"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgID, Sender: "wxid_vendor", SenderName: "某供应商"},
		{Seq: 2, Time: base + 10, Type: 1, Content: "明天下午三点前提交报价单", Sender: "wxid_vendor", SenderName: "某供应商"},
	}
	backend := newVisionTestBackend([]wechat.Session{v16GroupSession(base + 10)}, map[string][]wechat.Message{v16GroupTalker: msgs})
	backend.putImage(imgID, &wechat.DecodedImage{Data: []byte("vendor-screenshot"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	ext := &visionTestExtractor{
		imageReply: func(req llm.ImageExtractRequest) ([]llm.TaskSuggestion, error) {
			t.Fatal("vision must be skipped for group screenshot without self-relevance")
			return nil, nil
		},
		textReply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
			return []llm.TaskSuggestion{{Title: "提交报价单", Ownership: "self", Anchor: 1}}, nil
		},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	if len(backend.reads()) != 0 {
		t.Fatalf("image reads = %v, want none", backend.reads())
	}
	if len(ext.imageRequests()) != 0 {
		t.Fatalf("vision calls = %d, want 0", len(ext.imageRequests()))
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
}

// Group vision with an adjacent self signal is allowed and carries group
// ownership context in ImageExtractRequest.
func TestV16GroupVisionRequestContext(t *testing.T) {
	now, base := v16Clock()
	const imgID = "34343434343434343434343434343434"
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 3, Content: "[图片]", ImageID: imgID, Sender: "wxid_vendor", SenderName: "某供应商"},
		{Seq: 2, Time: base + 10, Type: 1, IsSelf: true, Content: "我来处理这个截图"},
	}
	backend := newVisionTestBackend([]wechat.Session{v16GroupSession(base + 10)}, map[string][]wechat.Message{v16GroupTalker: msgs})
	backend.putImage(imgID, &wechat.DecodedImage{Data: []byte("relevant-screenshot"), Format: "jpg", MIME: "image/jpeg", Encryption: "plaintext"})
	ext := &visionTestExtractor{
		summaryReply: func(req llm.ImageSummaryRequest) (string, error) {
			return `{"summary":"截图显示项目通知：周五前提交报价单"}`, nil
		},
		textReply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
			return []llm.TaskSuggestion{{Title: "处理截图事项", Ownership: "self", Anchor: 2}}, nil
		},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.VisionEnabled = true
	cfg.VisionMaxImagesPerSync = 3
	cfg.SelfAliases = []string{"皖桐"}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	reqs := ext.summaryRequests()
	if len(reqs) != 1 {
		t.Fatalf("vision summary calls = %d, want 1", len(reqs))
	}
	if len(ext.imageRequests()) != 0 {
		t.Fatalf("legacy ExtractFromImage calls = %d, want 0", len(ext.imageRequests()))
	}
	req := reqs[0]
	if !req.IsGroup || req.IsSelf || req.AtSelf || req.HasOtherMention {
		t.Fatalf("vision group flags wrong: %+v", req)
	}
	if len(req.SelfNames) != 1 || req.SelfNames[0] != "皖桐" {
		t.Fatalf("vision SelfNames = %v, want [皖桐]", req.SelfNames)
	}
	if res.TasksCreated != 1 {
		t.Fatalf("TasksCreated = %d, want 1", res.TasksCreated)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].SourceSeq != 2 || tasks[0].SourceTime != base+10 {
		t.Fatalf("vision task = %+v", tasks)
	}
}

// Scenario 11: batch boundary (line 24 request + line 25 self-claim) stays
// connected via the 2-line [前文] overlap without duplicate tasks.
func TestV16BatchOverlapBoundary(t *testing.T) {
	now, base := v16Clock()
	msgs := make([]wechat.Message, 0, 25)
	for i := 1; i <= 23; i++ {
		msgs = append(msgs, wechat.Message{
			Seq: int64(i), Time: base + int64(i), Type: 1,
			Sender: "wxid_zhao", SenderName: "赵工", Content: fmt.Sprintf("进度同步第%d条", i),
		})
	}
	msgs = append(msgs,
		wechat.Message{Seq: 24, Time: base + 24, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
			Content: "@田工 明天前提交出口测试报告", AtOthers: "田工", HasOtherMention: true},
		wechat.Message{Seq: 25, Time: base + 25, Type: 1, IsSelf: true, Content: "出口我来测"},
	)
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		if strings.Contains(req.Digest, "[前文]") {
			return []llm.TaskSuggestion{
				{Title: "出口测试", Ownership: "self", Anchor: 3, Support: []int{2}},
				{Title: "出口测试", Ownership: "self", Anchor: 2, Support: []int{3}},
			}, nil
		}
		return []llm.TaskSuggestion{{Title: "出口测试", Ownership: "self", Anchor: 24}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 1 {
		t.Fatalf("TasksCreated = %d, want 1", res.TasksCreated)
	}
	tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].SourceSeq != 25 || tasks[0].SourceTime != base+25 {
		t.Fatalf("tasks = %+v", tasks)
	}
	fe.mu.Lock()
	calls := append([]llm.ExtractRequest(nil), fe.calls...)
	fe.mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("LLM calls = %d, want 2", len(calls))
	}
	second := calls[1].Digest
	if !strings.Contains(second, "[前文]") || !strings.Contains(second, "@田工") || !strings.Contains(second, "出口我来测") {
		t.Fatalf("second batch lost overlap context:\n%s", second)
	}
	if !strings.Contains(second, "#2 [前文]") || !strings.Contains(second, "#3 ") {
		t.Fatalf("second batch line numbering wrong:\n%s", second)
	}
}

// Scenario 12: mention_only_sessions exact match skips LLM when no self signal
// and no open tasks, still allows verified updates when open personal tasks
// exist, and normal processing resumes when a self signal is present.
func TestV16MentionOnlySessions(t *testing.T) {
	now, base := v16Clock()
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MentionOnlySessions = []string{v16GroupTalker}

	// (a) no self signal, no open tasks -> 0 LLM calls, watermark advances.
	msgs := []wechat.Message{{Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工", Content: "明天下午三点前提交报价单"}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交报价单", Ownership: "self", Anchor: 1}}, nil
	}}
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if fe.callCount() != 0 || res.LLMCalls != 0 || res.TasksCreated != 0 {
		t.Fatalf("mention-only no-signal: calls=%d res=%+v", fe.callCount(), res)
	}
	wm, _ := st.GetWatermark(context.Background(), "acct1", v16GroupTalker)
	if wm == nil || wm.LastSeq != 1 || wm.LastTS != base {
		t.Fatalf("watermark = %+v, want seq 1 ts %d", wm, base)
	}

	// (a2) substring entry must NOT match exact talker.
	cfgSub := config.Default()
	cfgSub.LookbackHours = 3
	cfgSub.MentionOnlySessions = []string{"53620460222"}
	extSub := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{}, nil
	}}
	resSub, _, feSub := v16RunGroup(t, msgs, extSub, cfgSub, now, base)
	if feSub.callCount() != 1 || resSub.LLMCalls != 1 {
		t.Fatalf("substring mention_only entry matched talker: calls=%d res=%+v", feSub.callCount(), resSub)
	}

	// (b) open personal task exists -> updates-only LLM call, tasks rejected.
	backend := newFakeBackend([]wechat.Session{v16GroupSession(base + 1)}, map[string][]wechat.Message{
		v16GroupTalker: {{Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工", Content: "出口测试改到周五下午三点"}},
	})
	updExt := &updateExtractor{}
	orch, st2 := newTestOrchestrator(t, backend, updExt, cfg, now, nil)
	ctx := context.Background()
	openTask, err := st2.CreateTask(ctx, store.Task{
		Title: "已有出口测试", Detail: "旧", Status: "todo", Priority: "normal",
		SourceType: "wechat", SourceAccount: "acct1", SourceTalker: v16GroupTalker, SourceTalkerName: "示例项目群",
	})
	if err != nil {
		t.Fatal(err)
	}
	updExt.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{
			Tasks:   []llm.TaskSuggestion{{Title: "不应创建", Ownership: "self", Anchor: 1}},
			Updates: []llm.TaskUpdate{{TaskID: openTask.ID, AppendDetail: "改到周五下午三点", Anchor: 1}},
		}, nil
	}
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync updates-only: %v", err)
	}
	if res2.LLMCalls != 1 || res2.TasksCreated != 0 {
		t.Fatalf("updates-only result = %+v", res2)
	}
	calls := updExt.snapshot()
	if len(calls) != 1 || !calls[0].UpdatesOnly {
		t.Fatalf("updates-only request = %+v", calls)
	}
	got, _ := st2.GetTask(ctx, openTask.ID)
	if !strings.Contains(got.Detail, "改到周五下午三点") {
		t.Fatalf("updates-only update not applied: %q", got.Detail)
	}
	if tasks, _, _ := st2.ListTasks(ctx, store.TaskFilter{}); len(tasks) != 1 {
		t.Fatalf("tasks = %+v, want only the seeded task", tasks)
	}

	// (c) self signal present -> normal extraction allowed.
	cfgSelf := config.Default()
	cfgSelf.LookbackHours = 3
	cfgSelf.MentionOnlySessions = []string{v16GroupTalker}
	msgsSelf := []wechat.Message{{Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工", Content: "请你明天提交报告", AtSelf: true}}
	extSelf := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交报告", Ownership: "self", Anchor: 1}}, nil
	}}
	resSelf, _, feSelf := v16RunGroup(t, msgsSelf, extSelf, cfgSelf, now, base)
	if feSelf.callCount() != 1 || resSelf.TasksCreated != 1 {
		t.Fatalf("mention-only self signal: calls=%d res=%+v", feSelf.callCount(), resSelf)
	}
	feSelf.mu.Lock()
	updatesOnly := feSelf.calls[0].UpdatesOnly
	feSelf.mu.Unlock()
	if updatesOnly {
		t.Fatal("self signal should not force updates-only mode")
	}
}

// Scenario 13: orchestrator watermark advances lexicographically on (Time, Seq).
func TestV16WatermarkLexicographicOrchestrator(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{
		{Seq: 900, Time: base, Type: 1, Content: "明天提交项目报告"},
		{Seq: 7, Time: base + 100, Type: 1, Content: "周五前提交论文初稿"},
	}
	backend := newFakeBackend([]wechat.Session{{Username: "talkerLex", DisplayName: "词法会话", LastTimestamp: base + 100}}, map[string][]wechat.Message{"talkerLex": msgs})
	ext := &fakeExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, nil)
	ctx := context.Background()
	if _, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync 1: %v", err)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", "talkerLex")
	if wm == nil || wm.LastSeq != 7 || wm.LastTS != base+100 {
		t.Fatalf("watermark after first sync = %+v, want seq 7 ts %d", wm, base+100)
	}
	backend.addMessage("talkerLex", wechat.Message{Seq: 8, Time: base + 100, Type: 1, Content: "补充：周五前提交论文初稿最终版"})
	backend.updateSession("talkerLex", base+100)
	if _, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync 2: %v", err)
	}
	wm, _ = st.GetWatermark(ctx, "acct1", "talkerLex")
	if wm == nil || wm.LastSeq != 8 || wm.LastTS != base+100 {
		t.Fatalf("watermark after second sync = %+v, want seq 8 ts %d", wm, base+100)
	}
}

// Weak authored text @所有人 must never override a metadata others-mention.
func TestV16WeakAtAllTextDoesNotOverrideOthersMention(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{{
		Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工",
		Content: "@所有人 @田工 明天前提交报告", HasOtherMention: true, AtOthers: "田工",
		AtAll: true, AtAllText: true,
	}}
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交报告", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	res, st, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if res.TasksCreated != 0 {
		t.Fatalf("TasksCreated = %d, want 0", res.TasksCreated)
	}
	if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	if !strings.Contains(digest, "[仅@他人: 田工]") || strings.Contains(digest, "[@所有人]") {
		t.Fatalf("digest tag precedence wrong for weak text @all:\n%s", digest)
	}
}

// P1-1: context_only acks are retained chronologically when actionable messages
// exist, and dropped with zero LLM calls when a session has none.
func TestV16ContextOnlyRetentionAndZeroActionableDrop(t *testing.T) {
	now, base := v16Clock()
	msgs := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, Sender: "wxid_zhao", SenderName: "赵工", Content: "明天下午三点前提交报告"},
		{Seq: 2, Time: base + 1, Type: 1, IsSelf: true, Content: "收到"},
		{Seq: 3, Time: base + 2, Type: 1, Sender: "wxid_tian", SenderName: "田工", Content: "好的"},
		{Seq: 4, Time: base + 3, Type: 1, Sender: "wxid_zhao", SenderName: "赵工", Content: "谢谢"},
	}
	cfg := config.Default()
	cfg.LookbackHours = 3
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{}, nil
	}}
	res, _, fe := v16RunGroup(t, msgs, ext, cfg, now, base)
	if fe.callCount() != 1 || res.WatermarksAdvanced != 1 {
		t.Fatalf("calls=%d res=%+v", fe.callCount(), res)
	}
	fe.mu.Lock()
	digest := fe.calls[0].Digest
	fe.mu.Unlock()
	for _, want := range []string{"#1 ", "#2 ", "#3 ", "[我]: 收到", "[对方: 田工]: 好的"} {
		if !strings.Contains(digest, want) {
			t.Errorf("digest missing %q:\n%s", want, digest)
		}
	}
	if strings.Count(digest, "[短回复]") != 2 {
		t.Errorf("context_only marker count = %d, want 2:\n%s", strings.Count(digest, "[短回复]"), digest)
	}
	if strings.Contains(digest, "#4 ") || strings.Contains(digest, "谢谢") {
		t.Fatalf("noise leaked into digest:\n%s", digest)
	}

	// Only context_only + noise -> zero LLM calls and watermark advances.
	noiseOnly := []wechat.Message{
		{Seq: 1, Time: base, Type: 1, IsSelf: true, Content: "收到"},
		{Seq: 2, Time: base + 1, Type: 1, Sender: "wxid_tian", SenderName: "田工", Content: "好的"},
		{Seq: 3, Time: base + 2, Type: 1, Sender: "wxid_zhao", SenderName: "赵工", Content: "谢谢"},
	}
	ext2 := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		t.Fatal("LLM must not be called for context_only-only session")
		return nil, nil
	}}
	res2, st2, fe2 := v16RunGroup(t, noiseOnly, ext2, cfg, now, base)
	if fe2.callCount() != 0 || res2.LLMCalls != 0 || res2.TasksCreated != 0 {
		t.Fatalf("context_only-only: calls=%d res=%+v", fe2.callCount(), res2)
	}
	wm, _ := st2.GetWatermark(context.Background(), "acct1", v16GroupTalker)
	if wm == nil || wm.LastSeq != 3 || wm.LastTS != base+2 {
		t.Fatalf("watermark = %+v, want seq 3 ts %d", wm, base+2)
	}
}
