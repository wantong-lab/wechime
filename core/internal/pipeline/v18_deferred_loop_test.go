package pipeline

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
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

// freshCheckBackend is a WeChatBackend + FreshMessageChecker test double whose
// HasMessages mirrors the exact MessageQuery predicate set.
type freshCheckBackend struct {
	mu       sync.Mutex
	sessions []wechat.Session
	messages map[string][]wechat.Message
	hasCalls map[string][]wechat.MessageQuery
	getCalls map[string][]wechat.MessageQuery
}

func newFreshCheckBackend(sessions []wechat.Session, messages map[string][]wechat.Message) *freshCheckBackend {
	return &freshCheckBackend{
		sessions: sessions,
		messages: messages,
		hasCalls: map[string][]wechat.MessageQuery{},
		getCalls: map[string][]wechat.MessageQuery{},
	}
}

func (b *freshCheckBackend) ResolveAccount(wxid string) (*wechat.Account, error) {
	return &wechat.Account{Wxid: "acct1"}, nil
}

func (b *freshCheckBackend) DecryptAccount(ctx context.Context, wxid string, opts wechat.DecryptOptions) (*wechat.DecryptReport, error) {
	return &wechat.DecryptReport{OK: true, Account: "acct1"}, nil
}

func (b *freshCheckBackend) ListSessions(ctx context.Context, wxid string) ([]wechat.Session, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]wechat.Session(nil), b.sessions...), nil
}

func (b *freshCheckBackend) GetMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) ([]wechat.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	b.getCalls[talker] = append(b.getCalls[talker], q)
	msgs := append([]wechat.Message(nil), b.messages[talker]...)
	b.mu.Unlock()
	return filterMessagesForQuery(msgs, q), nil
}

func (b *freshCheckBackend) HasMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	b.mu.Lock()
	b.hasCalls[talker] = append(b.hasCalls[talker], q)
	msgs := append([]wechat.Message(nil), b.messages[talker]...)
	b.mu.Unlock()
	return len(filterMessagesForQuery(msgs, q)) > 0, nil
}

func (b *freshCheckBackend) hasCallsFor(talker string) []wechat.MessageQuery {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]wechat.MessageQuery(nil), b.hasCalls[talker]...)
}

func (b *freshCheckBackend) getCallsFor(talker string) []wechat.MessageQuery {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]wechat.MessageQuery(nil), b.getCalls[talker]...)
}

func filterMessagesForQuery(msgs []wechat.Message, q wechat.MessageQuery) []wechat.Message {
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
		if q.AfterSeq > 0 && m.Seq <= q.AfterSeq {
			continue
		}
		if q.StartTime > 0 && m.Time < q.StartTime {
			continue
		}
		if q.EndTime > 0 && m.Time > q.EndTime {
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
	return out
}

type v18MutableConfig struct {
	mu  sync.RWMutex
	cfg config.Config
}

func (m *v18MutableConfig) Current() config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

func (m *v18MutableConfig) Set(cfg config.Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
}

func newV18LoopOrchestrator(t *testing.T, backend WeChatBackend, extractor TaskExtractor, provider ConfigProvider, now time.Time, sink EventSink) (*Orchestrator, *store.Store) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	orch, err := NewOrchestrator(OrchestratorOptions{
		Store:   st,
		WeChat:  backend,
		Config:  provider,
		Secrets: secrets.NewMemoryStore(),
		Events:  sink,
		Now:     func() time.Time { return now },
		NewExtractor: func(ctx context.Context, c config.Config, key string) (TaskExtractor, error) {
			if extractor == nil {
				return nil, errors.New("nil extractor")
			}
			return extractor, nil
		},
	})
	if err != nil {
		t.Fatalf("new orchestrator: %v", err)
	}
	t.Cleanup(func() { _ = orch.Close() })
	return orch, st
}

