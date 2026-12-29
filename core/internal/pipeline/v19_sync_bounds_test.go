package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

type v19Clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *v19Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *v19Clock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

type v19FuncExtractor struct {
	mu    sync.Mutex
	calls int
	fn    func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error)
}

func (e *v19FuncExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	e.mu.Lock()
	e.calls++
	fn := e.fn
	e.mu.Unlock()
	return fn(ctx, req)
}

func (e *v19FuncExtractor) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

type v19UpdateExtractor struct {
	fn func(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error)
}

func (e *v19UpdateExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	resp, err := e.ExtractTasksWithUpdates(ctx, req)
	return resp.Tasks, err
}

func (e *v19UpdateExtractor) ExtractTasksWithUpdates(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
	return e.fn(ctx, req)
}

type v19Sink struct {
	mu        sync.Mutex
	completed []map[string]any
}

func (s *v19Sink) Publish(event string, data any) {
	if event != "sync.completed" {
		return
	}
	m, ok := data.(map[string]any)
	if !ok {
		return
	}
	cp := make(map[string]any, len(m))
	for k, v := range m {
		cp[k] = v
	}
	s.mu.Lock()
	s.completed = append(s.completed, cp)
	s.mu.Unlock()
}

func (s *v19Sink) lastCompleted() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.completed) == 0 {
		return nil
	}
	return s.completed[len(s.completed)-1]
}

func newV19Store(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newV19Orchestrator(t *testing.T, st *store.Store, backend WeChatBackend, ext TaskExtractor, cfg config.Config, now func() time.Time, sink EventSink, runTimeout, sessionTimeout time.Duration) *Orchestrator {
	t.Helper()
	orch, err := NewOrchestrator(OrchestratorOptions{
		Store:          st,
		WeChat:         backend,
		Config:         ConfigFunc(func() config.Config { return cfg }),
		Secrets:        secrets.NewMemoryStore(),
		Events:         sink,
		Now:            now,
		RunTimeout:     runTimeout,
		SessionTimeout: sessionTimeout,
		NewExtractor: func(ctx context.Context, c config.Config, key string) (TaskExtractor, error) {
			return ext, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = orch.Close() })
	return orch
}

func TestV19StoreWriteTimeoutsClassifiedAsTimeoutNotStore(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	cfg := config.Default()
	cfg.LookbackHours = 3

	t.Run("create_task_session_timeout", func(t *testing.T) {
		backend := newFakeBackend(
			[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
			map[string][]wechat.Message{"talkerA": {{Seq: 1, Time: base, Content: "请明天提交超时创建任务"}}},
		)
		ext := &v19UpdateExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
			<-ctx.Done()
			return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{Title: "提交超时创建任务", Ownership: "self", Anchor: 1}}}, nil
		}}
		st := newV19Store(t)
		orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, &v19Sink{}, 2*time.Second, 30*time.Millisecond)
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 1 || res.TasksCreated != 0 {
			t.Fatalf("result = %+v", res)
		}
		state, _ := st.GetSessionSyncState(context.Background(), "acct1", "talkerA")
		if state == nil || state.LastStatus != store.SessionStatusFailed || state.LastErrorCode != store.SessionErrTimeout {
			t.Fatalf("create timeout state = %+v, want timeout (not store_error)", state)
		}
		if state.LastErrorCode == store.SessionErrStore {
			t.Fatalf("create timeout classified as store_error")
		}
		if tasks, _, _ := st.ListTasks(context.Background(), store.TaskFilter{}); len(tasks) != 0 {
			t.Fatalf("tasks = %+v, want none", tasks)
		}
	})

	t.Run("update_task_session_timeout", func(t *testing.T) {
		backend := newFakeBackend(
			[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
			map[string][]wechat.Message{"talkerA": {{Seq: 1, Time: base, Content: "请明天提交超时更新任务报告"}}},
		)
		st := newV19Store(t)
		ctx := context.Background()
		seeded, err := st.CreateTask(ctx, store.Task{
			Title: "已有任务", Detail: "旧内容", Status: "todo", Priority: "normal",
			SourceType: "wechat", SourceAccount: "acct1", SourceTalker: "talkerA", SourceTalkerName: "A联系人",
		})
		if err != nil {
			t.Fatal(err)
		}
		ext := &v19UpdateExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
			<-ctx.Done()
			return llm.ExtractResponse{Updates: []llm.TaskUpdate{{TaskID: seeded.ID, AppendDetail: "补充更新内容", Anchor: 1}}}, nil
		}}
		orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, &v19Sink{}, 2*time.Second, 30*time.Millisecond)
		res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("RunSync: %v", err)
		}
		if res.SessionsFailed != 1 {
			t.Fatalf("result = %+v", res)
		}
		state, _ := st.GetSessionSyncState(ctx, "acct1", "talkerA")
		if state == nil || state.LastStatus != store.SessionStatusFailed || state.LastErrorCode != store.SessionErrTimeout {
			t.Fatalf("update timeout state = %+v, want timeout (not store_error)", state)
		}
		if state.LastErrorCode == store.SessionErrStore {
			t.Fatalf("update timeout classified as store_error")
		}
		got, err := st.GetTask(ctx, seeded.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Detail != "旧内容" {
			t.Fatalf("task detail changed on timed-out update: %q", got.Detail)
		}
	})

	t.Run("create_task_run_timeout_cancelled", func(t *testing.T) {
		backend := newFakeBackend(
			[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
			map[string][]wechat.Message{"talkerA": {{Seq: 1, Time: base, Content: "请明天提交取消分类任务"}}},
		)
		ext := &v19UpdateExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) (llm.ExtractResponse, error) {
			<-ctx.Done()
			return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{Title: "提交取消分类任务", Ownership: "self", Anchor: 1}}}, nil
		}}
		st := newV19Store(t)
		orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, &v19Sink{}, 30*time.Millisecond, 2*time.Second)
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("RunSync err = %v, want DeadlineExceeded", err)
		}
		if res == nil || res.TasksCreated != 0 {
			t.Fatalf("res = %+v", res)
		}
		state, _ := st.GetSessionSyncState(context.Background(), "acct1", "talkerA")
		if state != nil && state.LastErrorCode == store.SessionErrStore {
			t.Fatalf("run-timeout store write classified as store_error: %+v", state)
		}
	})
}

