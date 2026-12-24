package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"wx-todo-studio/core/internal/config"
	"wx-todo-studio/core/internal/llm"
	"wx-todo-studio/core/internal/store"
	"wx-todo-studio/core/internal/wechat"
)

func v18Now() time.Time {
	return time.Date(2026, 12, 23, 10, 0, 0, 0, time.FixedZone("CST", 8*3600))
}

func TestV18ScheduleFairnessRetryCapDeferredAndRotation(t *testing.T) {
	now := v18Now()
	floor := now.Add(-3 * time.Hour).Unix()

	// 25 broken sessions + 5 healthy with default maxSessions=25: retry slots
	// capped at max(1, 25/4)=6 and all 5 healthy sessions are always scanned.
	mk := func(prefix string, n int) []wechat.Session {
		out := make([]wechat.Session, 0, n)
		for i := 0; i < n; i++ {
			out = append(out, wechat.Session{
				Username:      prefix + string(rune('a'+i/26)) + string(rune('a'+i%26)),
				LastTimestamp: now.Unix() - int64(i),
			})
		}
		return out
	}
	broken := mk("b", 25)
	healthy := mk("h", 5)
	states := map[string]*store.SessionSyncState{}
	for i, s := range broken {
		states[s.Username] = &store.SessionSyncState{
			Talker: s.Username, LastStatus: store.SessionStatusFailed,
			ConsecutiveFailures: 1, NextRetryAt: now.Unix() - 1, LastScannedAt: int64(i),
		}
	}
	for i, s := range healthy {
		states[s.Username] = &store.SessionSyncState{
			Talker: s.Username, LastStatus: store.SessionStatusOK, LastScannedAt: int64(1000 - i),
		}
	}
	all := append(append([]wechat.Session(nil), broken...), healthy...)
	selected, deferrals := scheduleFairSessions(all, nil, states, 25, now, floor)
	selectedNames := map[string]bool{}
	selectedHealthy := 0
	selectedRetry := 0
	for _, s := range selected {
		selectedNames[s.Username] = true
		if strings.HasPrefix(s.Username, "h") {
			selectedHealthy++
		} else if strings.HasPrefix(s.Username, "b") {
			selectedRetry++
		}
	}
	if selectedHealthy != 5 {
		t.Fatalf("healthy scanned = %d, want all 5", selectedHealthy)
	}
	if selectedRetry > 6 || selectedRetry != 6 {
		t.Fatalf("retry slots used = %d, want cap 6", selectedRetry)
	}
	if len(selected) != 11 || len(deferrals) != 19 {
		t.Fatalf("selected=%d deferrals=%d", len(selected), len(deferrals))
	}
	// Deferrals preserve old first-sync floor for no-watermark sessions, but a
	// session with an existing watermark never receives a pending floor.
	for _, d := range deferrals {
		if !strings.HasPrefix(d.Talker, "b") {
			t.Fatalf("deferred non-broken session: %+v", d)
		}
		if d.PendingFloorTS != floor {
			t.Fatalf("deferred floor = %d, want %d", d.PendingFloorTS, floor)
		}
	}

	// Broken sessions whose next_retry_at is in the future never consume slots
	// and cannot starve healthy sessions even with maxSessions=5.
	statesFuture := map[string]*store.SessionSyncState{}
	futureBroken := mk("f", 8)
	for _, s := range futureBroken {
		statesFuture[s.Username] = &store.SessionSyncState{
			Talker: s.Username, LastStatus: store.SessionStatusFailed,
			ConsecutiveFailures: 2, NextRetryAt: now.Unix() + 300, LastScannedAt: 0,
		}
	}
	cands := append(append([]wechat.Session(nil), futureBroken...), mk("g", 5)...)
	sel2, _ := scheduleFairSessions(cands, nil, statesFuture, 5, now, floor)
	if len(sel2) != 5 {
		t.Fatalf("selected with future retries = %d, want 5 healthy", len(sel2))
	}
	for _, s := range sel2 {
		if !strings.HasPrefix(s.Username, "g") {
			t.Fatalf("future-retry broken session scheduled: %s", s.Username)
		}
	}

	// Healthy deferred sessions come first ordered by oldest deferred_since,
	// then rotating sessions ordered by last_scanned_at ASC, last_timestamp DESC.
	rot := []wechat.Session{
		{Username: "r1", LastTimestamp: 100},
		{Username: "r2", LastTimestamp: 300},
		{Username: "r3", LastTimestamp: 300},
		{Username: "r4", LastTimestamp: 999},
		{Username: "d1", LastTimestamp: 50},
		{Username: "d2", LastTimestamp: 40},
	}
	rotStates := map[string]*store.SessionSyncState{
		"r1": {Talker: "r1", LastStatus: store.SessionStatusOK, LastScannedAt: 10},
		"r2": {Talker: "r2", LastStatus: store.SessionStatusOK, LastScannedAt: 5},
		"r3": {Talker: "r3", LastStatus: store.SessionStatusOK, LastScannedAt: 5},
		"r4": {Talker: "r4", LastStatus: store.SessionStatusOK, LastScannedAt: 20},
		"d1": {Talker: "d1", LastStatus: store.SessionStatusDeferred, DeferredSince: 200, LastScannedAt: 99},
		"d2": {Talker: "d2", LastStatus: store.SessionStatusDeferred, DeferredSince: 100, LastScannedAt: 99},
	}
	wms := map[string]*store.Watermark{
		"d1": {Talker: "d1", LastSeq: 1, LastTS: 1}, "d2": {Talker: "d2", LastSeq: 1, LastTS: 1},
		"r1": {Talker: "r1", LastSeq: 1, LastTS: 1}, "r2": {Talker: "r2", LastSeq: 1, LastTS: 1},
		"r3": {Talker: "r3", LastSeq: 1, LastTS: 1}, "r4": {Talker: "r4", LastSeq: 1, LastTS: 1},
	}
	sel3, def3 := scheduleFairSessions(rot, wms, rotStates, 4, now, floor)
	wantOrder := []string{"d2", "d1", "r2", "r3"}
	if len(sel3) != len(wantOrder) {
		t.Fatalf("selected = %+v", sel3)
	}
	for i, want := range wantOrder {
		if sel3[i].Username != want {
			t.Fatalf("selection order = %v, want %v", sel3, wantOrder)
		}
	}
	if len(def3) != 2 || def3[0].Talker != "r1" || def3[1].Talker != "r4" {
		t.Fatalf("rotating deferrals = %+v", def3)
	}
	for _, d := range def3 {
		if d.PendingFloorTS != 0 {
			t.Fatalf("watermarked session got pending floor: %+v", d)
		}
	}
}

