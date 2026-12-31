package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestV20OriginAnchorsPersistImmutableAndRevision(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	st.now = func() time.Time { return now }

	created, err := st.CreateTask(ctx, Task{
		Title: "群任务", SourceType: "wechat", SourceAccount: "acct", SourceTalker: "g@chatroom",
		SourceSeq: 12, SourceTime: 1700000012,
		OriginSourceSeq: 10, OriginSourceTime: 1700000010,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.OriginSourceSeq != 10 || created.OriginSourceTime != 1700000010 {
		t.Fatalf("origin not persisted: %+v", created)
	}
	rev0 := ComputeTaskRevision(created)
	if len(rev0) != 32 {
		t.Fatalf("revision len = %d (%q)", len(rev0), rev0)
	}
	// Computed projections never affect revision.
	withComputed := created
	withComputed.TaskRevision = "ignored"
	withComputed.SourceTalkerDisplayName = "display"
	withComputed.IsExpired = true
	if ComputeTaskRevision(withComputed) != rev0 {
		t.Fatal("computed fields affected revision")
	}
	// Progress update moves SourceSeq/Time but must never rebuild Origin*.
	updated, err := st.UpdateTaskWith(ctx, created.ID, func(task *Task) error {
		task.SourceSeq = 20
		task.SourceTime = 1700000020
		task.OriginSourceSeq = 999
		task.OriginSourceTime = 999
		task.Detail = "进展"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.OriginSourceSeq != 10 || updated.OriginSourceTime != 1700000010 {
		t.Fatalf("UpdateTaskWith overwrote origin: %+v", updated)
	}
	if updated.SourceSeq != 20 || updated.SourceTime != 1700000020 {
		t.Fatalf("source anchor not updated: %+v", updated)
	}
	if ComputeTaskRevision(updated) == rev0 {
		t.Fatal("revision did not change after persisted update")
	}
	// Validate negative origin fields.
	if _, err := st.CreateTask(ctx, Task{Title: "bad", OriginSourceSeq: -1}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("negative origin seq err = %v", err)
	}
	if _, err := st.CreateTask(ctx, Task{Title: "bad", OriginSourceTime: -1}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("negative origin time err = %v", err)
	}
	// Reload from DB.
	loaded, err := st.GetTask(ctx, created.ID)
	if err != nil || loaded.OriginSourceSeq != 10 || loaded.OriginSourceTime != 1700000010 || loaded.SourceSeq != 20 {
		t.Fatalf("loaded task = %+v err=%v", loaded, err)
	}
}

func TestV20DismissFeedbackStoreCRUDAndMaintenance(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := int64(1_800_000_000)
	st.now = func() time.Time { return time.Unix(now, 0) }
	insert := func(id, talker, name string, at int64) DismissFeedback {
		t.Helper()
		fb := DismissFeedback{
			ID: id, OperationID: "op-" + id, SourceTaskID: "task-" + id,
			SourceAccount: "acct", SourceTalker: talker, SourceTalkerName: name,
			SourceSeq: 1, SourceTime: at, TaskTitle: "标题 " + id, Reason: "原因 " + id,
			Scope: FeedbackScopeSameChat, ContextJSON: "[]", ContextStatus: FeedbackContextCaptured,
			ContextVersion: 1, CreatedAt: at, UpdatedAt: at, ExpiresAt: at + FeedbackExpirySeconds, Revision: 1,
		}
		if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
			return InsertDismissFeedbackTx(ctx, tx, fb)
		}); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
		return fb
	}
	fb1 := insert("fb1", "g1@chatroom", "群一", now)
	insert("fb2", "g1@chatroom", "群一", now+1)
	insert("fb3", "g2@chatroom", "群二", now+2)
	insert("fb-old", "g3@chatroom", "旧群", now-FeedbackExpirySeconds-1)

	got, err := st.GetDismissFeedback(ctx, "fb1", "acct", now)
	if err != nil || got.ID != "fb1" || got.Reason != "原因 fb1" {
		t.Fatalf("get fb1 = %+v err=%v", got, err)
	}
	if _, err := st.GetDismissFeedback(ctx, "fb1", "other", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-account get err = %v", err)
	}
	if _, err := st.GetDismissFeedback(ctx, "fb-old", "acct", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired get err = %v", err)
	}
	page, err := st.ListDismissFeedback(ctx, DismissFeedbackFilter{Account: "acct", Now: now, Limit: 1, Offset: 0})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 1 || page.Items[0].ID != "fb3" {
		t.Fatalf("page = %+v", page)
	}
	if len(page.Talks) != 2 {
		t.Fatalf("talks must include all valid groups despite limit: %+v", page.Talks)
	}
	if page.Talks[0].Talker != "g1@chatroom" || page.Talks[0].Count != 2 || page.Talks[0].TalkerName != "群一" {
		t.Fatalf("talk breakdown = %+v", page.Talks)
	}
	pageTalk, err := st.ListDismissFeedback(ctx, DismissFeedbackFilter{Account: "acct", Now: now, Limit: 50, Talker: "g1@chatroom"})
	if err != nil || pageTalk.Total != 2 || len(pageTalk.Items) != 2 || len(pageTalk.Talks) != 2 {
		t.Fatalf("talk filter page = %+v err=%v", pageTalk, err)
	}

	// Update reason refreshes updated_at/expires_at and increments revision.
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		updated, uerr := UpdateDismissFeedbackReasonTx(ctx, tx, "fb1", "acct", now+100, "新原因")
		if uerr != nil {
			return uerr
		}
		if updated.Revision != 2 || updated.UpdatedAt != now+100 || updated.ExpiresAt != now+100+FeedbackExpirySeconds {
			return fmt.Errorf("updated = %+v", updated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		_, derr := DeleteDismissFeedbackWithRevisionTx(ctx, tx, "fb1", "acct", now+101, 1)
		return derr
	}); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale delete err = %v", err)
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		_, derr := DeleteDismissFeedbackWithRevisionTx(ctx, tx, "fb1", "acct", now+101, 2)
		return derr
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetDismissFeedback(ctx, "fb1", "acct", now+101); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted feedback still visible: %v", err)
	}

	// Operation requires explicit feedback_id/revision.
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return InsertDismissOperationTx(ctx, tx, DismissOperation{
			ID: "op-bad", RequestID: "req-bad", TaskID: "t", SourceAccount: "acct",
			FeedbackID: "", FeedbackRevision: 1, State: DismissOperationCommitted,
			CreatedAt: now, UndoExpiresAt: now + 12,
		})
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty feedback_id insert err = %v", err)
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return InsertDismissOperationTx(ctx, tx, DismissOperation{
			ID: "op-bad2", RequestID: "req-bad2", TaskID: "t", SourceAccount: "acct",
			FeedbackID: "fb", FeedbackRevision: 0, State: DismissOperationCommitted,
			CreatedAt: now, UndoExpiresAt: now + 12,
		})
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("zero feedback_revision insert err = %v", err)
	}
	_ = fb1
}

