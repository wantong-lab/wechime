package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/ulid"
	"wx-todo-studio/core/internal/wechat"
)

func openTestStore(t *testing.T, opts ...Options) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "app.db")
	st, err := Open(context.Background(), path, opts...)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestOpenMigratesIdempotentlyAndUsesWAL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.db")
	ctx := context.Background()
	st, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := st.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Fatalf("journal_mode = %q", mode)
	}
	var fk int
	if err := st.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d err=%v", fk, err)
	}
	var count int
	if err := st.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil || count != 2 {
		t.Fatalf("migrations count = %d err=%v", count, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("db mode = %o", fi.Mode().Perm())
		}
	}
	// Reopen must not re-apply migrations or lose data.
	st2, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if err := st2.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil || count != 2 {
		t.Fatalf("migrations count after reopen = %d err=%v", count, err)
	}
	// Closed store operations return ErrClosed.
	if _, err := st.CreateTask(ctx, Task{Title: "x"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed store err = %v", err)
	}
}

func TestTaskCRUDValidationDedupAndCompletion(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	st.now = func() time.Time { return now }

	if _, err := st.CreateTask(ctx, Task{Title: "  "}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty title err = %v", err)
	}
	if _, err := st.CreateTask(ctx, Task{Title: "bad", Status: "nope"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad status err = %v", err)
	}
	if _, err := st.CreateTask(ctx, Task{Title: "bad", Priority: "nope"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad priority err = %v", err)
	}
	created, err := st.CreateTask(ctx, Task{
		Title:            "  提交项目报告  ",
		Detail:           " 详情 ",
		Status:           "open",
		Priority:         "urgent",
		Deadline:         "2026-12-25 18:00",
		DeadlineAt:       now.Add(48 * time.Hour).Unix(),
		DeadlineDate:     "2026-12-25",
		DeadlineTime:     "18:00",
		LeadDays:         7,
		LeadCategory:     "competition",
		EarlyStartDate:   "2026-12-18",
		DedupHash:        "hash1",
		SourceType:       "wechat",
		SourceAccount:    "acct",
		SourceTalker:     "wxid_friend",
		SourceTalkerName: "小明",
		SourceSeq:        12,
		SourceTime:       1700000000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ulid.Valid(created.ID) {
		t.Fatalf("id not ULID: %q", created.ID)
	}
	if created.Title != "提交项目报告" || created.Status != "todo" || created.Priority != "high" || created.Platform != "macos" {
		t.Fatalf("normalization wrong: %+v", created)
	}
	if created.CreatedAt != now.Unix() || created.UpdatedAt != now.Unix() || created.CompletedAt != 0 {
		t.Fatalf("timestamps wrong: %+v", created)
	}
	// Active dedup conflict.
	if _, err := st.CreateTask(ctx, Task{Title: "重复", DedupHash: "hash1"}); !errors.Is(err, ErrDuplicateTask) {
		t.Fatalf("expected duplicate error, got %v", err)
	}
	var dupErr *DuplicateTaskError
	if _, err := st.CreateTask(ctx, Task{Title: "重复", DedupHash: "hash1"}); !errors.As(err, &dupErr) || dupErr.ExistingID != created.ID {
		t.Fatalf("duplicate error missing existing id: %v", err)
	}

	got, err := st.GetTask(ctx, created.ID)
	if err != nil || got.Title != created.Title || got.DedupHash != "hash1" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := st.GetTask(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing get err = %v", err)
	}

	now = now.Add(time.Minute)
	updated, err := st.UpdateTask(ctx, created.ID, TaskPatch{
		Title:  strPtr("修改后的标题"),
		Status: strPtr("completed"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "done" || updated.CompletedAt != now.Unix() || updated.UpdatedAt != now.Unix() || updated.Title != "修改后的标题" {
		t.Fatalf("update wrong: %+v", updated)
	}
	// Reopen and update status back to todo clears completion.
	now = now.Add(time.Minute)
	reopened, err := st.UpdateTask(ctx, created.ID, TaskPatch{Status: strPtr("todo")})
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Status != "todo" || reopened.CompletedAt != 0 {
		t.Fatalf("reopen wrong: %+v", reopened)
	}
	// Reopened active task still blocks the dedup hash.
	if _, err := st.CreateTask(ctx, Task{Title: "仍重复", DedupHash: "hash1"}); !errors.Is(err, ErrDuplicateTask) {
		t.Fatalf("reopened active task should block dedup, got %v", err)
	}
	// A done task no longer blocks dedup.
	_, _ = st.UpdateTask(ctx, created.ID, TaskPatch{Status: strPtr("done")})
	createAfterDone, err := st.CreateTask(ctx, Task{Title: "完成后再建", DedupHash: "hash1"})
	if err != nil {
		t.Fatalf("done task should free active dedup hash: %v", err)
	}
	if createAfterDone.ID == "" {
		t.Fatal("missing id")
	}
	// Updating a task to a conflicting active dedup hash fails.
	other, err := st.CreateTask(ctx, Task{Title: "另一个", DedupHash: "hash2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTask(ctx, other.ID, TaskPatch{DedupHash: strPtr("hash1")}); !errors.Is(err, ErrDuplicateTask) {
		t.Fatalf("expected update dedup conflict, got %v", err)
	}
	if _, err := st.UpdateTask(ctx, "missing", TaskPatch{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing err = %v", err)
	}
	if err := st.DeleteTask(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing err = %v", err)
	}
	// Delete an active task then verify clear-done only removes done rows.
	if err := st.DeleteTask(ctx, createAfterDone.ID); err != nil {
		t.Fatal(err)
	}
	deleted, err := st.ClearDone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 { // created.ID is done; createAfterDone was hard-deleted; other is todo
		t.Fatalf("clear done deleted %d", deleted)
	}
}

func strPtr(s string) *string { return &s }
func intPtr(v int) *int       { return &v }

func TestTaskListFiltersSearchAndSorts(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	day := time.Date(2026, 12, 23, 12, 0, 0, 0, time.Local) // Wednesday
	now := day
	st.now = func() time.Time { return now }

	mk := func(title string, fields func(*Task)) Task {
		task := Task{Title: title, Platform: "macos", Priority: "normal"}
		if fields != nil {
			fields(&task)
		}
		created, err := st.CreateTask(ctx, task)
		if err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		return created
	}
	todayDue := mk("今天下午交实验报告", func(t *Task) {
		t.DeadlineDate = "2026-12-23"
		t.DeadlineTime = "18:00"
		t.DeadlineAt = time.Date(2026, 12, 23, 18, 0, 0, 0, time.Local).Unix()
		t.LeadDays = 7
		t.EarlyStartDate = "2026-12-16"
		t.Priority = "high"
	})
	inWindow := mk("周六项目答辩", func(t *Task) {
		t.DeadlineDate = "2026-12-26"
		t.DeadlineTime = "09:00"
		t.DeadlineAt = time.Date(2026, 12, 26, 9, 0, 0, 0, time.Local).Unix()
		t.LeadDays = 7
		t.EarlyStartDate = "2026-12-19"
	})
	future := mk("下个月考试", func(t *Task) {
		t.DeadlineDate = "2027-01-20"
		t.DeadlineAt = time.Date(2027, 1, 20, 23, 59, 59, 0, time.Local).Unix()
		t.LeadDays = 3
		t.EarlyStartDate = "2027-01-17"
		t.Platform = "ios"
		t.Priority = "low"
	})
	undated := mk("买牛奶", nil)
	expired := mk("昨天已截止评审", func(t *Task) {
		t.DeadlineDate = "2026-12-22"
		t.DeadlineTime = "10:00"
		t.DeadlineAt = time.Date(2026, 12, 22, 10, 0, 0, 0, time.Local).Unix()
		t.EarlyStartDate = "2026-12-19"
		t.LeadDays = 3
	})
	done := mk("已完成会议", func(t *Task) {
		t.Status = "done"
		t.DeadlineDate = "2026-12-24"
	})

	list, total, err := st.ListTasks(ctx, TaskFilter{Now: day})
	if err != nil {
		t.Fatal(err)
	}
	if total != 6 || len(list) != 6 {
		t.Fatalf("total=%d len=%d", total, len(list))
	}
	wantOrder := []string{todayDue.ID, inWindow.ID, future.ID, undated.ID, expired.ID, done.ID}
	for i, id := range wantOrder {
		if list[i].ID != id {
			gotIdx := -1
			for j, t2 := range list {
				if t2.ID == id {
					gotIdx = j
				}
			}
			t.Fatalf("lead_time sort[%d] = %s, want %s (full order idx=%d)", i, list[i].Title, id, gotIdx)
		}
	}
	// Status filters.
	openList, openTotal, _ := st.ListTasks(ctx, TaskFilter{Status: "open", Now: day})
	if openTotal != 5 || len(openList) != 5 {
		t.Fatalf("open total=%d", openTotal)
	}
	doneList, doneTotal, _ := st.ListTasks(ctx, TaskFilter{Status: "done", Now: day})
	if doneTotal != 1 || doneList[0].ID != done.ID {
		t.Fatalf("done filter: %+v", doneList)
	}
	// Priority + platform + search filters.
	high, _, _ := st.ListTasks(ctx, TaskFilter{Priority: "high", Now: day})
	if len(high) != 1 || high[0].ID != todayDue.ID {
		t.Fatalf("priority filter: %+v", high)
	}
	ios, _, _ := st.ListTasks(ctx, TaskFilter{Platform: "ios", Now: day})
	if len(ios) != 1 || ios[0].ID != future.ID {
		t.Fatalf("platform filter: %+v", ios)
	}
	search, _, _ := st.ListTasks(ctx, TaskFilter{Search: "答辩", Now: day})
	if len(search) != 1 || search[0].ID != inWindow.ID {
		t.Fatalf("search filter: %+v", search)
	}
	searchPct, _, _ := st.ListTasks(ctx, TaskFilter{Search: "100%_", Now: day})
	if len(searchPct) != 0 {
		t.Fatalf("LIKE wildcards should be escaped: %+v", searchPct)
	}
	// Deadline sort: earliest first, undated last, done after open on same rules.
	byDeadline, _, _ := st.ListTasks(ctx, TaskFilter{Sort: "deadline", Now: day})
	deadlineOrder := []string{expired.ID, todayDue.ID, done.ID, inWindow.ID, future.ID, undated.ID}
	for i, id := range deadlineOrder {
		if byDeadline[i].ID != id {
			t.Fatalf("deadline sort[%d] = %s (%s), want %s", i, byDeadline[i].ID, byDeadline[i].Title, id)
		}
	}
	// Created and priority sorts.
	byPriority, _, _ := st.ListTasks(ctx, TaskFilter{Sort: "priority", Now: day})
	if byPriority[0].Priority != "high" || byPriority[len(byPriority)-1].Priority != "low" {
		t.Fatalf("priority sort: %+v", byPriority)
	}
	// Pagination keeps total.
	page1, total2, _ := st.ListTasks(ctx, TaskFilter{Limit: 2, Offset: 1, Now: day})
	if total2 != 6 || len(page1) != 2 || page1[0].ID != inWindow.ID {
		t.Fatalf("pagination: total=%d %+v", total2, page1)
	}
	if _, _, err := st.ListTasks(ctx, TaskFilter{Status: "bogus"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid status err = %v", err)
	}
	if _, _, err := st.ListTasks(ctx, TaskFilter{Priority: "bogus"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid priority err = %v", err)
	}
}

func TestWatermarksMonotonicPerAccountTalker(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if wm, err := st.GetWatermark(ctx, "acct1", "talker1"); err != nil || wm != nil {
		t.Fatalf("initial watermark: %v %v", wm, err)
	}
	changed, err := st.AdvanceWatermark(ctx, "acct1", "talker1", 10, 1000)
	if err != nil || !changed {
		t.Fatalf("advance create: %v %v", changed, err)
	}
	// Lower values never roll back.
	changed, err = st.AdvanceWatermark(ctx, "acct1", "talker1", 5, 900)
	if err != nil || changed {
		t.Fatalf("rollback should not change: %v %v", changed, err)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", "talker1")
	if wm.LastSeq != 10 || wm.LastTS != 1000 {
		t.Fatalf("watermark rolled back: %+v", wm)
	}
	// A newer create_time advances lexicographically and adopts its own
	// sort_seq even when numerically lower than the previous seq.
	changed, _ = st.AdvanceWatermark(ctx, "acct1", "talker1", 7, 1100)
	if !changed {
		t.Fatal("higher ts should advance")
	}
	wm, _ = st.GetWatermark(ctx, "acct1", "talker1")
	if wm.LastSeq != 7 || wm.LastTS != 1100 {
		t.Fatalf("lexicographic advance wrong: %+v", wm)
	}
	// Same create_time with a lower/equal seq never rolls back.
	if changed, err := st.AdvanceWatermark(ctx, "acct1", "talker1", 6, 1100); err != nil || changed {
		t.Fatalf("same-ts lower seq must not advance: %v %v", changed, err)
	}
	// Older create_time with a higher seq never rolls back.
	if changed, err := st.AdvanceWatermark(ctx, "acct1", "talker1", 9999, 1099); err != nil || changed {
		t.Fatalf("older-ts higher seq must not advance: %v %v", changed, err)
	}
	wm, _ = st.GetWatermark(ctx, "acct1", "talker1")
	if wm.LastSeq != 7 || wm.LastTS != 1100 {
		t.Fatalf("watermark rolled back: %+v", wm)
	}
	// Independent talker and account.
	if _, err := st.AdvanceWatermark(ctx, "acct1", "talker2", 1, 50); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceWatermark(ctx, "acct2", "talker1", 2, 60); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListWatermarks(ctx, "acct1")
	if err != nil || len(list) != 2 || list[0].Talker != "talker1" || list[1].Talker != "talker2" {
		t.Fatalf("list watermarks: %+v %v", list, err)
	}
	// Zero/negative values do not create rows.
	if changed, err := st.AdvanceWatermark(ctx, "acct1", "zero", -5, -1); err != nil || changed {
		t.Fatalf("zero advance: %v %v", changed, err)
	}
	if wm, _ := st.GetWatermark(ctx, "acct1", "zero"); wm != nil {
		t.Fatalf("zero watermark created: %+v", wm)
	}
	if _, err := st.AdvanceWatermark(ctx, "", "talker", 1, 1); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty account err = %v", err)
	}
}

func TestWatermarkLexicographicRegression(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	// (ts=1000, seq=900) -> (ts=1100, seq=7) -> (ts=1100, seq=8)
	if changed, err := st.AdvanceWatermark(ctx, "acct1", "chat", 900, 1000); err != nil || !changed {
		t.Fatalf("advance 1: %v %v", changed, err)
	}
	wm, _ := st.GetWatermark(ctx, "acct1", "chat")
	if wm.LastSeq != 900 || wm.LastTS != 1000 {
		t.Fatalf("after advance 1: %+v", wm)
	}
	if changed, err := st.AdvanceWatermark(ctx, "acct1", "chat", 7, 1100); err != nil || !changed {
		t.Fatalf("advance 2 (newer ts, lower seq): %v %v", changed, err)
	}
	wm, _ = st.GetWatermark(ctx, "acct1", "chat")
	if wm.LastSeq != 7 || wm.LastTS != 1100 {
		t.Fatalf("after advance 2: %+v", wm)
	}
	if changed, err := st.AdvanceWatermark(ctx, "acct1", "chat", 8, 1100); err != nil || !changed {
		t.Fatalf("advance 3 (same ts, higher seq): %v %v", changed, err)
	}
	wm, _ = st.GetWatermark(ctx, "acct1", "chat")
	if wm.LastSeq != 8 || wm.LastTS != 1100 {
		t.Fatalf("after advance 3: %+v", wm)
	}
	// Replaying stale positions in any order must not move the watermark back.
	for _, stale := range []struct{ seq, ts int64 }{{900, 1000}, {8, 1100}, {7, 1100}, {5000, 1099}} {
		if changed, err := st.AdvanceWatermark(ctx, "acct1", "chat", stale.seq, stale.ts); err != nil || changed {
			t.Fatalf("stale %+v advanced: %v %v", stale, changed, err)
		}
	}
	wm, _ = st.GetWatermark(ctx, "acct1", "chat")
	if wm.LastSeq != 8 || wm.LastTS != 1100 {
		t.Fatalf("final watermark: %+v", wm)
	}
}

func TestDecryptStateStore(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	if got, err := st.GetDecryptState(ctx, "acct", "contact/contact.db"); err != nil || got != nil {
		t.Fatalf("initial state: %v %v", got, err)
	}
	state := wechat.DecryptState{
		Account: "acct", RelPath: "contact/contact.db",
		DBSize: 8192, DBMtimeNS: 123456, WALSize: 4096, WALMtimeNS: 654321,
		PlainPath: "/tmp/plain.db", PlainSize: 8192, Mode: "decrypted", UpdatedAt: 99,
	}
	if err := st.UpsertDecryptState(ctx, state); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetDecryptState(ctx, "acct", "contact/contact.db")
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.DBSize != 8192 || got.WALSize != 4096 || got.WALMtimeNS != 654321 || got.Mode != "decrypted" {
		t.Fatalf("state mismatch: %+v", got)
	}
	state.WALSize = 8192
	state.PlainSize = 12288
	if err := st.UpsertDecryptState(ctx, state); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListDecryptStates(ctx, "acct")
	if err != nil || len(list) != 1 || list[0].WALSize != 8192 || list[0].PlainSize != 12288 {
		t.Fatalf("upsert/list failed: %+v %v", list, err)
	}
	if err := st.UpsertDecryptState(ctx, wechat.DecryptState{Account: "", RelPath: "x"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid state err = %v", err)
	}
}

func TestSyncRunsLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Unix(1700000000, 0)
	st.now = func() time.Time { return now }
	run, err := st.CreateSyncRun(ctx, SyncRun{Mode: "rescan", LookbackHours: 3, StartedAt: now.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if !ulid.Valid(run.ID) || run.Status != "running" || run.Trigger != "manual" {
		t.Fatalf("created run: %+v", run)
	}
	now = now.Add(5 * time.Second)
	run.Status = "completed"
	run.FinishedAt = now.Unix()
	run.DurationMS = 5000
	run.Account = "acct"
	run.SessionsScanned = 3
	run.SessionsWithNew = 2
	run.SessionsFailed = 1
	run.TotalNewMessages = 10
	run.TasksCreated = 4
	run.TasksDeduplicated = 1
	run.LLMCalls = 2
	run.WatermarksAdvanced = 1
	run.Summary = "ok"
	if err := st.FinishSyncRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetSyncRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "completed" || got.TasksCreated != 4 || got.SessionsFailed != 1 || got.DurationMS != 5000 || got.Summary != "ok" {
		t.Fatalf("finished run mismatch: %+v", got)
	}
	// Second run for ordering and interrupted-run recovery.
	now = now.Add(time.Minute)
	run2, err := st.CreateSyncRun(ctx, SyncRun{Mode: "incremental", Trigger: "schedule", StartedAt: now.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListSyncRuns(ctx, 10)
	if err != nil || len(runs) != 2 || runs[0].ID != run2.ID {
		t.Fatalf("list runs: %+v %v", runs, err)
	}
	failedCount, err := st.FailInterruptedSyncRuns(ctx)
	if err != nil || failedCount != 1 {
		t.Fatalf("fail interrupted: %d %v", failedCount, err)
	}
	got2, _ := st.GetSyncRun(ctx, run2.ID)
	if got2.Status != "failed" {
		t.Fatalf("interrupted run status: %+v", got2)
	}
	if err := st.FinishSyncRun(ctx, SyncRun{ID: "missing"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finish missing err = %v", err)
	}
	if _, err := st.GetSyncRun(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing err = %v", err)
	}
}

func TestStoreConcurrentWritersAndReaders(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	const writers = 8
	const perWriter = 15
	var wg sync.WaitGroup
	errCh := make(chan error, writers*2)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				title := fmt.Sprintf("task-%d-%d", w, i)
				if _, err := st.CreateTask(ctx, Task{Title: title, Platform: "macos"}); err != nil {
					errCh <- err
					return
				}
				if _, err := st.AdvanceWatermark(ctx, "acct", fmt.Sprintf("talker-%d", w), int64(i+1), int64(i+1)*10); err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if _, _, err := st.ListTasks(ctx, TaskFilter{Limit: 10}); err != nil {
					errCh <- err
					return
				}
				if _, err := st.ListWatermarks(ctx, "acct"); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent operation failed: %v", err)
	}
	_, total, _ := st.ListTasks(ctx, TaskFilter{Limit: 500})
	if total != writers*perWriter {
		t.Fatalf("total tasks = %d, want %d", total, writers*perWriter)
	}
}

func TestBulkUpdateTasksAtomicTransitions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	mk := func(title string) Task {
		t.Helper()
		now := time.Unix(1798000000, 0)
		created, err := st.CreateTask(ctx, Task{Title: title, Status: "todo", Priority: "normal", CreatedAt: now.Unix(), UpdatedAt: now.Unix()})
		if err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		return created
	}
	a, b, c := mk("任务A"), mk("任务B"), mk("任务C")

	// Validation errors.
	if _, err := st.BulkUpdateTasks(ctx, []string{""}, "done"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty id err = %v", err)
	}
	if _, err := st.BulkUpdateTasks(ctx, []string{a.ID}, "bogus"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad action err = %v", err)
	}
	if _, err := st.BulkUpdateTasks(ctx, nil, "done"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty ids err = %v", err)
	}

	// done: deduplicated ids; missing ids ignored.
	n, err := st.BulkUpdateTasks(ctx, []string{a.ID, b.ID, a.ID, "missing"}, "done")
	if err != nil || n != 2 {
		t.Fatalf("bulk done: n=%d err=%v", n, err)
	}
	gotA, _ := st.GetTask(ctx, a.ID)
	gotB, _ := st.GetTask(ctx, b.ID)
	gotC, _ := st.GetTask(ctx, c.ID)
	if gotA.Status != "done" || gotA.CompletedAt <= 0 || gotB.Status != "done" || gotB.CompletedAt <= 0 {
		t.Fatalf("done tasks: A=%+v B=%+v", gotA, gotB)
	}
	if gotC.Status != "todo" || gotC.CompletedAt != 0 {
		t.Fatalf("C changed unexpectedly: %+v", gotC)
	}
	firstCompleted := gotA.CompletedAt
	// Idempotent done preserves original completed_at.
	if _, err := st.BulkUpdateTasks(ctx, []string{a.ID}, "done"); err != nil {
		t.Fatal(err)
	}
	gotA, _ = st.GetTask(ctx, a.ID)
	if gotA.CompletedAt != firstCompleted {
		t.Fatalf("completed_at changed on repeated done: %d -> %d", firstCompleted, gotA.CompletedAt)
	}

	// todo: clears completed_at.
	n, err = st.BulkUpdateTasks(ctx, []string{a.ID, b.ID}, "todo")
	if err != nil || n != 2 {
		t.Fatalf("bulk todo: n=%d err=%v", n, err)
	}
	gotA, _ = st.GetTask(ctx, a.ID)
	if gotA.Status != "todo" || gotA.CompletedAt != 0 {
		t.Fatalf("reopened A = %+v", gotA)
	}

	// delete.
	n, err = st.BulkUpdateTasks(ctx, []string{a.ID, c.ID, "missing"}, "delete")
	if err != nil || n != 2 {
		t.Fatalf("bulk delete: n=%d err=%v", n, err)
	}
	if _, err := st.GetTask(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("A not deleted: %v", err)
	}
	if _, err := st.GetTask(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("C not deleted: %v", err)
	}
	if gotB, _ = st.GetTask(ctx, b.ID); gotB == nil || gotB.Status != "todo" {
		t.Fatalf("B should remain: %+v", gotB)
	}
}