type v18PreCall struct {
	Talker      string
	WmTS, WmSeq int64
	MinTS       int64
	Limit       int
}

type v18PreBackend struct {
	*fakeBackend
	mu       sync.Mutex
	pre      map[string][]wechat.Message
	preErr   error
	preCalls []v18PreCall
	getErr   map[string]error
}

func newV18PreBackend(sessions []wechat.Session, messages, pre map[string][]wechat.Message) *v18PreBackend {
	return &v18PreBackend{fakeBackend: newFakeBackend(sessions, messages), pre: pre, getErr: map[string]error{}}
}

func (b *v18PreBackend) GetMessages(ctx context.Context, wxid, talker string, q wechat.MessageQuery) ([]wechat.Message, error) {
	b.mu.Lock()
	err := b.getErr[talker]
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return b.fakeBackend.GetMessages(ctx, wxid, talker, q)
}

func (b *v18PreBackend) GetMessagesBeforeWatermark(ctx context.Context, wxid, talker string, wmTS, wmSeq, minTS int64, limit int) ([]wechat.Message, error) {
	b.mu.Lock()
	b.preCalls = append(b.preCalls, v18PreCall{Talker: talker, WmTS: wmTS, WmSeq: wmSeq, MinTS: minTS, Limit: limit})
	err := b.preErr
	src := append([]wechat.Message(nil), b.pre[talker]...)
	b.mu.Unlock()
	if err != nil {
		return nil, err
	}
	out := make([]wechat.Message, 0, len(src))
	for _, m := range src {
		if minTS > 0 && m.Time < minTS {
			continue
		}
		if m.Time < wmTS || (m.Time == wmTS && m.Seq <= wmSeq) {
			out = append(out, m)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Time != out[j].Time {
			return out[i].Time < out[j].Time
		}
		return out[i].Seq < out[j].Seq
	})
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (b *v18PreBackend) callLog() []v18PreCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]v18PreCall(nil), b.preCalls...)
}