func TestV20DismissMaintenanceExpiryCapsAndUndoProtection(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := int64(1_900_000_000)
	st.now = func() time.Time { return time.Unix(base, 0) }
	insert := func(id, talker string, updated int64, expires int64, op *DismissOperation) {
		t.Helper()
		if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
			fb := DismissFeedback{
				ID: id, OperationID: "op-" + id, SourceTaskID: "task-" + id,
				SourceAccount: "acct", SourceTalker: talker, SourceTalkerName: talker,
				SourceSeq: 1, SourceTime: updated, TaskTitle: "t-" + id, Reason: "r-" + id,
				Scope: FeedbackScopeSameChat, ContextJSON: "[]", ContextStatus: FeedbackContextCaptured,
				ContextVersion: 1, CreatedAt: updated, UpdatedAt: updated, ExpiresAt: expires, Revision: 1,
			}
			if err := InsertDismissFeedbackTx(ctx, tx, fb); err != nil {
				return err
			}
			if op != nil {
				return InsertDismissOperationTx(ctx, tx, *op)
			}
			return nil
		}); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	// 31 feedbacks in one talker; the oldest is protected by an active undo.
	protected := DismissOperation{
		ID: "op-protected", RequestID: "req-protected", TaskID: "task-p", SourceAccount: "acct",
		FeedbackID: "fb-protected", FeedbackRevision: 1, State: DismissOperationCommitted,
		TaskSnapshotJSON: "{}", ResultJSON: "{}", CreatedAt: base, UndoExpiresAt: base + 12,
	}
	insert("fb-protected", "g@chatroom", base-100, base+FeedbackExpirySeconds, &protected)
	for i := 1; i < 31; i++ {
		insert(fmt.Sprintf("fb-%02d", i), "g@chatroom", base+int64(i), base+FeedbackExpirySeconds, nil)
	}
	// Expired row is removed; over-cap oldest unprotected is trimmed while
	// protected row survives inside its undo window.
	insert("fb-expired", "g@chatroom", base+200, base-1, nil)
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return st.MaintainDismissDataTx(ctx, tx, base)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetDismissFeedback(ctx, "fb-expired", "acct", base); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired row survived: %v", err)
	}
	if _, err := st.GetDismissFeedback(ctx, "fb-protected", "acct", base); err != nil {
		t.Fatalf("protected row evicted inside undo window: %v", err)
	}
	// After the undo window closes, protection expires and cap trims it once a
	// newer row pushes the talker over the 30-item cap.
	insert("fb-extra", "g@chatroom", base+15, base+FeedbackExpirySeconds, nil)
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return st.MaintainDismissDataTx(ctx, tx, base+20)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetDismissFeedback(ctx, "fb-protected", "acct", base+20); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unprotected over-cap row survived: %v", err)
	}
	var activeCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismiss_feedback`).Scan(&activeCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != MaxFeedbackPerTalker {
		t.Fatalf("talker cap count = %d, want %d", activeCount, MaxFeedbackPerTalker)
	}
	// Snapshot clearing after undo expiry + physical receipt cleanup after 24h.
	if _, err := st.db.ExecContext(ctx, `UPDATE dismiss_operations SET undo_expires_at = ? WHERE id = ?`, base-1, "op-protected"); err != nil {
		t.Fatal(err)
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return st.MaintainDismissDataTx(ctx, tx, base+30)
	}); err != nil {
		t.Fatal(err)
	}
	var snapshot string
	if err := st.db.QueryRowContext(ctx, `SELECT task_snapshot_json FROM dismiss_operations WHERE id = ?`, "op-protected").Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot != "" {
		t.Fatalf("expired snapshot not cleared: %q", snapshot)
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return st.MaintainDismissDataTx(ctx, tx, base+30+DismissOperationReceiptTTL)
	}); err != nil {
		t.Fatal(err)
	}
	var opCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismiss_operations`).Scan(&opCount); err != nil {
		t.Fatal(err)
	}
	if opCount != 0 {
		t.Fatalf("expired operation receipt survived 24h: %d", opCount)
	}
}

