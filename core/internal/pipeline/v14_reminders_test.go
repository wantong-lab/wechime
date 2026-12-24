package pipeline

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/reminders"
	"wx-todo-studio/core/internal/secrets"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

type recordingReminderEngine struct {
	mu      sync.Mutex
	calls   int
	list    string
	tasks   []store.Task
	started chan struct{}
	release chan struct{}
	resp    *reminders.SyncReport
	err     error
	done    chan struct{}
}

func newRecordingReminderEngine() *recordingReminderEngine {
	return &recordingReminderEngine{
		started: make(chan struct{}, 4),
		release: make(chan struct{}),
		resp:    &reminders.SyncReport{OK: true, Enabled: true},
		done:    make(chan struct{}, 4),
	}
}

func (e *recordingReminderEngine) Sync(ctx context.Context, listName string, tasks []store.Task) (*reminders.SyncReport, error) {
	e.mu.Lock()
	e.calls++
	e.list = listName
	e.tasks = append([]store.Task(nil), tasks...)
	e.mu.Unlock()
	select {
	case e.started <- struct{}{}:
	default:
	}
	if e.release != nil {
		select {
		case <-ctx.Done():
			e.done <- struct{}{}
			return nil, ctx.Err()
		case <-e.release:
		}
	}
	e.done <- struct{}{}
	if e.resp != nil {
		r := *e.resp
		r.ListName = listName
		return &r, e.err
	}
	return &reminders.SyncReport{OK: true, Enabled: true, ListName: listName}, e.err
}

func (e *recordingReminderEngine) snapshot() (int, string, []store.Task) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls, e.list, append([]store.Task(nil), e.tasks...)
}

func runReminderHookTest(t *testing.T, cfg config.Config, engine reminders.SyncEngine) (*Orchestrator, *store.Store, *fakeBackend, *SyncResult, error) {
	t.Helper()
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, loc)
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 2}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Content: "明天下午三点前提交项目报告"}},
	}
	backend := newFakeBackend(sessions, messages)
	ext := &fakeExtractor{reply: func(req llm.ExtractRequest) ([]llm.TaskSuggestion, error) {
		return []llm.TaskSuggestion{{Title: "提交项目报告", Priority: "high"}}, nil
	}}
	st, err := store.Open(context.Background(), t.TempDir()+"/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	orch, err := NewOrchestrator(OrchestratorOptions{
		Store:     st,
		WeChat:    backend,
		Config:    ConfigFunc(func() config.Config { return cfg }),
		Secrets:   secrets.NewMemoryStore(),
		Events:    &recordingSink{},
		Now:       func() time.Time { return now },
		Reminders: engine,
		NewExtractor: func(ctx context.Context, c config.Config, key string) (TaskExtractor, error) {
			return ext, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = orch.Close()
	})
	res, rerr := orch.RunSync(context.Background(), SyncRequest{Mode: "incremental", Now: now})
	return orch, st, backend, res, rerr
}

func TestOrchestratorTriggersBestEffortRemindersSync(t *testing.T) {
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.RemindersEnabled = true
	cfg.RemindersListName = "微信待办"

	engine := newRecordingReminderEngine()
	_, st, _, res, err := runReminderHookTest(t, cfg, engine)
	if err != nil {
		t.Fatalf("RunSync: %v", err)
	}
	if res.TasksCreated != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	// The reminder sync is background/non-blocking: RunSync returns while the
	// engine is still waiting for release.
	select {
	case <-engine.started:
	case <-time.After(2 * time.Second):
		t.Fatal("reminder engine was not invoked")
	}
	// Sync result and watermark are already committed and independent.
	wm, _ := st.GetWatermark(context.Background(), "acct1", "talkerA")
	if wm == nil || wm.LastSeq != 1 {
		t.Fatalf("watermark = %+v", wm)
	}
	close(engine.release)
	select {
	case <-engine.done:
	case <-time.After(2 * time.Second):
		t.Fatal("reminder engine did not finish")
	}
	calls, list, tasks := engine.snapshot()
	if calls != 1 || list != "微信待办" || len(tasks) != 1 || tasks[0].Title != "提交项目报告" {
		t.Fatalf("engine call: calls=%d list=%q tasks=%+v", calls, list, tasks)
	}

	// Disabled config never invokes Reminders.
	disabledCfg := config.Default()
	disabledCfg.LookbackHours = 3
	disabledCfg.RemindersEnabled = false
	disabledEngine := newRecordingReminderEngine()
	_, _, _, disabledRes, err := runReminderHookTest(t, disabledCfg, disabledEngine)
	if err != nil || disabledRes.TasksCreated != 1 {
		t.Fatalf("disabled hook sync = %+v err=%v", disabledRes, err)
	}
	select {
	case <-disabledEngine.started:
		t.Fatal("disabled reminders config invoked reminder engine")
	case <-time.After(150 * time.Millisecond):
	}
	if calls, _, _ := disabledEngine.snapshot(); calls != 0 {
		t.Fatalf("disabled engine calls = %d", calls)
	}

	// A reminder engine error is non-fatal and does not affect sync status or
	// watermarks.
	errCfg := config.Default()
	errCfg.LookbackHours = 3
	errCfg.RemindersEnabled = true
	errEngine := newRecordingReminderEngine()
	errEngine.release = nil
	errEngine.err = errors.New("permission denied -1743")
	_, errSt, _, errRes, err := runReminderHookTest(t, errCfg, errEngine)
	if err != nil {
		t.Fatalf("sync with reminder error failed: %v", err)
	}
	if errRes.Status != "completed" || errRes.TasksCreated != 1 {
		t.Fatalf("sync result with reminder error = %+v", errRes)
	}
	select {
	case <-errEngine.started:
	case <-time.After(2 * time.Second):
		t.Fatal("error reminder engine was not invoked")
	}
	select {
	case <-errEngine.done:
	case <-time.After(2 * time.Second):
		t.Fatal("error reminder engine did not finish")
	}
	errWM, _ := errSt.GetWatermark(context.Background(), "acct1", "talkerA")
	if errWM == nil || errWM.LastSeq != 1 {
		t.Fatalf("watermark after reminder error = %+v", errWM)
	}
	if calls, _, _ := errEngine.snapshot(); calls != 1 {
		t.Fatalf("error engine calls = %d", calls)
	}
}