func TestV18FirstSyncFloorPreservedAcrossLookbackShifts(t *testing.T) {
	now := v18Now()
	base := now.Add(-2 * time.Hour).Unix()
	sessions := []wechat.Session{
		{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base},
		{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: base + 10},
	}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: base, Content: "请明天提交A项目报告"}},
		"talkerB": {{Seq: 1, Time: base + 10, Content: "请明天提交B项目报告"}},
	}
	backend := newV18PreBackend(sessions, messages, nil)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		title := "A项目报告"
		if strings.Contains(req.Digest, "B联系人") {
			title = "B项目报告"
		}
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{Title: title, Ownership: "self", Anchor: 1}}}, nil
	}}
	cfg := config.Default()
	cfg.LookbackHours = 3
	cfg.MaxSessions = 1
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()

	res1, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res1.SessionsScanned != 1 || res1.SessionsDeferred != 1 || res1.TasksCreated != 1 {
		t.Fatalf("first run = %+v", res1)
	}
	// B was scanned first (newer), A deferred with persisted floor.
	stateA, _ := st.GetSessionSyncState(ctx, "acct1", "talkerA")
	wantFloor := now.Unix() - 3*3600
	if stateA == nil || stateA.LastStatus != store.SessionStatusDeferred || stateA.DeferredSince != now.Unix() || stateA.PendingFloorTS != wantFloor {
		t.Fatalf("A deferred state = %+v, want floor %d", stateA, wantFloor)
	}
	if wmA, _ := st.GetWatermark(ctx, "acct1", "talkerA"); wmA != nil {
		t.Fatalf("deferred A watermark created: %+v", wmA)
	}
	cov, _ := st.GetSyncCoverage(ctx, "acct1")
	if cov.DeferredSessions != 1 || cov.LastRunSessionsDeferred != 1 {
		t.Fatalf("coverage after first run = %+v", cov)
	}

	// Four hours later the sliding 3h window would exclude A's message, but the
	// persisted pending floor keeps it reachable.
	now2 := now.Add(4 * time.Hour)
	res2, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now2})
	if err != nil {
		t.Fatal(err)
	}
	if res2.TasksCreated != 1 || res2.SessionsScanned != 1 {
		t.Fatalf("second run = %+v", res2)
	}
	tasks, _, _ := st.ListTasks(ctx, store.TaskFilter{})
	foundA := false
	for _, task := range tasks {
		if task.Title == "A项目报告" && task.SourceTalker == "talkerA" {
			foundA = true
			if task.SourceSeq != 1 || task.SourceTime != base {
				t.Fatalf("A task source = %+v", task)
			}
		}
	}
	if !foundA {
		t.Fatalf("deferred first-sync message lost: %+v", tasks)
	}
	stateA, _ = st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if stateA == nil || stateA.LastStatus != store.SessionStatusOK || stateA.PendingFloorTS != 0 || stateA.DeferredSince != 0 {
		t.Fatalf("A state after catch-up = %+v", stateA)
	}
}