func TestV20TaskSnapshotRoundTrip(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	st := openTestStore(t)
	st.now = func() time.Time { return now }
	ctx := context.Background()
	task, err := st.CreateTask(ctx, Task{
		Title: "原始", Detail: "详情", Status: "done", Priority: "high", Platform: "macos",
		SourceType: "wechat", SourceAccount: "acct", SourceTalker: "g@chatroom", SourceTalkerName: "群",
		SourceSeq: 9, SourceTime: 100, OriginSourceSeq: 8, OriginSourceTime: 90,
		Deadline: "2026-12-25", DeadlineAt: 200, DeadlineDate: "2026-12-25", DeadlineTime: "18:00",
		LeadDays: 3, LeadCategory: "registration", EarlyStartDate: "2026-12-22",
		DedupHash: "hash", CreatedAt: 50, UpdatedAt: 60, CompletedAt: 70,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := MarshalTaskSnapshot(task)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseTaskSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	if ComputeTaskRevision(back) != ComputeTaskRevision(task) {
		t.Fatalf("snapshot roundtrip mismatch:\n%+v\n%+v", task, back)
	}
	if back.OriginSourceSeq != 8 || back.OriginSourceTime != 90 || back.CompletedAt != 70 {
		t.Fatalf("snapshot lost origin/completed: %+v", back)
	}
}

func TestV20ReviewRecaptureContextRenewsExpiry(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	base := int64(1_950_000_000)
	st.now = func() time.Time { return time.Unix(base, 0) }
	fb := DismissFeedback{
		ID: "fb-recapture-expiry", OperationID: "op-recapture-expiry", SourceTaskID: "task-recapture-expiry",
		SourceAccount: "acct", SourceTalker: "g@chatroom", SourceTalkerName: "群",
		SourceSeq: 1, SourceTime: base, TaskTitle: "标题", Reason: "原因",
		Scope: FeedbackScopeSameChat, ContextJSON: "[]", ContextStatus: FeedbackContextUnavailable,
		ContextVersion: 1, CreatedAt: base, UpdatedAt: base, ExpiresAt: base + 10, Revision: 1,
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return InsertDismissFeedbackTx(ctx, tx, fb)
	}); err != nil {
		t.Fatal(err)
	}
	newNow := base + 8
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		updated, err := UpdateDismissFeedbackContextTx(ctx, tx, fb.ID, "acct", newNow,
			`[{"role":"other_1","sender":"other_1","content":"正文"}]`, FeedbackContextCaptured)
		if err != nil {
			return err
		}
		if updated.ExpiresAt != newNow+FeedbackExpirySeconds {
			t.Fatalf("recapture expiry = %d want %d", updated.ExpiresAt, newNow+FeedbackExpirySeconds)
		}
		if updated.Revision != 2 || updated.UpdatedAt != newNow {
			t.Fatalf("recapture metadata = %+v", updated)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Still visible after the original would-be expiry at base+11 because the
	// recapture renewed the 180-day retention window.
	if _, err := st.GetDismissFeedback(ctx, fb.ID, "acct", base+20); err != nil {
		t.Fatalf("recaptured feedback expired early: %v", err)
	}
}