func TestV18DeferredLoopStaticDrainWithFreshChecker(t *testing.T) {
	now := v18Now()
	floor := now.Add(-3 * time.Hour).Unix()
	ctx := context.Background()

	// 37 active fresh chats, 150 old (>3h) chats, 10 empty chats and 20 silent
	// watermarked chats whose session timestamp equals their watermark.
	sessions := make([]wechat.Session, 0, 217)
	messages := map[string][]wechat.Message{}
	active := make([]string, 0, 37)
	for i := 0; i < 37; i++ {
		name := fmt.Sprintf("active_%02d", i)
		ts := now.Add(-time.Duration(10+i) * time.Minute).Unix()
		sessions = append(sessions, wechat.Session{Username: name, DisplayName: "活跃会话" + name, LastTimestamp: ts})
		messages[name] = []wechat.Message{{Seq: 1, Time: ts, Content: "请处理活跃任务"}}
		active = append(active, name)
	}
	staleDeferred := make([]string, 0, 50)
	for i := 0; i < 150; i++ {
		name := fmt.Sprintf("old_%03d", i)
		ts := now.Add(-time.Duration(4+i/60) * time.Hour).Unix()
		sessions = append(sessions, wechat.Session{Username: name, DisplayName: "旧会话" + name, LastTimestamp: ts})
		messages[name] = []wechat.Message{{Seq: 1, Time: ts, Content: "旧消息"}}
		if i < 20 {
			staleDeferred = append(staleDeferred, name)
		}
	}
	for i := 0; i < 10; i++ {
		name := fmt.Sprintf("empty_%02d", i)
		sessions = append(sessions, wechat.Session{Username: name, DisplayName: "空会话" + name, LastTimestamp: now.Add(-5 * time.Minute).Unix()})
		staleDeferred = append(staleDeferred, name)
	}
	silent := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("silent_%02d", i)
		ts := now.Add(-time.Duration(20+i) * time.Minute).Unix()
		sessions = append(sessions, wechat.Session{Username: name, DisplayName: "静默会话" + name, LastTimestamp: ts})
		messages[name] = []wechat.Message{{Seq: 1, Time: ts, Content: "静默已处理消息"}}
		silent = append(silent, name)
		staleDeferred = append(staleDeferred, name)
	}

	backend := newFreshCheckBackend(sessions, messages)
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 25
	orch, st := newV18LoopOrchestrator(t, backend, &updateExtractor{}, ConfigFunc(func() config.Config { return cfg }), now, &recordingSink{})

	for _, name := range silent {
		stateMsg := messages[name][0]
		if _, err := st.AdvanceWatermark(ctx, "acct1", name, stateMsg.Seq, stateMsg.Time); err != nil {
			t.Fatal(err)
		}
	}
	staleEntries := make([]store.SessionDeferral, 0, len(staleDeferred))
	for _, name := range staleDeferred {
		staleEntries = append(staleEntries, store.SessionDeferral{Talker: name, PendingFloorTS: floor})
	}
	if err := st.MarkSessionsDeferred(ctx, "acct1", staleEntries, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Sync 1: 37 active candidates -> 25 scanned, 12 deferred; stale deferred
	// rows proven empty are cleared.
	res1, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("sync 1: %v", err)
	}
	if res1.SessionsScanned != 25 || res1.SessionsDeferred != 12 || res1.SessionsFailed != 0 || res1.LLMCalls != 25 {
		t.Fatalf("sync 1 result = %+v", res1)
	}
	cov1, err := st.GetSyncCoverage(ctx, "acct1")
	if err != nil {
		t.Fatal(err)
	}
	if cov1.DeferredSessions != 12 || cov1.FailedSessions != 0 || cov1.OldestDeferredAt != now.Unix() {
		t.Fatalf("sync 1 coverage = %+v", cov1)
	}
	for _, name := range staleDeferred {
		state, err := st.GetSessionSyncState(ctx, "acct1", name)
		if err != nil {
			t.Fatal(err)
		}
		if state == nil || state.LastStatus != store.SessionStatusOK || state.DeferredSince != 0 || state.PendingFloorTS != 0 {
			t.Fatalf("stale deferred %s not cleared: %+v", name, state)
		}
	}
	deferredActive := 0
	for _, name := range active {
		state, err := st.GetSessionSyncState(ctx, "acct1", name)
		if err != nil {
			t.Fatal(err)
		}
		if state != nil && state.LastStatus == store.SessionStatusDeferred {
			deferredActive++
			if state.PendingFloorTS != floor {
				t.Fatalf("active deferred %s floor = %d, want %d", name, state.PendingFloorTS, floor)
			}
		}
	}
	if deferredActive != 12 {
		t.Fatalf("active deferred rows = %d, want 12", deferredActive)
	}
	// Skipped empty/old/silent chats never reach GetMessages.
	for _, name := range []string{"old_000", "empty_00", "silent_00"} {
		if calls := backend.getCallsFor(name); len(calls) != 0 {
			t.Fatalf("GetMessages called for skipped chat %s: %+v", name, calls)
		}
		if calls := backend.hasCallsFor(name); len(calls) != 1 {
			t.Fatalf("HasMessages calls for %s = %d, want 1", name, len(calls))
		}
	}

	// Sync 2: the 12 previously deferred active chats are scanned and drained.
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("sync 2: %v", err)
	}
	if res2.SessionsScanned != 12 || res2.SessionsDeferred != 0 || res2.SessionsFailed != 0 {
		t.Fatalf("sync 2 result = %+v", res2)
	}
	cov2, err := st.GetSyncCoverage(ctx, "acct1")
	if err != nil {
		t.Fatal(err)
	}
	if cov2.DeferredSessions != 0 {
		t.Fatalf("sync 2 coverage = %+v", cov2)
	}
	for _, name := range active {
		state, _ := st.GetSessionSyncState(ctx, "acct1", name)
		if state == nil || state.LastStatus != store.SessionStatusOK || state.PendingFloorTS != 0 || state.DeferredSince != 0 {
			t.Fatalf("active %s state after drain = %+v", name, state)
		}
	}

	// Sync 3: nothing left to scan; no loop and no stale deferral churn.
	res3, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("sync 3: %v", err)
	}
	if res3.SessionsScanned != 0 || res3.SessionsDeferred != 0 || res3.SessionsFailed != 0 || res3.LLMCalls != 0 {
		t.Fatalf("sync 3 result = %+v", res3)
	}
	cov3, _ := st.GetSyncCoverage(ctx, "acct1")
	if cov3.DeferredSessions != 0 {
		t.Fatalf("sync 3 coverage = %+v", cov3)
	}
}