func TestV18PreWatermarkCrossSyncDay1DeadlineAndIsolation(t *testing.T) {
	now := v18Now() // 2026-12-23 10:00 CST
	loc := now.Location()
	day1 := time.Date(2026, 12, 22, 10, 0, 0, 0, loc)
	day2 := time.Date(2026, 12, 23, 9, 0, 0, 0, loc)
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: day2.Unix()}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 7, Time: day1.Unix(), Content: "明天下午三点前把合同发我", Sender: "对方"},
			{Seq: 8, Time: day2.Unix(), Content: "好的，我来处理", Sender: "对方"},
		},
	}
	pre := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 7, Time: day1.Unix(), Content: "明天下午三点前把合同发我", Sender: "对方", IsSelf: true},
		},
	}
	backend := newV18PreBackend(sessions, messages, pre)
	ext := &updateExtractor{}
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if !strings.Contains(req.Digest, "#1 [前文]") || !strings.Contains(req.Digest, "#2 ") {
			t.Errorf("digest missing pre-watermark/native numbering:\n%s", req.Digest)
		}
		if req.SelfMsgCount != 0 {
			t.Errorf("pre-watermark self message leaked into SelfMsgCount: %d", req.SelfMsgCount)
		}
		if !strings.Contains(req.Digest, "明天下午三点前把合同发我") {
			t.Errorf("pre-watermark context missing from digest:\n%s", req.Digest)
		}
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{
			{
				Title: "提交合同", Detail: "按前文要求处理", Deadline: "明天 15:00",
				Priority: "normal", Ownership: "self", Anchor: 2, Reason: "内部自检依据XYZ不应泄露",
			},
			{
				// Overlap [前文] anchors are strictly rejected.
				Title: "不应创建", Ownership: "self", Anchor: 1,
			},
		}}, nil
	}
	cfg := config.Default()
	cfg.LookbackHours = 72
	sink := &recordingSink{}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, sink)
	ctx := context.Background()
	// Seed only the Day-1 watermark (without touching incremental state).
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 7, day1.Unix()); err != nil {
		t.Fatal(err)
	}

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionsFailed != 0 || res.TasksCreated != 1 || res.WatermarksAdvanced != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	calls := backend.callLog()
	if len(calls) != 1 {
		t.Fatalf("pre-watermark calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if c.Talker != "talkerA" || c.WmTS != day1.Unix() || c.WmSeq != 7 || c.MinTS != day1.Unix()-72*3600 || c.Limit != 4 {
		t.Fatalf("pre-watermark call args = %+v", c)
	}
	tasks, _, _ := st.ListTasks(ctx, store.TaskFilter{})
	if len(tasks) != 1 || tasks[0].Title != "提交合同" {
		t.Fatalf("created tasks = %+v", tasks)
	}
	task := tasks[0]
	// Source anchor is ALWAYS the new native Day-2 line.
	if task.SourceSeq != 8 || task.SourceTime != day2.Unix() {
		t.Fatalf("task source anchor = seq %d ts %d, want native 8/%d", task.SourceSeq, task.SourceTime, day2.Unix())
	}
	// Relative "明天" resolves from Day-1 calendar (Dec 22 -> Dec 23 15:00).
	if task.DeadlineDate != "2026-12-23" || task.DeadlineTime != "15:00" || task.Deadline != "明天 15:00" {
		t.Fatalf("task deadline = %+v", task)
	}
	if strings.Contains(task.Title, "内部自检依据") || strings.Contains(task.Detail, "内部自检依据") {
		t.Fatalf("reason leaked into persisted task: %+v", task)
	}
	// SSE events must not carry model reason either.
	sink.mu.Lock()
	rawEvents, _ := json.Marshal(sink.data)
	sink.mu.Unlock()
	if strings.Contains(string(rawEvents), "内部自检依据XYZ") {
		t.Fatalf("reason leaked into SSE events: %s", rawEvents)
	}

	// Native new commitment time wins over Day-1 relative deadline; vague 上午
	// stays imprecise without inventing clock minutes.
	day1b := time.Date(2026, 12, 22, 10, 0, 0, 0, loc)
	day2b := time.Date(2026, 12, 23, 9, 0, 0, 0, loc)
	sessions2 := []wechat.Session{{Username: "talkerB", DisplayName: "B联系人", LastTimestamp: day2b.Unix()}}
	messages2 := map[string][]wechat.Message{
		"talkerB": {
			{Seq: 1, Time: day1b.Unix(), Content: "明天下午三点前交合同"},
			{Seq: 2, Time: day2b.Unix(), Content: "明天上午我处理", IsSelf: true},
		},
	}
	pre2 := map[string][]wechat.Message{
		"talkerB": {{Seq: 1, Time: day1b.Unix(), Content: "明天下午三点前交合同"}},
	}
	backend2 := newV18PreBackend(sessions2, messages2, pre2)
	ext2 := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{{
			Title: "提交合同", Deadline: "明天上午", Ownership: "self", Anchor: 2,
		}}}, nil
	}}
	orch2, st2 := newTestOrchestrator(t, backend2, ext2, cfg, now, &recordingSink{})
	if _, err := st2.AdvanceWatermark(ctx, "acct1", "talkerB", 1, day1b.Unix()); err != nil {
		t.Fatal(err)
	}
	if res, err := orch2.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now}); err != nil || res.TasksCreated != 1 {
		t.Fatalf("native-new-time sync = %+v err=%v", res, err)
	}
	tasks2, _, _ := st2.ListTasks(ctx, store.TaskFilter{})
	if len(tasks2) != 1 || tasks2[0].DeadlineDate != "2026-12-24" || tasks2[0].DeadlineTime != "" {
		t.Fatalf("native commitment deadline = %+v, want 2026-12-24 with no invented minutes", tasks2)
	}
	if tasks2[0].SourceSeq != 2 || tasks2[0].SourceTime != day2b.Unix() {
		t.Fatalf("native commitment source = %+v", tasks2[0])
	}
}

