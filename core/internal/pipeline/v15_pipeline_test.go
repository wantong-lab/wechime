package pipeline

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func writePipelineDocx(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	xmlDoc := `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>` + text + `</w:t></w:r></w:p></w:body></w:document>`
	if _, err := w.Write([]byte(xmlDoc)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func attachmentBackend(accountDir string, sessions []wechat.Session, messages map[string][]wechat.Message) *fakeBackend {
	b := newFakeBackend(sessions, messages)
	b.accountDir = accountDir
	return b
}

func TestOrchestratorAttachmentExtractionInDigestAndBudget(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	month := time.Unix(base, 0).Format("2006-01")
	accountDir := t.TempDir()
	fileDir := filepath.Join(accountDir, "msg", "file", month)
	writePipelineDocx(t, filepath.Join(fileDir, "a.docx"), "正文A 预算42万")
	writePipelineDocx(t, filepath.Join(fileDir, "b.docx"), "正文B")
	writePipelineDocx(t, filepath.Join(fileDir, "c.docx"), "正文C key sk-live-secret12345678")
	writePipelineDocx(t, filepath.Join(fileDir, "d.docx"), "正文D 不应出现")
	writePipelineDocx(t, filepath.Join(fileDir, "e.docx"), "正文E 不应出现")
	writePipelineDocx(t, filepath.Join(fileDir, "f.docx"), "正文F 失败后仍提取")

	fileMsg := func(seq int64, ts int64, name string) wechat.Message {
		return wechat.Message{
			Seq: seq, Time: ts, Type: 49, AppMsgType: 6,
			Content:    "[文件] " + name,
			Attachment: &wechat.MessageAttachment{FileName: name, FileExt: "docx"},
		}
	}
	sessions := []wechat.Session{
		{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 5},
		{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base + 4},
	}
	var fiveFiles []wechat.Message
	for i, name := range []string{"a.docx", "b.docx", "c.docx", "d.docx", "e.docx"} {
		fiveFiles = append(fiveFiles, fileMsg(int64(i+1), base+int64(i), name))
	}
	messages := map[string][]wechat.Message{
		"talkerA": fiveFiles,
		"talkerB": {
			fileMsg(1, base, "missing.docx"),
			fileMsg(2, base+1, "f.docx"),
		},
	}
	backend := attachmentBackend(accountDir, sessions, messages)
	ext := &fakeExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	if !cfg.AttachmentExtractEnabled {
		t.Fatal("attachment_extract_enabled must default true")
	}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.WatermarksAdvanced != 2 {
		t.Fatalf("sync result = %+v", res)
	}
	ext.mu.Lock()
	calls := append([]llm.ExtractRequest(nil), ext.calls...)
	ext.mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("extractor calls = %d, want 2 (one batch per session)", len(calls))
	}
	var digestA, digestB string
	for _, call := range calls {
		if strings.Contains(call.Digest, "A联系人") {
			digestA = call.Digest
		}
		if strings.Contains(call.Digest, "B联系人") {
			digestB = call.Digest
		}
	}
	if digestA == "" || digestB == "" {
		t.Fatalf("missing digests: A=%q B=%q", digestA, digestB)
	}
	for _, want := range []string{
		"[文件] a.docx",
		"[附件正文摘要（a.docx）：正文A 预算42万]",
		"[附件正文摘要（b.docx）：正文B]",
	} {
		if !strings.Contains(digestA, want) {
			t.Errorf("digest A missing %q:\n%s", want, digestA)
		}
	}
	if strings.Contains(digestA, "正文D") || strings.Contains(digestA, "正文E") ||
		strings.Contains(digestA, "附件正文摘要（d.docx）") || strings.Contains(digestA, "附件正文摘要（e.docx）") {
		t.Errorf("digest A ignored attachment budget:\n%s", digestA)
	}
	if strings.Contains(digestA, "sk-live-secret12345678") {
		t.Errorf("digest A leaked raw secret:\n%s", digestA)
	}
	if !strings.Contains(digestA, "[附件正文摘要（c.docx）：正文C key sk-[REDACTED]]") {
		t.Errorf("digest A scrubbed attachment snippet wrong:\n%s", digestA)
	}
	if !strings.Contains(digestB, "[文件] missing.docx") {
		t.Errorf("digest B lost original file line:\n%s", digestB)
	}
	if strings.Contains(digestB, "附件正文摘要（missing.docx）") {
		t.Errorf("digest B should not contain failed attachment summary:\n%s", digestB)
	}
	if !strings.Contains(digestB, "[附件正文摘要（f.docx）：正文F 失败后仍提取]") {
		t.Errorf("digest B missing successful extraction after failure:\n%s", digestB)
	}
	wmA, _ := st.GetWatermark(context.Background(), "acct1", "talkerA")
	wmB, _ := st.GetWatermark(context.Background(), "acct1", "talkerB")
	if wmA == nil || wmB == nil {
		t.Fatalf("watermarks not advanced: A=%+v B=%+v", wmA, wmB)
	}
}

func TestOrchestratorAttachmentExtractionDisabled(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	month := time.Unix(base, 0).Format("2006-01")
	accountDir := t.TempDir()
	writePipelineDocx(t, filepath.Join(accountDir, "msg", "file", month, "a.docx"), "正文A")
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	msg := wechat.Message{
		Seq: 1, Time: base, Type: 49, AppMsgType: 6,
		Content:    "[文件] a.docx",
		Attachment: &wechat.MessageAttachment{FileName: "a.docx", FileExt: "docx"},
	}
	backend := attachmentBackend(accountDir, sessions, map[string][]wechat.Message{"talkerA": {msg}})
	ext := &fakeExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.AttachmentExtractEnabled = false
	orch, _ := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	if _, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if len(ext.calls) != 1 {
		t.Fatalf("extractor calls = %d", len(ext.calls))
	}
	if strings.Contains(ext.calls[0].Digest, "附件正文摘要") {
		t.Fatalf("disabled attachment extraction still appended snippet: %s", ext.calls[0].Digest)
	}
	if !strings.Contains(ext.calls[0].Digest, "[文件] a.docx") {
		t.Fatalf("original file line missing: %s", ext.calls[0].Digest)
	}
}

type updateExtractor struct {
	mu    sync.Mutex
	calls []llm.ExtractRequest
	reply func(req llm.ExtractRequest) (llm.ExtractResponse, error)
}

func (e *updateExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	resp, err := e.ExtractTasksWithUpdates(ctx, req)
	return resp.Tasks, err
}

func (e *updateExtractor) ExtractTasksWithUpdates(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
	e.mu.Lock()
	e.calls = append(e.calls, req)
	reply := e.reply
	e.mu.Unlock()
	if reply != nil {
		return reply(req)
	}
	return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{}, Updates: []llm.TaskUpdate{}}, nil
}

