package reminders

import (
	"context"
	"sync"
	"testing"
	"time"

	"wx-todo-studio/core/internal/store"
)

func TestV20SyncReopensReminderRestoredDuringCompleteGap(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Unix(1798020000, 0)
	syn.Now = func() time.Time { return fixedNow }
	ctx := context.Background()
	const listName = "工作待办"
	const taskID = "task-restore-gap"
	task := store.Task{
		ID: taskID, Title: "撤销间隙恢复任务", Detail: "原始详情", Status: "todo",
		Priority: "high", DeadlineAt: fixedNow.Unix() + 3600,
	}
	if _, err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if report, err := syn.Sync(ctx, listName, []store.Task{task}); err != nil || !report.OK || report.Created != 1 {
		t.Fatalf("initial sync: report=%+v err=%v", report, err)
	}
	link := linkFor(t, st, taskID)
	if link.LastStatus != "todo" || link.ReminderID == "" {
		t.Fatalf("initial link = %+v", link)
	}
	// Task is dismissed while the sync pass runs; completeReminder is in flight
	// when the user undoes and the exact same task ID becomes active again.
	if err := st.DeleteTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	restored := false
	runner.onComplete = func() {
		once.Do(func() {
			again := task
			again.Title = "撤销间隙恢复任务（已恢复）"
			again.Status = "todo"
			if _, err := st.CreateTask(ctx, again); err != nil {
				t.Errorf("restore task in complete gap: %v", err)
				return
			}
			restored = true
		})
	}
	report, err := syn.Sync(ctx, listName, nil)
	if err != nil || !report.OK {
		t.Fatalf("gap sync: report=%+v err=%v", report, err)
	}
	if !restored {
		t.Fatal("complete hook did not run")
	}
	completes := runner.callsWith(completeReminderScript)
	if len(completes) != 1 {
		t.Fatalf("complete calls = %d", len(completes))
	}
	updates := runner.callsWith(updateReminderScript)
	if len(updates) != 1 {
		t.Fatalf("expected one reopen update call, updates=%+v", updates)
	}
	reopen := updates[len(updates)-1]
	if reopen.args[0] != listName || reopen.args[1] != link.ReminderID || reopen.args[2] != "撤销间隙恢复任务（已恢复）" {
		t.Fatalf("reopen update args = %+v", reopen.args)
	}
	runner.mu.Lock()
	rem := runner.reminders[link.ReminderID]
	completed := rem != nil && rem.completed
	runner.mu.Unlock()
	if rem == nil || completed {
		t.Fatalf("reminder not reopened: %+v", rem)
	}
	after := linkFor(t, st, taskID)
	if after.LastStatus != "todo" || after.LastHash == "" || after.LastHash == link.LastHash {
		t.Fatalf("link after reopen = %+v (old hash=%s)", after, link.LastHash)
	}
	if live, err := st.GetTask(ctx, taskID); err != nil || live.Title != "撤销间隙恢复任务（已恢复）" {
		t.Fatalf("restored task = %+v err=%v", live, err)
	}
}

func TestV20SyncDoesNotReopenWhenTaskRestoredDoneOrDeletedAgain(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Unix(1798020000, 0)
	syn.Now = func() time.Time { return fixedNow }
	ctx := context.Background()
	const listName = "工作待办"
	const taskID = "task-gap-done"
	task := store.Task{ID: taskID, Title: "任务", Status: "todo", Priority: "normal", DeadlineAt: fixedNow.Unix() + 60}
	if _, err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := syn.Sync(ctx, listName, []store.Task{task}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	runner.onComplete = func() {
		// Restored but already completed: stays done, no reopen.
		again := task
		again.Status = "done"
		if _, err := st.CreateTask(ctx, again); err != nil {
			t.Errorf("restore done task: %v", err)
		}
	}
	report, err := syn.Sync(ctx, listName, nil)
	if err != nil || !report.OK || report.Completed != 1 {
		t.Fatalf("gap sync done restore: report=%+v err=%v", report, err)
	}
	if n := len(runner.callsWith(updateReminderScript)); n != 0 {
		t.Fatalf("unexpected reopen update calls: %d", n)
	}
	if link := linkFor(t, st, taskID); link.LastStatus != "done" {
		t.Fatalf("link status = %q want done", link.LastStatus)
	}
}

func TestV20ReviewReopenFailureReportsErrorAndSeparateCounts(t *testing.T) {
	st := openReminderStore(t)
	runner := newFakeRunner()
	syn := NewSyncer(st, runner)
	fixedNow := time.Unix(1798020000, 0)
	syn.Now = func() time.Time { return fixedNow }
	ctx := context.Background()
	const listName = "工作待办"
	const taskID = "task-reopen-fail"
	task := store.Task{ID: taskID, Title: "重开失败任务", Detail: "原始详情", Status: "todo", Priority: "normal"}
	if _, err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if report, err := syn.Sync(ctx, listName, []store.Task{task}); err != nil || !report.OK || report.Created != 1 {
		t.Fatalf("initial sync: report=%+v err=%v", report, err)
	}
	link := linkFor(t, st, taskID)
	if err := st.DeleteTask(ctx, taskID); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	runner.onComplete = func() {
		once.Do(func() {
			again := task
			again.Status = "todo"
			if _, err := st.CreateTask(ctx, again); err != nil {
				t.Errorf("restore task: %v", err)
			}
		})
	}
	runner.mu.Lock()
	runner.updateErr = context.DeadlineExceeded
	runner.mu.Unlock()
	report, err := syn.Sync(ctx, listName, nil)
	if err != nil {
		t.Fatalf("gap sync fatal err unexpected: %v", err)
	}
	if report.OK {
		t.Fatalf("reopen failure still reported OK=true: %+v", report)
	}
	if report.Completed != 1 || report.Updated != 0 {
		t.Fatalf("state changes not counted separately: %+v", report)
	}
	if len(report.Errors) == 0 {
		t.Fatalf("reopen failure missing error entry: %+v", report)
	}
	if after := linkFor(t, st, taskID); after.LastStatus != "done" {
		t.Fatalf("link after reopen failure = %+v", after)
	}
	runner.mu.Lock()
	rem := runner.reminders[link.ReminderID]
	runner.mu.Unlock()
	if rem == nil || !rem.completed {
		t.Fatalf("reminder should remain completed after failed reopen: %+v", rem)
	}
	// Next sync retries the reopen because the active task still has a done link.
	runner.mu.Lock()
	runner.updateErr = nil
	runner.onComplete = nil
	runner.mu.Unlock()
	report2, err := syn.Sync(ctx, listName, nil)
	if err != nil || !report2.OK || report2.Updated != 1 {
		t.Fatalf("recovery sync: report=%+v err=%v", report2, err)
	}
	if after := linkFor(t, st, taskID); after.LastStatus != "todo" {
		t.Fatalf("link after recovery sync = %+v", after)
	}
}