func TestV18PreWatermarkConditionsErrorsAndIsolation(t *testing.T) {
	now := v18Now()
	day1 := now.Add(-24 * time.Hour)
	base := now.Add(-10 * time.Minute)
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base.Unix()}}
	messages := map[string][]wechat.Message{
		"talkerA": {{Seq: 2, Time: base.Unix(), Content: "请明天提交项目报告"}},
	}
	pre := map[string][]wechat.Message{
		"talkerA": {{Seq: 1, Time: day1.Unix(), Content: "明天上午十点开会"}},
	}
	cfg := config.Default()
	cfg.LookbackHours = 24

	// 1. Rescan never fetches pre-watermark and never writes incremental state.
	backend := newV18PreBackend(sessions, messages, pre)
	ext := &updateExtractor{}
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 1, day1.Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := orch.RunSync(ctx, SyncRequest{Mode: "rescan", Now: now}); err != nil {
		t.Fatal(err)
	}
	if len(backend.callLog()) != 0 {
		t.Fatalf("rescan fetched pre-watermark: %+v", backend.callLog())
	}
	if state, _ := st.GetSessionSyncState(ctx, "acct1", "talkerA"); state != nil {
		t.Fatalf("rescan wrote incremental session state: %+v", state)
	}

	// 2. First sync (no watermark) never fetches pre-watermark.
	backend = newV18PreBackend(sessions, messages, pre)
	orch, st = newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	if _, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now}); err != nil {
		t.Fatal(err)
	}
	if len(backend.callLog()) != 0 {
		t.Fatalf("first sync fetched pre-watermark: %+v", backend.callLog())
	}

	// 3. Fresh all-noise (even with watermark) does not fetch pre-watermark and
	// advances the watermark with no LLM call.
	noiseMsgs := map[string][]wechat.Message{
		"talkerA": {{Seq: 2, Time: base.Unix(), Content: "好的"}},
	}
	backend = newV18PreBackend(sessions, noiseMsgs, pre)
	orch, st = newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 1, day1.Unix()); err != nil {
		t.Fatal(err)
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.TasksCreated != 0 || res.WatermarksAdvanced != 1 {
		t.Fatalf("noise pre-watermark run = %+v err=%v", res, err)
	}
	if len(backend.callLog()) != 0 {
		t.Fatalf("noise-only run fetched pre-watermark: %+v", backend.callLog())
	}

	// 4. Pre-watermark read error fails the session cleanly, preserves the
	// watermark and records bounded read_error with backoff.
	backend = newV18PreBackend(sessions, messages, pre)
	backend.preErr = errors.New("simulated pre-watermark failure")
	orch, st = newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 1, day1.Unix()); err != nil {
		t.Fatal(err)
	}
	res, err = orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.SessionsFailed != 1 || res.TasksCreated != 0 || res.WatermarksAdvanced != 0 || res.LLMCalls != 0 {
		t.Fatalf("pre-watermark read error run = %+v", res)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wm == nil || wm.LastSeq != 1 || wm.LastTS != day1.Unix() {
		t.Fatalf("watermark changed after pre-watermark read error: %+v", wm)
	}
	state, _ := st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state == nil || state.LastStatus != store.SessionStatusFailed || state.ConsecutiveFailures != 1 ||
		state.LastErrorCode != store.SessionErrRead || state.NextRetryAt != now.Unix()+120 {
		t.Fatalf("failure state = %+v", state)
	}
}