func (e *updateExtractor) snapshot() []llm.ExtractRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]llm.ExtractRequest(nil), e.calls...)
}

func TestOrchestratorLLMUpdatesApplySafely(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Content: "项目报告要先看旧数据再测绕过，比较紧急，2026-12-26 18:00 前完成", Sender: "王工"}},
	}
	backend := newFakeBackend(sessions, messages)
	sink := &recordingSink{}
	ext := &updateExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)
	ctx := context.Background()

	seed := func(talker, title, detail string) store.Task {
		t.Helper()
		task, err := st.CreateTask(ctx, store.Task{
			Title: title, Detail: detail, Status: "todo", Priority: "normal",
			SourceType: "wechat", SourceAccount: "acct1", SourceTalker: talker,
			SourceTalkerName: "A联系人",
		})
		if err != nil {
			t.Fatalf("seed task %s: %v", title, err)
		}
		return task
	}
	var ids []string
	for i := 0; i < 9; i++ {
		task := seed("talkerA", "同会话任务"+string(rune('1'+i)), "初始详情")
		ids = append(ids, task.ID)
	}
	doneTask := seed("talkerA", "已完成任务", "旧")
	if _, err := st.UpdateTaskWith(ctx, doneTask.ID, func(task *store.Task) error {
		task.Status = "done"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	crossTask := seed("talkerB", "其他会话任务", "旧")
	sameDetail := seed("talkerA", "重复详情任务", "已有内容")
	appendTwice := seed("talkerA", "重复追加任务", "旧内容")
	invalidDeadline := seed("talkerA", "无效截止任务", "保留详情")
	secretHex := strings.Repeat("cd", 32)

	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if strings.Contains(req.Digest, "A联系人") {
			longDetail := strings.Repeat("长", 520)
			return llm.ExtractResponse{
				Tasks: []llm.TaskSuggestion{},
				Updates: []llm.TaskUpdate{
					{TaskID: ids[0], AppendDetail: "新进展：接口已联调", Deadline: "2026-12-26 18:00", Priority: "high"},
					{TaskID: "01UNKNOWNID0000000000000000", AppendDetail: "未知任务"},
					{TaskID: crossTask.ID, AppendDetail: "跨会话更新"},
					{TaskID: doneTask.ID, AppendDetail: "已完成更新"},
					{TaskID: ids[1], AppendDetail: "凭证 sk-live-secret99999999 " + secretHex + " " + longDetail, Priority: "urgent"},
					{TaskID: sameDetail.ID, AppendDetail: "已有内容"},
					{TaskID: appendTwice.ID, AppendDetail: "补充一次"},
					{TaskID: appendTwice.ID, AppendDetail: "补充一次"},
					{TaskID: invalidDeadline.ID, AppendDetail: "", Deadline: "随便写写", Priority: ""},
					{TaskID: ids[8], AppendDetail: "第九个任务也能更新"},
				},
			}, nil
		}
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{}, Updates: []llm.TaskUpdate{}}, nil
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 0 || res.WatermarksAdvanced != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	calls := ext.snapshot()
	if len(calls) != 1 {
		t.Fatalf("extractor calls = %d", len(calls))
	}
	if len(calls[0].SessionOpenTasks) != 8 {
		t.Fatalf("SessionOpenTasks len = %d, want cap 8: %+v", len(calls[0].SessionOpenTasks), calls[0].SessionOpenTasks)
	}
	talkerATodoIDs := map[string]struct{}{}
	for _, id := range ids {
		talkerATodoIDs[id] = struct{}{}
	}
	for _, ref := range calls[0].SessionOpenTasks {
		if _, ok := talkerATodoIDs[ref.ID]; !ok {
			t.Fatalf("SessionOpenTasks contains non-talker/done task: %+v", ref)
		}
		if ref.ID == crossTask.ID || ref.ID == doneTask.ID {
			t.Fatalf("SessionOpenTasks leaked cross/done task: %+v", ref)
		}
		if ref.Title == "" {
			t.Fatalf("SessionOpenTasks missing title: %+v", ref)
		}
	}

	// Valid update applied with deadline/lead-time and priority.
	updatedA1, err := st.GetTask(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if updatedA1.Status != "todo" || updatedA1.Priority != "high" ||
		!strings.Contains(updatedA1.Detail, "新进展：接口已联调") ||
		updatedA1.Deadline != "2026-12-26 18:00" || updatedA1.DeadlineDate != "2026-12-26" ||
		updatedA1.DeadlineTime != "18:00" || updatedA1.DeadlineAt <= 0 {
		t.Fatalf("updated task A1 = %+v", updatedA1)
	}

	// Scrubbed + capped detail.
	updatedA2, _ := st.GetTask(ctx, ids[1])
	if strings.Contains(updatedA2.Detail, "sk-live-secret99999999") || strings.Contains(updatedA2.Detail, secretHex) {
		t.Fatalf("task update leaked secret: %q", updatedA2.Detail)
	}
	if !strings.Contains(updatedA2.Detail, "sk-[REDACTED]") || !strings.Contains(updatedA2.Detail, "[REDACTED]") {
		t.Fatalf("task update missing scrub markers: %q", updatedA2.Detail)
	}
	detailParts := strings.SplitN(updatedA2.Detail, "\n", 2)
	if len(detailParts) != 2 || utf8.RuneCountInString(detailParts[1]) > 500 {
		t.Fatalf("appended detail not capped at 500 runes: %q", updatedA2.Detail)
	}
	if updatedA2.Priority != "high" {
		t.Fatalf("urgent priority normalized to %q, want high", updatedA2.Priority)
	}

	// Unknown, cross-session, done and invalid updates ignored.
	crossAfter, _ := st.GetTask(ctx, crossTask.ID)
	if crossAfter.Detail != "旧" {
		t.Fatalf("cross-session task modified: %+v", crossAfter)
	}
	for _, id := range []string{doneTask.ID, sameDetail.ID, invalidDeadline.ID} {
		_ = id
	}
	doneAfter, _ := st.GetTask(ctx, doneTask.ID)
	if doneAfter.Status != "done" || doneAfter.Detail != "旧" {
		t.Fatalf("done task modified: %+v", doneAfter)
	}
	sameAfter, _ := st.GetTask(ctx, sameDetail.ID)
	if sameAfter.Detail != "已有内容" {
		t.Fatalf("duplicate detail update changed task: %+v", sameAfter)
	}
	// Non-prompted task IDs (outside the exact <=8 openSnapshot shown to the
	// model) are strictly blocked, even when they belong to the same talker.
	twiceAfter, _ := st.GetTask(ctx, appendTwice.ID)
	if twiceAfter.Detail != "旧内容" {
		t.Fatalf("non-prompted task update must be blocked: %q", twiceAfter.Detail)
	}
	invalidAfter, _ := st.GetTask(ctx, invalidDeadline.ID)
	if invalidAfter.Detail != "保留详情" || invalidAfter.Deadline != "" {
		t.Fatalf("invalid deadline update changed task: %+v", invalidAfter)
	}
	ninthAfter, _ := st.GetTask(ctx, ids[8])
	if ninthAfter.Detail != "初始详情" {
		t.Fatalf("9th non-prompted task update must be blocked: %+v", ninthAfter)
	}

	// Updated SSE event emitted for applied update, not for ignored ones.
	sink.mu.Lock()
	var updatedEvents []map[string]any
	for _, data := range sink.data {
		if data["action"] == "updated" {
			updatedEvents = append(updatedEvents, data)
		}
	}
	sink.mu.Unlock()
	foundA1 := false
	for _, ev := range updatedEvents {
		if task, ok := ev["task"].(store.Task); ok && task.ID == ids[0] {
			foundA1 = true
		}
	}
	if !foundA1 {
		t.Fatalf("missing task.changed updated event for %s: %+v", ids[0], updatedEvents)
	}
	if len(updatedEvents) != 2 { // A1, A2 only (prompted snapshot IDs)
		t.Fatalf("updated events = %d, want 2", len(updatedEvents))
	}
}

func TestOrchestratorWatermarkPreSkipStrictLess(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{
		{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base},
		{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base},
	}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Content: "旧消息不应被处理"}},
		"talkerB": {
			{Seq: 5, Time: base - 1, Content: "旧消息"},
			{Seq: 6, Time: base, Content: "同秒新消息 周五提交报告"},
		},
	}
	backend := newFakeBackend(sessions, messages)
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 5, base+50); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerB", 5, base); err != nil {
		t.Fatal(err)
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 {
		t.Fatalf("sync failed: %+v", res)
	}
	backend.mu.Lock()
	queriesA := len(backend.queries["talkerA"])
	queriesB := len(backend.queries["talkerB"])
	backend.mu.Unlock()
	if queriesA != 0 {
		t.Fatalf("pre-skipped session A was queried %d times", queriesA)
	}
	if queriesB != 1 {
		t.Fatalf("same-second session B queries = %d, want 1", queriesB)
	}
	calls := ext.calls
	if len(calls) != 1 || !strings.Contains(calls[0].Digest, "B联系人") || strings.Contains(calls[0].Digest, "旧消息不应被处理") {
		t.Fatalf("LLM calls = %+v", calls)
	}
	wmB, _ := st.GetWatermark(ctx, "acct1", "talkerB")
	if wmB == nil || wmB.LastSeq != 6 || wmB.LastTS != base {
		t.Fatalf("B watermark = %+v", wmB)
	}
	wmA, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wmA == nil || wmA.LastTS != base+50 {
		t.Fatalf("A watermark changed: %+v", wmA)
	}

	// Rescan mode never takes the incremental pre-skip.
	if _, err := orch.RunSync(ctx, SyncRequest{Mode: "rescan", LookbackHours: 24, Now: now}); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	backend.mu.Lock()
	queriesAAfter := len(backend.queries["talkerA"])
	backend.mu.Unlock()
	if queriesAAfter == 0 {
		t.Fatal("rescan mode skipped session A")
	}
}