func TestV18FreshCheckerStaleSessionTimestampNoFreshRows(t *testing.T) {
	now := v18Now()
	base := now.Add(-20 * time.Minute).Unix()
	talker := "stale_metadata"
	backend := newFreshCheckBackend(
		[]wechat.Session{{Username: talker, DisplayName: "元数据超前", LastTimestamp: base + 50}},
		map[string][]wechat.Message{talker: {{Seq: 10, Time: base, Content: "已处理旧消息"}}},
	)
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newV18LoopOrchestrator(t, backend, &updateExtractor{}, ConfigFunc(func() config.Config { return cfg }), now, &recordingSink{})
	ctx := context.Background()
	if _, err := st.AdvanceWatermark(ctx, "acct1", talker, 10, base); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSessionsDeferred(ctx, "acct1", []store.SessionDeferral{{Talker: talker, PendingFloorTS: now.Add(-2 * time.Hour).Unix()}}, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	for run := 1; run <= 2; run++ {
		res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if res.SessionsScanned != 0 || res.SessionsDeferred != 0 || res.SessionsFailed != 0 || res.LLMCalls != 0 || res.WatermarksAdvanced != 0 {
			t.Fatalf("run %d result = %+v", run, res)
		}
		state, _ := st.GetSessionSyncState(ctx, "acct1", talker)
		if state == nil || state.LastStatus != store.SessionStatusOK || state.DeferredSince != 0 || state.PendingFloorTS != 0 {
			t.Fatalf("run %d state = %+v, want cleared", run, state)
		}
		cov, _ := st.GetSyncCoverage(ctx, "acct1")
		if cov.DeferredSessions != 0 {
			t.Fatalf("run %d coverage = %+v", run, cov)
		}
	}
	calls := backend.hasCallsFor(talker)
	if len(calls) < 2 {
		t.Fatalf("HasMessages calls = %+v, want at least one per run", calls)
	}
	if q := calls[0]; q.WatermarkTS != base || q.WatermarkSeq != 10 || q.StartTime != 0 {
		t.Fatalf("HasMessages watermark query = %+v", q)
	}
	if gets := backend.getCallsFor(talker); len(gets) != 0 {
		t.Fatalf("GetMessages called despite no fresh rows: %+v", gets)
	}
}

func TestV18FreshCheckerBypassesLaggingSessionMetadataPreSkip(t *testing.T) {
	now := v18Now()
	base := now.Add(-30 * time.Minute).Unix()
	wmTS := base + 30
	wmSeq := int64(5)
	freshTime := base + 60
	talker := "lagging_metadata"
	backend := newFreshCheckBackend(
		[]wechat.Session{{Username: talker, DisplayName: "滞后元数据", LastTimestamp: base + 10}},
		map[string][]wechat.Message{talker: {
			{Seq: wmSeq, Time: wmTS, Content: "水印消息"},
			{Seq: 6, Time: freshTime, Content: "请明天提交迟到更新任务"},
		}},
	)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
			Title: "迟到更新任务", Ownership: "self", Anchor: 1,
		}}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 25
	orch, st := newV18LoopOrchestrator(t, backend, ext, ConfigFunc(func() config.Config { return cfg }), now, &recordingSink{})
	ctx := context.Background()
	if _, err := st.AdvanceWatermark(ctx, "acct1", talker, wmSeq, wmTS); err != nil {
		t.Fatal(err)
	}

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.SessionsScanned != 1 || res.SessionsFailed != 0 || res.WatermarksAdvanced != 1 || res.TasksCreated != 1 {
		t.Fatalf("lagging metadata run = %+v", res)
	}
	wm, err := st.GetWatermark(ctx, "acct1", talker)
	if err != nil || wm == nil || wm.LastSeq != 6 || wm.LastTS != freshTime {
		t.Fatalf("watermark = %+v err=%v, want seq 6 ts %d", wm, err, freshTime)
	}
	tasks, _, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Title != "迟到更新任务" || tasks[0].SourceSeq != 6 || tasks[0].SourceTime != freshTime {
		t.Fatalf("tasks = %+v", tasks)
	}
	hasCalls := backend.hasCallsFor(talker)
	if len(hasCalls) != 1 || hasCalls[0].WatermarkTS != wmTS || hasCalls[0].WatermarkSeq != wmSeq {
		t.Fatalf("HasMessages calls = %+v", hasCalls)
	}
	gets := backend.getCallsFor(talker)
	if len(gets) == 0 || gets[0].WatermarkTS != wmTS || gets[0].WatermarkSeq != wmSeq {
		t.Fatalf("GetMessages calls = %+v", gets)
	}
}