func TestV18VoiceTelemetryCommittedOnlyOnSuccess(t *testing.T) {
	now := v18Now()
	base := now.Add(-10 * time.Minute).Unix()
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 1}}
	messages := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 1, Time: base, Content: "[语音]", Type: 34, Sender: "对方"},
			{Seq: 2, Time: base + 1, Content: "请明天提交项目报告", Sender: "对方"},
		},
	}
	backend := newV18PreBackend(sessions, messages, nil)
	ext := &updateExtractor{}
	fail := true
	ext.reply = func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if fail {
			return llm.ExtractResponse{}, errors.New("mock llm failure")
		}
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{}}, nil
	}
	cfg := config.Default()
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()

	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.SessionsFailed != 1 || res.SkippedVoiceMessages != 0 || res.WatermarksAdvanced != 0 {
		t.Fatalf("failed run = %+v err=%v", res, err)
	}
	state, _ := st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state == nil || state.SkippedVoiceCount != 0 || state.LastErrorCode != store.SessionErrLLM {
		t.Fatalf("voice counted on failure: %+v", state)
	}

	fail = false
	res, err = orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now.Add(time.Minute)})
	if err != nil || res.SessionsFailed != 0 || res.SkippedVoiceMessages != 1 || res.WatermarksAdvanced != 1 {
		t.Fatalf("retry run = %+v err=%v", res, err)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state == nil || state.SkippedVoiceCount != 1 || state.LastStatus != store.SessionStatusOK {
		t.Fatalf("voice count after success = %+v", state)
	}
	// Completed run persisted skipped_voice_messages=1.
	cov, _ := st.GetSyncCoverage(ctx, "acct1")
	if cov.SkippedVoiceTotal != 1 || cov.LastRunSkippedVoice != 1 {
		t.Fatalf("voice coverage = %+v", cov)
	}
	// Rerun has no fresh rows and must not double-count the voice message.
	res, err = orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now.Add(2 * time.Minute)})
	if err != nil || res.SkippedVoiceMessages != 0 {
		t.Fatalf("rerun = %+v err=%v", res, err)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state.SkippedVoiceCount != 1 {
		t.Fatalf("voice double counted: %d", state.SkippedVoiceCount)
	}

	// Voice-only fresh batch advances without LLM and still records telemetry.
	sessions2 := []wechat.Session{{Username: "talkerV", DisplayName: "V联系人", LastTimestamp: base}}
	msgs2 := map[string][]wechat.Message{
		"talkerV": {{Seq: 1, Time: base, Content: "[语音]", Type: 34, Sender: "对方"}},
	}
	backend2 := newV18PreBackend(sessions2, msgs2, nil)
	ext2 := &updateExtractor{}
	orch2, st2 := newTestOrchestrator(t, backend2, ext2, cfg, now, &recordingSink{})
	res, err = orch2.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.SkippedVoiceMessages != 1 || res.LLMCalls != 0 || res.WatermarksAdvanced != 1 {
		t.Fatalf("voice-only run = %+v err=%v", res, err)
	}
	stateV, _ := st2.GetSessionSyncState(ctx, "acct1", "talkerV")
	if stateV == nil || stateV.SkippedVoiceCount != 1 {
		t.Fatalf("voice-only state = %+v", stateV)
	}
	if wmV, _ := st2.GetWatermark(ctx, "acct1", "talkerV"); wmV == nil || wmV.LastSeq != 1 {
		t.Fatalf("voice-only watermark = %+v", wmV)
	}
}