func TestV19EffectiveTimeoutDefaults(t *testing.T) {
	o := &Orchestrator{}
	if got := o.effectiveRunTimeout(); got != 10*time.Minute {
		t.Fatalf("default run timeout = %v, want 10m", got)
	}
	cases := []struct {
		secs int
		want time.Duration
	}{
		{-10, 4 * time.Minute},
		{0, 4 * time.Minute},
		{1, 4 * time.Minute},
		{90, 4 * time.Minute},
		{120, 5 * time.Minute},
		{149, 5*time.Minute + 58*time.Second},
		{150, 6 * time.Minute},
		{300, 6 * time.Minute},
		{600, 6 * time.Minute},
	}
	for _, tc := range cases {
		cfg := config.Default()
		cfg.LLMTimeoutSec = tc.secs
		if got := o.effectiveSessionTimeout(cfg); got != tc.want {
			t.Errorf("LLMTimeoutSec=%d session timeout = %v, want %v", tc.secs, got, tc.want)
		}
	}
	o2 := &Orchestrator{runTimeout: 80 * time.Millisecond, sessionTimeout: 50 * time.Millisecond}
	if o2.effectiveRunTimeout() != 80*time.Millisecond || o2.effectiveSessionTimeout(config.Default()) != 50*time.Millisecond {
		t.Fatalf("explicit timeouts not honored")
	}
}