func TestV18FreshCheckerLookbackExpansionNeverPermanentlySkipped(t *testing.T) {
	now := v18Now()
	msgTime := now.Add(-6 * time.Hour).Unix()
	talker := "lookback_expand"
	backend := newFreshCheckBackend(
		[]wechat.Session{{Username: talker, DisplayName: "历史会话", LastTimestamp: msgTime}},
		map[string][]wechat.Message{talker: {{Seq: 1, Time: msgTime, Content: "请明天提交六小时前任务"}}},
	)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
			Title: "六小时前任务", Ownership: "self", Anchor: 1,
		}}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 25
	provider := &v18MutableConfig{cfg: cfg}
	orch, st := newV18LoopOrchestrator(t, backend, ext, provider, now, &recordingSink{})
	ctx := context.Background()

	res1, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("3h sync: %v", err)
	}
	if res1.SessionsScanned != 0 || res1.SessionsDeferred != 0 || res1.TasksCreated != 0 || res1.LLMCalls != 0 {
		t.Fatalf("3h sync result = %+v", res1)
	}
	if state, _ := st.GetSessionSyncState(ctx, "acct1", talker); state != nil {
		t.Fatalf("3h skip wrote a session state row: %+v", state)
	}

	next := provider.Current()
	next.LookbackHours = 24
	provider.Set(next)
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("24h sync: %v", err)
	}
	if res2.SessionsScanned != 1 || res2.SessionsDeferred != 0 || res2.SessionsFailed != 0 || res2.TasksCreated != 1 || res2.LLMCalls != 1 {
		t.Fatalf("24h sync result = %+v", res2)
	}
	tasks, _, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Title != "六小时前任务" || tasks[0].SourceTalker != talker ||
		tasks[0].SourceSeq != 1 || tasks[0].SourceTime != msgTime {
		t.Fatalf("tasks = %+v", tasks)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", talker); wm == nil || wm.LastSeq != 1 || wm.LastTS != msgTime {
		t.Fatalf("watermark = %+v", wm)
	}
}

