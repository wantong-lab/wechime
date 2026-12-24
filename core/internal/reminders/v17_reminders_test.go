package reminders

import (
	"context"
	"fmt"
	"testing"
	"time"

	"wx-todo-studio/core/internal/store"
)

func TestV17ReminderBudgetCountsOnlyRealOperations(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	syn.Now = func() time.Time { return fixedNow }
	ctx := context.Background()
	const list = "测试清单"

	// 100 already-linked tasks that are unchanged (skips) sort first by their
	// earlier deadline, then 105 new tasks. Skips must not consume the
	// 100-operation batch budget, so 100 new tasks are still created.
	for i := 0; i < 100; i++ {
		title := fmt.Sprintf("已同步任务-%03d", i)
		task, err := st.CreateTask(ctx, store.Task{
			Title:        title,
			Status:       "todo",
			Priority:     "normal",
			Platform:     "macos",
			SourceType:   "manual",
			DeadlineDate: "2026-12-24",
			CreatedAt:    fixedNow.Unix(),
			UpdatedAt:    fixedNow.Unix(),
		})
		if err != nil {
			t.Fatal(err)
		}
		hash := reminderContentHash(title, "", 0, "normal", list)
		if err := st.UpsertReminderLink(ctx, store.ReminderLink{
			TaskID:     task.ID,
			ReminderID: "x-apple-reminder://unchanged",
			ListName:   list,
			LastStatus: "todo",
			LastHash:   hash,
			UpdatedAt:  fixedNow.Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 105; i++ {
		if _, err := st.CreateTask(ctx, store.Task{
			Title:        fmt.Sprintf("新增任务-%03d", i),
			Status:       "todo",
			Priority:     "normal",
			Platform:     "macos",
			SourceType:   "manual",
			DeadlineDate: fmt.Sprintf("2027-01-%02d", 15+i/10),
			CreatedAt:    fixedNow.Unix(),
			UpdatedAt:    fixedNow.Unix(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	report, err := syn.Sync(ctx, list, nil)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if report.Created != 100 || report.Updated != 0 || report.Completed != 0 || report.Skipped != 105 {
		t.Fatalf("report = %+v, want Created=100 Skipped=105 (100 unchanged + 5 over cap)", report)
	}
	if creates := runner.callsWith(createReminderScript); len(creates) != 100 {
		t.Fatalf("create calls = %d, want 100", len(creates))
	}
	if updates := runner.callsWith(updateReminderScript); len(updates) != 0 {
		t.Fatalf("unchanged linked tasks triggered %d updates", len(updates))
	}
}

func TestV17ReminderReloadsTasksInsideMutexForOrphans(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	syn.Now = func() time.Time { return fixedNow }
	ctx := context.Background()
	const list = "测试清单"

	taskA, err := st.CreateTask(ctx, store.Task{Title: "将被删除的任务", Status: "todo", Priority: "normal", Platform: "macos", SourceType: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := st.CreateTask(ctx, store.Task{Title: "已完成的旧任务", Status: "todo", Priority: "normal", Platform: "macos", SourceType: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	// Initial sync creates two linked reminders.
	report, err := syn.Sync(ctx, list, []store.Task{taskA, taskB})
	if err != nil || report.Created != 2 {
		t.Fatalf("initial Sync report=%+v err=%v", report, err)
	}
	linkA := linkFor(t, st, taskA.ID)
	linkB := linkFor(t, st, taskB.ID)

	// Stale caller snapshot still claims both tasks are active.
	stale := []store.Task{
		{ID: taskA.ID, Title: taskA.Title, Status: "todo", Priority: "normal"},
		{ID: taskB.ID, Title: taskB.Title, Status: "todo", Priority: "normal"},
	}
	// Authoritative store changed while the caller held the stale snapshot:
	// A is deleted, B is done. Reloading inside the sync mutex must complete
	// both existing reminders despite the stale active snapshot.
	if err := st.DeleteTask(ctx, taskA.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateTaskWith(ctx, taskB.ID, func(task *store.Task) error {
		task.Status = "done"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	report, err = syn.Sync(ctx, list, stale)
	if err != nil {
		t.Fatalf("orphan Sync: %v", err)
	}
	if report.Created != 0 || report.Updated != 0 || report.Completed != 2 {
		t.Fatalf("orphan report = %+v, want Completed=2", report)
	}
	completes := runner.callsWith(completeReminderScript)
	if len(completes) != 2 {
		t.Fatalf("complete calls = %d, want 2", len(completes))
	}
	if rem := runner.reminders[linkA.ReminderID]; rem == nil || !rem.completed {
		t.Fatalf("deleted task reminder not completed: %+v", rem)
	}
	if rem := runner.reminders[linkB.ReminderID]; rem == nil || !rem.completed {
		t.Fatalf("done task reminder not completed: %+v", rem)
	}
	if got := linkFor(t, st, taskA.ID); got.LastStatus != "done" {
		t.Fatalf("link A status = %+v", got)
	}
	if got := linkFor(t, st, taskB.ID); got.LastStatus != "done" {
		t.Fatalf("link B status = %+v", got)
	}
}