func TestOrchestratorSessionWorkersBoundConcurrency(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	var sessions []wechat.Session
	messages := map[string][]wechat.Message{}
	for i := 0; i < 6; i++ {
		talker := "talker" + string(rune('A'+i))
		sessions = append(sessions, wechat.Session{Username: talker, DisplayName: talker, LastTimestamp: base})
		messages[talker] = []wechat.Message{{Seq: 1, Time: base, Content: "明天提交项目报告"}}
	}
	var current, peak atomic.Int64
	ext := &fakeExtractor{delay: 40 * time.Millisecond}
	// Wrap ExtractTasks to observe concurrency.
	wrapped := &concurrencyExtractor{inner: ext, current: &current, peak: &peak}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.LLMBackend = "openai_compatible"
	cfg.LLMMaxConcurrency = 8
	st, err := store.Open(context.Background(), t.TempDir()+"/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sec := secrets.NewMemoryStore()
	cfgProvider := ConfigFunc(func() config.Config { return cfg })
	newOrch := func(workers int) *Orchestrator {
		t.Helper()
		o, err := NewOrchestrator(OrchestratorOptions{
			Store: st, WeChat: newFakeBackend(sessions, messages), Config: cfgProvider, Secrets: sec,
			Now: func() time.Time { return now }, SessionWorkers: workers,
			NewExtractor: func(ctx context.Context, c config.Config, key string) (TaskExtractor, error) {
				return wrapped, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = o.Close() })
		return o
	}

	orchDefault := newOrch(0)
	if _, err := orchDefault.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatalf("default workers sync: %v", err)
	}
	if peak.Load() > 3 {
		t.Fatalf("default session concurrency peak = %d, want <= 3", peak.Load())
	}
	if peak.Load() < 2 {
		t.Fatalf("default session concurrency peak = %d, expected parallel pool", peak.Load())
	}

	// Explicit SessionWorkers=1 serializes sessions.
	peak.Store(0)
	orchSerial := newOrch(1)
	if _, err := orchSerial.RunSync(context.Background(), SyncRequest{Mode: "rescan", LookbackHours: 24, Now: now}); err != nil {
		t.Fatalf("serial sync: %v", err)
	}
	if peak.Load() > 1 {
		t.Fatalf("SessionWorkers=1 concurrency peak = %d", peak.Load())
	}
}

type concurrencyExtractor struct {
	inner   TaskExtractor
	current *atomic.Int64
	peak    *atomic.Int64
}

func (c *concurrencyExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	n := c.current.Add(1)
	for {
		p := c.peak.Load()
		if n <= p || c.peak.CompareAndSwap(p, n) {
			break
		}
	}
	defer c.current.Add(-1)
	return c.inner.ExtractTasks(ctx, req)
}

func TestBuildDigestPrefersResolvedSenderName(t *testing.T) {
	digest := BuildDigest("项目群", true, []wechat.Message{
		{Time: 1700000000, Content: "明天开会", Sender: "wxid_3628eeeee", SenderName: "张三"},
		{Time: 1700000060, Content: "收到", IsSelf: true},
	})
	if !strings.Contains(digest, "[对方: 张三]: 明天开会") {
		t.Fatalf("digest did not use resolved sender name:\n%s", digest)
	}
	if strings.Contains(digest, "wxid_3628eeeee") {
		t.Fatalf("digest leaked raw wxid:\n%s", digest)
	}
	if !strings.Contains(digest, "[我]: 收到") {
		t.Fatalf("digest missing self role:\n%s", digest)
	}
}