type v18BlockingExtractor struct {
	started chan struct{}
}

func (e *v18BlockingExtractor) ExtractTasks(ctx context.Context, req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
	select {
	case e.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestV18MidRunCancelPreservesSelectedDeferredState(t *testing.T) {
	now := v18Now()
	floor := now.Add(-3 * time.Hour).Unix()
	cancelA := "cancel_selected"
	cancelB := "cancel_deferred"
	backend := newFreshCheckBackend(
		[]wechat.Session{
			{Username: cancelA, DisplayName: "取消会话A", LastTimestamp: now.Add(-5 * time.Minute).Unix()},
			{Username: cancelB, DisplayName: "取消会话B", LastTimestamp: now.Add(-10 * time.Minute).Unix()},
		},
		map[string][]wechat.Message{
			cancelA: {{Seq: 1, Time: now.Add(-5 * time.Minute).Unix(), Content: "请明天提交A项目报告"}},
			cancelB: {{Seq: 2, Time: now.Add(-10 * time.Minute).Unix(), Content: "请明天提交B项目报告"}},
		},
	)
	ext := &v18BlockingExtractor{started: make(chan struct{}, 1)}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 1
	orch, st := newV18LoopOrchestrator(t, backend, ext, ConfigFunc(func() config.Config { return cfg }), now, &recordingSink{})
	ctx := context.Background()

	atA := now.Add(-20 * time.Minute)
	atB := now.Add(-10 * time.Minute)
	floorA := floor - 3600
	if err := st.MarkSessionsDeferred(ctx, "acct1", []store.SessionDeferral{{Talker: cancelA, PendingFloorTS: floorA}}, atA); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSessionsDeferred(ctx, "acct1", []store.SessionDeferral{{Talker: cancelB, PendingFloorTS: floor}}, atB); err != nil {
		t.Fatal(err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	type outcome struct {
		res *SyncResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := orch.RunSync(runCtx, SyncRequest{Mode: "incremental", Now: now})
		done <- outcome{res: res, err: err}
	}()
	select {
	case <-ext.started:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("extraction did not start")
	}
	cancel()
	var out outcome
	select {
	case out = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunSync did not return after cancel")
	}
	if !errors.Is(out.err, context.Canceled) {
		t.Fatalf("RunSync error = %v, want context.Canceled", out.err)
	}

	stateA, _ := st.GetSessionSyncState(ctx, "acct1", cancelA)
	if stateA == nil || stateA.LastStatus != store.SessionStatusDeferred || stateA.DeferredSince != atA.Unix() || stateA.PendingFloorTS != floorA {
		t.Fatalf("selected canceled state = %+v", stateA)
	}
	stateB, _ := st.GetSessionSyncState(ctx, "acct1", cancelB)
	if stateB == nil || stateB.LastStatus != store.SessionStatusDeferred || stateB.DeferredSince != atB.Unix() || stateB.PendingFloorTS != floor {
		t.Fatalf("deferred canceled state = %+v", stateB)
	}
	if wmA, _ := st.GetWatermark(ctx, "acct1", cancelA); wmA != nil {
		t.Fatalf("canceled selected session watermark = %+v", wmA)
	}
	if wmB, _ := st.GetWatermark(ctx, "acct1", cancelB); wmB != nil {
		t.Fatalf("canceled deferred session watermark = %+v", wmB)
	}
}

func TestV18ConfigSwitchSuspendsThenRecoversPendingFloor(t *testing.T) {
	now := v18Now()
	msgTime := now.Add(-6 * time.Hour).Unix()
	oldFloor := now.Add(-10 * time.Hour).Unix()
	talker := "switched_deferred"
	backend := newFreshCheckBackend(
		[]wechat.Session{{Username: talker, DisplayName: "切换会话", LastTimestamp: msgTime}},
		map[string][]wechat.Message{talker: {{Seq: 1, Time: msgTime, Content: "请明天提交补扫恢复任务"}}},
	)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
			Title: "补扫恢复任务", Ownership: "self", Anchor: 1,
		}}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 25
	cfg.WatchSessions = []string{"some_other_watched"}
	provider := &v18MutableConfig{cfg: cfg}
	orch, st := newV18LoopOrchestrator(t, backend, ext, provider, now, &recordingSink{})
	ctx := context.Background()
	if err := st.MarkSessionsDeferred(ctx, "acct1", []store.SessionDeferral{{Talker: talker, PendingFloorTS: oldFloor}}, now); err != nil {
		t.Fatal(err)
	}

	// watch_sessions temporarily excludes the deferred talker: deferral count
	// drops to 0 while pending_floor_ts is preserved.
	res1, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("watch-suspended sync: %v", err)
	}
	if res1.SessionsScanned != 0 || res1.SessionsDeferred != 0 {
		t.Fatalf("watch-suspended run = %+v", res1)
	}
	state, _ := st.GetSessionSyncState(ctx, "acct1", talker)
	if state == nil || state.LastStatus != store.SessionStatusOK || state.DeferredSince != 0 || state.PendingFloorTS != oldFloor {
		t.Fatalf("watch-suspended state = %+v", state)
	}
	if cov, _ := st.GetSyncCoverage(ctx, "acct1"); cov.DeferredSessions != 0 {
		t.Fatalf("watch-suspended coverage = %+v", cov)
	}

	// ignore_sessions likewise suspends without clearing the floor.
	cfg2 := provider.Current()
	cfg2.WatchSessions = nil
	cfg2.IgnoreSessions = []string{talker}
	provider.Set(cfg2)
	if res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now}); err != nil || res2.SessionsScanned != 0 {
		t.Fatalf("ignore-suspended run = %+v err=%v", res2, err)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", talker)
	if state == nil || state.LastStatus != store.SessionStatusOK || state.PendingFloorTS != oldFloor {
		t.Fatalf("ignore-suspended state = %+v", state)
	}

	// Restoring config lets the preserved pending floor recover the old message
	// even though it is older than the current 3h lookback window.
	cfg3 := provider.Current()
	cfg3.IgnoreSessions = nil
	provider.Set(cfg3)
	res3, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("recovered sync: %v", err)
	}
	if res3.SessionsScanned != 1 || res3.SessionsDeferred != 0 || res3.SessionsFailed != 0 || res3.TasksCreated != 1 {
		t.Fatalf("recovered run = %+v", res3)
	}
	tasks, _, err := st.ListTasks(ctx, store.TaskFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].Title != "补扫恢复任务" || tasks[0].SourceTalker != talker ||
		tasks[0].SourceSeq != 1 || tasks[0].SourceTime != msgTime {
		t.Fatalf("recovered tasks = %+v", tasks)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", talker); wm == nil || wm.LastSeq != 1 || wm.LastTS != msgTime {
		t.Fatalf("recovered watermark = %+v", wm)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", talker)
	if state == nil || state.LastStatus != store.SessionStatusOK || state.PendingFloorTS != 0 || state.DeferredSince != 0 {
		t.Fatalf("recovered state = %+v", state)
	}
}