func TestV19SessionTimeoutRecordsBackoffAndSiblingSucceeds(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now0 := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now0.Add(-10 * time.Minute).Unix()
	clock := &v19Clock{t: now0}
	backend := newFakeBackend(
		[]wechat.Session{
			{Username: "slow_session", DisplayName: "慢会话", LastTimestamp: base},
			{Username: "fast_session", DisplayName: "快会话", LastTimestamp: base},
		},
		map[string][]wechat.Message{
			"slow_session": {{Seq: 1, Time: base, Content: "请明天提交慢任务报告"}},
			"fast_session": {{Seq: 1, Time: base, Content: "请明天提交快任务报告"}},
		},
	)
	ext := &v19FuncExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		if strings.Contains(req.Digest, "慢任务") {
			<-ctx.Done()
			// Advance the clock to the real completion time so a backoff anchored
			// at run start would already be expired.
			clock.Set(now0.Add(10 * time.Minute))
			return nil, ctx.Err()
		}
		return []llm.TaskSuggestion{{Title: "提交快任务", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	st := newV19Store(t)
	sink := &v19Sink{}
	orch := newV19Orchestrator(t, st, backend, ext, cfg, clock.Now, sink, 2*time.Second, 60*time.Millisecond)

	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental"})
	if err != nil {
		t.Fatalf("RunSync: %v (res=%+v)", err, res)
	}
	if res.SessionsScanned != 2 || res.SessionsFailed != 1 || res.TasksCreated != 1 || res.WatermarksAdvanced != 1 {
		t.Fatalf("result = %+v", res)
	}
	if ok, runID := orch.Running(); ok || runID != "" {
		t.Fatalf("orchestrator still running: %v %q", ok, runID)
	}
	ctx := context.Background()
	slow, err := st.GetSessionSyncState(ctx, "acct1", "slow_session")
	if err != nil || slow == nil {
		t.Fatalf("slow state = %+v err=%v", slow, err)
	}
	if slow.LastStatus != store.SessionStatusFailed || slow.LastErrorCode != store.SessionErrTimeout || slow.ConsecutiveFailures != 1 {
		t.Fatalf("slow state = %+v", slow)
	}
	if slow.NextRetryAt <= clock.Now().Unix() {
		t.Fatalf("retry backoff already expired: next_retry_at=%d fail_time=%d", slow.NextRetryAt, clock.Now().Unix())
	}
	if slow.NextRetryAt < clock.Now().Unix()+120 {
		t.Fatalf("retry backoff anchored at run start, not failure time: next=%d now=%d", slow.NextRetryAt, clock.Now().Unix())
	}
	if slow.PendingFloorTS != now0.Add(-3*time.Hour).Unix() {
		t.Fatalf("slow pending floor = %d, want %d", slow.PendingFloorTS, now0.Add(-3*time.Hour).Unix())
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "slow_session"); wm != nil {
		t.Fatalf("timed-out session advanced watermark: %+v", wm)
	}
	fast, err := st.GetSessionSyncState(ctx, "acct1", "fast_session")
	if err != nil || fast == nil || fast.LastStatus != store.SessionStatusOK || fast.PendingFloorTS != 0 {
		t.Fatalf("fast state = %+v err=%v", fast, err)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "fast_session"); wm == nil || wm.LastSeq != 1 || wm.LastTS != base {
		t.Fatalf("fast watermark = %+v", wm)
	}
}

func TestV19RunTimeoutPersistsFailedRunAndPreservesFirstSyncFloor(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	msgTime := now.Add(-1 * time.Hour).Unix()
	floor := now.Add(-3 * time.Hour).Unix()
	backend := newFakeBackend(
		[]wechat.Session{{Username: "first_sync", DisplayName: "首同步", LastTimestamp: msgTime}},
		map[string][]wechat.Message{"first_sync": {{Seq: 1, Time: msgTime, Content: "请明天提交首同步项目报告"}}},
	)
	var blockMu sync.Mutex
	block := true
	ext := &v19FuncExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		blockMu.Lock()
		shouldBlock := block
		blockMu.Unlock()
		if shouldBlock {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []llm.TaskSuggestion{{Title: "提交首同步任务", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	st := newV19Store(t)
	sink := &v19Sink{}
	orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, sink, 80*time.Millisecond, 2*time.Second)

	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunSync err = %v, want context.DeadlineExceeded", err)
	}
	if res == nil || res.Status != "failed" {
		t.Fatalf("res = %+v", res)
	}
	if ok, runID := orch.Running(); ok || runID != "" {
		t.Fatalf("Running = %v %q, want false/empty", ok, runID)
	}
	ctx := context.Background()
	run, err := st.GetSyncRun(ctx, res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" || run.Error != "sync timed out" {
		t.Fatalf("persisted run = %+v", run)
	}
	if ev := sink.lastCompleted(); ev == nil || ev["status"] != "failed" || ev["run_id"] != res.RunID || ev["error"] != "sync timed out" {
		t.Fatalf("sync.completed = %+v", ev)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "first_sync"); wm != nil {
		t.Fatalf("timed-out run advanced watermark: %+v", wm)
	}
	state, err := st.GetSessionSyncState(ctx, "acct1", "first_sync")
	if err != nil || state == nil {
		t.Fatalf("state = %+v err=%v", state, err)
	}
	if state.PendingFloorTS != floor {
		t.Fatalf("pending floor = %d, want %d", state.PendingFloorTS, floor)
	}
	if state.ConsecutiveFailures != 0 || state.LastStatus == store.SessionStatusFailed {
		t.Fatalf("global run timeout must not record a session failure: %+v", state)
	}

	// A later run after the lookback window moved far forward must still recover
	// the older first-sync message via the preserved pending floor.
	blockMu.Lock()
	block = false
	blockMu.Unlock()
	ext2 := &v19FuncExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交首同步任务", Ownership: "self", Anchor: 1}}, nil
	}}
	later := now.Add(8 * time.Hour)
	orch2 := newV19Orchestrator(t, st, backend, ext2, cfg, func() time.Time { return later }, &v19Sink{}, 2*time.Second, 2*time.Second)
	res2, err := orch2.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: later})
	if err != nil {
		t.Fatalf("recovery RunSync: %v", err)
	}
	if res2.SessionsScanned != 1 || res2.TasksCreated != 1 || res2.SessionsFailed != 0 {
		t.Fatalf("recovery result = %+v", res2)
	}
	tasks, _, _ := st.ListTasks(ctx, store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].Title != "提交首同步任务" {
		t.Fatalf("recovered tasks = %+v", tasks)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "first_sync"); wm == nil || wm.LastSeq != 1 || wm.LastTS != msgTime {
		t.Fatalf("recovery watermark = %+v", wm)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", "first_sync")
	if state == nil || state.PendingFloorTS != 0 || state.LastStatus != store.SessionStatusOK {
		t.Fatalf("recovery state = %+v", state)
	}
}