func TestV18RescanWatermarkGapGuardBelow200(t *testing.T) {
	// now chosen so the 3h lookback floor sits at base+5, leaving a small gap
	// message at base+1 between the old watermark (base) and the rescan window.
	base := int64(1798020000)
	now := time.Unix(base+10805, 0)
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 11}}
	gapMsgs := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 2, Time: base + 1, Content: "间隙消息"},
			{Seq: 3, Time: base + 10, Content: "请提交报告"},
			{Seq: 4, Time: base + 11, Content: "补充说明"},
		},
	}
	backend := newV18PreBackend(sessions, gapMsgs, nil)
	ext := &updateExtractor{}
	cfg := config.Default()
	cfg.LookbackHours = 3
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talkerA", 1, base); err != nil {
		t.Fatal(err)
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "rescan", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res.WatermarksAdvanced != 0 {
		t.Fatalf("rescan advanced across gap: %+v", res)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", "talkerA")
	if wm == nil || wm.LastSeq != 1 || wm.LastTS != base {
		t.Fatalf("rescan watermark changed: %+v", wm)
	}

	// Contiguous rescan (no missing message after the watermark) still advances.
	contig := map[string][]wechat.Message{
		"talkerA": {
			{Seq: 3, Time: base + 10, Content: "请提交报告"},
			{Seq: 4, Time: base + 11, Content: "补充说明"},
		},
	}
	backend2 := newV18PreBackend(sessions, contig, nil)
	orch2, st2 := newTestOrchestrator(t, backend2, ext, cfg, now, &recordingSink{})
	if _, err := st2.AdvanceWatermark(ctx, "acct1", "talkerA", 1, base); err != nil {
		t.Fatal(err)
	}
	res2, err := orch2.RunSync(ctx, SyncRequest{Mode: "rescan", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if res2.WatermarksAdvanced != 1 {
		t.Fatalf("contiguous rescan did not advance: %+v", res2)
	}
	wm2, _ := st2.GetWatermark(ctx, "acct1", "talkerA")
	if wm2 == nil || wm2.LastSeq != 4 || wm2.LastTS != base+11 {
		t.Fatalf("contiguous rescan watermark = %+v", wm2)
	}
}

func TestV18WideProfilePromptAndDigestScrubbing(t *testing.T) {
	now := v18Now()
	base := now.Add(-10 * time.Minute).Unix()
	// One 450-rune message + a 50-line actionable thread.
	longContent := "提交项目报告" + strings.Repeat("甲", 450)
	msgs := []wechat.Message{{Seq: 1, Time: base, Content: longContent, Sender: "对方"}}
	for i := 2; i <= 50; i++ {
		msgs = append(msgs, wechat.Message{Seq: int64(i), Time: base + int64(i), Content: "第" + string(rune('A'+i%26)) + "项：请明天提交材料"})
	}
	sessions := []wechat.Session{{Username: "talkerA", DisplayName: "A联系人", LastTimestamp: base + 50}}
	backend := newV18PreBackend(sessions, map[string][]wechat.Message{"talkerA": msgs}, nil)
	ext := &updateExtractor{reply: func(req llm.ExtractRequest) (llm.ExtractResponse, error) {
		if req.ContextProfile.MaxLines != 80 || req.ContextProfile.MaxLineRunes != 600 ||
			req.ContextProfile.MaxSessionOpenTasks != 20 || req.ContextProfile.DetailPreviewRunes != 300 {
			t.Errorf("wide context profile not propagated: %+v", req.ContextProfile)
		}
		if len(req.SessionOpenTasks) != 20 {
			t.Errorf("wide SessionOpenTasks = %d, want 20", len(req.SessionOpenTasks))
		}
		for _, ref := range req.SessionOpenTasks {
			if utf8.RuneCountInString(ref.DetailPreview) > 300 {
				t.Errorf("wide preview runes = %d", utf8.RuneCountInString(ref.DetailPreview))
			}
		}
		for _, title := range req.ExistingOpenTitles {
			if title == "其他会话任务" {
				t.Errorf("cross-session title leaked into ExistingOpenTitles")
			}
		}
		for _, title := range req.DoneTitles {
			if title == "其他会话完成" {
				t.Errorf("cross-session done title leaked into DoneTitles")
			}
		}
		if !strings.Contains(req.Digest, longContent) {
			t.Errorf("wide digest truncated 450-rune message: digest len=%d", utf8.RuneCountInString(req.Digest))
		}
		if strings.Contains(req.Digest, "…") {
			t.Errorf("wide digest unexpectedly truncated a line")
		}
		// All 50 native lines fit in one wide batch.
		if !strings.Contains(req.Digest, "#50 ") {
			t.Errorf("wide digest missing 50th line")
		}
		return llm.ExtractResponse{Tasks: []llm.TaskSuggestion{}}, nil
	}}
	cfg := config.Default()
	cfg.LLMBackend = "openai_compatible"
	orch, st := newTestOrchestrator(t, backend, ext, cfg, now, &recordingSink{})
	ctx := context.Background()
	seed := func(talker, title string, i int) {
		_, err := st.CreateTask(ctx, store.Task{
			Title: title, Detail: strings.Repeat("细", 400) + "尾" + title,
			Status: "todo", Priority: "normal", SourceType: "wechat",
			SourceAccount: "acct1", SourceTalker: talker, SourceTalkerName: "A联系人",
			UpdatedAt: now.Unix() + int64(i),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 22; i++ {
		seed("talkerA", "同会话任务"+string(rune('A'+i%26))+string(rune('0'+i/10)), i)
	}
	seed("talkerB", "其他会话任务", 99)
	if _, err := st.CreateTask(ctx, store.Task{
		Title: "其他会话完成", Status: "done", Priority: "normal", SourceType: "wechat",
		SourceAccount: "acct1", SourceTalker: "talkerB",
		CompletedAt: now.Unix(), UpdatedAt: now.Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	res, err := orch.RunSync(ctx, SyncRequest{Mode: "incremental", Now: now})
	if err != nil || res.SessionsFailed != 0 {
		t.Fatalf("wide sync = %+v err=%v", res, err)
	}
	if len(ext.snapshot()) != 1 {
		t.Fatalf("wide sync LLM calls = %d, want 1 batch covering 50 lines", len(ext.snapshot()))
	}

	// Secret is scrubbed BEFORE MaxLineRunes truncation on content and quotes.
	maxRunes := 60
	secret := "sk-live-" + strings.Repeat("Z", 120)
	entry := DigestEntry{Msg: wechat.Message{
		Seq: 1, Time: base, Content: "前缀" + secret + "尾巴",
		Quote: &wechat.MessageQuote{ReferContent: "引用" + secret + "结束", ReferSender: "对方"},
	}}
	digest, metas := BuildDigestEntries("A联系人", false, []DigestEntry{entry}, DigestOptions{MaxLineRunes: maxRunes, MaxLines: 24, MaxRunes: 3200})
	if len(metas) != 1 || strings.Contains(digest, "sk-live-ZZZZ") || strings.Contains(digest, strings.Repeat("Z", 10)) {
		t.Fatalf("secret leaked before truncation: %q", digest)
	}
	if !strings.Contains(digest, "REDACTED") {
		t.Fatalf("scrubbed marker missing: %q", digest)
	}
	// No truncated UTF-8 mid-sequence.
	if !utf8.ValidString(digest) || strings.ContainsRune(digest, utf8.RuneError) {
		t.Fatalf("digest produced invalid UTF-8: %q", digest)
	}
}