func TestV18NarrowRescanGuardsPendingFloor(t *testing.T) {
	now := v18Now()
	pendingFloor := now.Add(-8 * time.Hour).Unix()
	oldTime := now.Add(-6 * time.Hour).Unix()
	newTime := now.Add(-10 * time.Minute).Unix()
	talker := "rescan_pending_floor"
	backend := newFreshCheckBackend(
		[]wechat.Session{{Username: talker, DisplayName: "重扫会话", LastTimestamp: newTime}},
		map[string][]wechat.Message{talker: {
			{Seq: 1, Time: oldTime, Content: "请处理旧任务"},
			{Seq: 2, Time: newTime, Content: "请处理新任务"},
		}},
	)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
			Title: "重扫任务", Ownership: "self", Anchor: 1,
		}}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 25
	orch, st := newV18LoopOrchestrator(t, backend, ext, ConfigFunc(func() config.Config { return cfg }), now, &recordingSink{})
	ctx := context.Background()
	if err := st.MarkSessionsDeferred(ctx, "acct1", []store.SessionDeferral{{Talker: talker, PendingFloorTS: pendingFloor}}, now); err != nil {
		t.Fatal(err)
	}

	// Narrow 3h rescan window is newer than pending_floor_ts: never advance.
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "rescan", LookbackHours: 3, Now: now})
	if err != nil {
		t.Fatalf("narrow rescan: %v", err)
	}
	if res.SessionsScanned != 1 || res.WatermarksAdvanced != 0 {
		t.Fatalf("narrow rescan result = %+v", res)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", talker); wm != nil {
		t.Fatalf("narrow rescan created watermark: %+v", wm)
	}
	state, _ := st.GetSessionSyncState(ctx, "acct1", talker)
	if state == nil || state.PendingFloorTS != pendingFloor || state.LastStatus != store.SessionStatusDeferred {
		t.Fatalf("narrow rescan mutated state: %+v", state)
	}

	// Wide 24h rescan reaches past the pending floor, so advancing is allowed.
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "rescan", LookbackHours: 24, Now: now})
	if err != nil {
		t.Fatalf("wide rescan: %v", err)
	}
	if res2.SessionsScanned != 1 || res2.WatermarksAdvanced != 1 {
		t.Fatalf("wide rescan result = %+v", res2)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", talker)
	if wm == nil || wm.LastSeq != 2 || wm.LastTS != newTime {
		t.Fatalf("wide rescan watermark = %+v", wm)
	}
}