func TestV19ShutdownCancelsActiveRunPersistsFailedRun(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	floor := now.Add(-3 * time.Hour).Unix()
	backend := newFakeBackend(
		[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
		map[string][]wechat.Message{"talkerA": {{Seq: 1, Time: base, Content: "请明天提交关闭测试报告"}}},
	)
	entered := make(chan struct{})
	ext := &v19FuncExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	st := newV19Store(t)
	sink := &v19Sink{}
	orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, sink, 2*time.Second, 2*time.Second)

	type outcome struct {
		res *SyncResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
		done <- outcome{res: res, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("extractor not reached")
	}
	shCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := orch.Shutdown(shCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	var out outcome
	select {
	case out = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunSync did not return after Shutdown")
	}
	if !errors.Is(out.err, context.Canceled) {
		t.Fatalf("RunSync err = %v, want context.Canceled", out.err)
	}
	if out.res == nil || out.res.Status != "failed" {
		t.Fatalf("res = %+v", out.res)
	}
	if ok, runID := orch.Running(); ok || runID != "" {
		t.Fatalf("Running = %v %q after Shutdown", ok, runID)
	}
	ctx := context.Background()
	run, err := st.GetSyncRun(ctx, out.res.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "failed" || run.Error != "sync canceled" {
		t.Fatalf("persisted run = %+v", run)
	}
	if ev := sink.lastCompleted(); ev == nil || ev["status"] != "failed" || ev["run_id"] != out.res.RunID || ev["error"] != "sync canceled" {
		t.Fatalf("sync.completed = %+v", ev)
	}
	state, _ := st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state == nil || state.PendingFloorTS != floor {
		t.Fatalf("shutdown lost pending floor: %+v, want %d", state, floor)
	}
}

func v19PoisonPDF() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>\nendobj\n")
	payload := []byte("(LEAKPOISON) Tj")
	fmt.Fprintf(&b, "4 0 obj\n<< /Filter /FlateDecode /Length %d >>\nstream\n", len(payload))
	b.Write(payload)
	b.WriteString("\nendstream\nendobj\n")
	b.WriteString("trailer\n<< /Root 1 0 R >>\n")
	return b.Bytes()
}

func v19SlowAttachmentPDF() []byte {
	payload := []byte("BT " + strings.Repeat("(", 7_500_000))
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>\nendobj\n")
	fmt.Fprintf(&b, "4 0 obj\n<< /Length %d >>\nstream\n", len(payload))
	b.Write(payload)
	b.WriteString("\nendstream\nendobj\n")
	b.WriteString("trailer\n<< /Root 1 0 R >>\n")
	return b.Bytes()
}

func v19WriteAttachment(t *testing.T, accountDir string, ts int64, name string, data []byte) {
	t.Helper()
	month := time.Unix(ts, 0).Format("2006-01")
	path := filepath.Join(accountDir, "msg", "file", month, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestV19PoisonPDFAttachmentDegradesAndAdvancesWatermark(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	accountDir := t.TempDir()
	pdfData := v19PoisonPDF()
	v19WriteAttachment(t, accountDir, base, "poison.pdf", pdfData)
	msg := wechat.Message{
		Seq: 1, Time: base, Type: 49, AppMsgType: 6,
		Content:    "[文件] poison.pdf",
		Attachment: &wechat.MessageAttachment{FileName: "poison.pdf", FileExt: "pdf", FileSize: int64(len(pdfData))},
	}
	backend := attachmentBackend(accountDir,
		[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
		map[string][]wechat.Message{"talkerA": {msg}},
	)
	var digestMu sync.Mutex
	gotDigest := ""
	ext := &v19FuncExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		digestMu.Lock()
		gotDigest = req.Digest
		digestMu.Unlock()
		return []llm.TaskSuggestion{{Title: "提交报告", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	st := newV19Store(t)
	orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, &v19Sink{}, 2*time.Second, 2*time.Second)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 0 || res.WatermarksAdvanced != 1 {
		t.Fatalf("poison attachment failed the session: %+v", res)
	}
	if ext.callCount() != 1 {
		t.Fatalf("extractor calls = %d, want 1", ext.callCount())
	}
	digestMu.Lock()
	digest := gotDigest
	digestMu.Unlock()
	if !strings.Contains(digest, "[文件] poison.pdf") {
		t.Fatalf("poison attachment lost original file line: %q", digest)
	}
	if strings.Contains(digest, "附件正文摘要") || strings.Contains(digest, "LEAKPOISON") {
		t.Fatalf("poison attachment leaked extracted text: %q", digest)
	}
	if wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerA"); wm == nil || wm.LastSeq != 1 {
		t.Fatalf("watermark not advanced: %+v", wm)
	}
}

func TestV19AttachmentSessionTimeoutAbortsBeforeLLM(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	accountDir := t.TempDir()
	pdfData := v19SlowAttachmentPDF()
	v19WriteAttachment(t, accountDir, base, "slow.pdf", pdfData)
	msg := wechat.Message{
		Seq: 1, Time: base, Type: 49, AppMsgType: 6,
		Content:    "[文件] slow.pdf",
		Attachment: &wechat.MessageAttachment{FileName: "slow.pdf", FileExt: "pdf", FileSize: int64(len(pdfData))},
	}
	backend := attachmentBackend(accountDir,
		[]wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base}},
		map[string][]wechat.Message{"talkerA": {msg}},
	)
	ext := &v19FuncExtractor{fn: func(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "不应创建", Ownership: "self", Anchor: 1}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	st := newV19Store(t)
	orch := newV19Orchestrator(t, st, backend, ext, cfg, func() time.Time { return now }, &v19Sink{}, 2*time.Second, time.Millisecond)
	res, err := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.SessionsFailed != 1 || res.TasksCreated != 0 {
		t.Fatalf("session timeout result = %+v", res)
	}
	if ext.callCount() != 0 {
		t.Fatalf("LLM called after attachment session timeout: calls=%d", ext.callCount())
	}
	if wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerA"); wm != nil {
		t.Fatalf("timed-out attachment advanced watermark: %+v", wm)
	}
	state, err := st.GetSessionSyncState(context.Background(), "acct1", "talkerA")
	if err != nil || state == nil {
		t.Fatalf("state = %+v err=%v", state, err)
	}
	if state.LastStatus != store.SessionStatusFailed || state.LastErrorCode != store.SessionErrTimeout || state.ConsecutiveFailures != 1 {
		t.Fatalf("attachment timeout state = %+v", state)
	}
	if state.PendingFloorTS != now.Add(-3*time.Hour).Unix() {
		t.Fatalf("attachment timeout floor = %d, want %d", state.PendingFloorTS, now.Add(-3*time.Hour).Unix())
	}
}