func TestV18BrokenBackoffNotCountedDeferred(t *testing.T) {
	now := v18Now()
	sessions := make([]wechat.Session, 0, 30)
	messages := map[string][]wechat.Message{}
	broken := make([]string, 0, 25)
	healthy := make([]string, 0, 5)
	for i := 0; i < 25; i++ {
		name := fmt.Sprintf("broken_%02d", i)
		ts := now.Add(-time.Duration(10+i) * time.Minute).Unix()
		sessions = append(sessions, wechat.Session{Username: name, DisplayName: "异常会话" + name, LastTimestamp: ts})
		messages[name] = []wechat.Message{{Seq: 1, Time: ts, Content: "请明天提交异常任务"}}
		broken = append(broken, name)
	}
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("healthy_%02d", i)
		ts := now.Add(-time.Duration(5+i) * time.Minute).Unix()
		sessions = append(sessions, wechat.Session{Username: name, DisplayName: fmt.Sprintf("健康会话%02d", i), LastTimestamp: ts})
		messages[name] = []wechat.Message{{Seq: 1, Time: ts, Content: "请明天提交健康任务"}}
		healthy = append(healthy, name)
	}
	backend := newFreshCheckBackend(sessions, messages)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		title := "健康任务"
		for i := 0; i < 5; i++ {
			tag := fmt.Sprintf("健康会话%02d", i)
			if strings.Contains(req.Digest, tag) {
				title = "处理" + tag
				break
			}
		}
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{Title: title, Ownership: "self", Anchor: 1}}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 25
	orch, st := newV18LoopOrchestrator(t, backend, ext, ConfigFunc(func() config.Config { return cfg }), now, &recordingSink{})
	ctx := context.Background()
	for _, name := range broken {
		if _, err := st.FailSessionSync(ctx, "acct1", name, store.SessionErrLLM, now, 0); err != nil {
			t.Fatal(err)
		}
	}

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if res.SessionsScanned != 5 || res.SessionsDeferred != 0 || res.SessionsFailed != 0 || res.LLMCalls != 5 || res.TasksCreated != 5 {
		t.Fatalf("25 broken + 5 healthy result = %+v", res)
	}
	cov, err := st.GetSyncCoverage(ctx, "acct1")
	if err != nil {
		t.Fatal(err)
	}
	if cov.DeferredSessions != 0 || cov.FailedSessions != 25 {
		t.Fatalf("coverage = %+v", cov)
	}
	for _, name := range broken {
		state, err := st.GetSessionSyncState(ctx, "acct1", name)
		if err != nil || state == nil || state.ConsecutiveFailures != 1 || state.LastErrorCode != store.SessionErrLLM {
			t.Fatalf("broken %s mutated: state=%+v err=%v", name, state, err)
		}
	}
	for _, name := range healthy {
		wm, _ := st.GetWatermark(ctx, "acct1", name)
		if wm == nil || wm.LastSeq != 1 {
			t.Fatalf("healthy %s watermark = %+v", name, wm)
		}
	}
}
