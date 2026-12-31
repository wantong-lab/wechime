package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func TestV20FinalWriteTxDeferredFKCommitFailureRollsBackCleanly(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	// Pin one connection so a leaked open transaction on the connection pool
	// would immediately poison the next read/transaction.
	st.db.SetMaxOpenConns(1)

	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		stmts := []string{
			`CREATE TABLE fk_guard_target (id TEXT PRIMARY KEY)`,
			`CREATE TABLE fk_guard_child (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				target_id TEXT NOT NULL REFERENCES fk_guard_target(id) DEFERRABLE INITIALLY DEFERRED
			)`,
			`CREATE TRIGGER fail_feedback_commit AFTER INSERT ON dismiss_feedback
			 BEGIN
			   INSERT INTO fk_guard_child(target_id) VALUES ('missing-target');
			 END`,
		}
		for _, stmt := range stmts {
			if _, err := tx.Exec(stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("create deferred FK fixture: %v", err)
	}

	fb := DismissFeedback{
		ID: "fb-commit-fail", OperationID: "op-commit-fail", SourceTaskID: "task-commit-fail",
		SourceAccount: "acct_test", SourceTalker: "group_test@chatroom", SourceTalkerName: "测试群",
		SourceSeq: 1, SourceTime: 1700000000, TaskTitle: "标题", Reason: "原因",
		Scope: FeedbackScopeSameChat, ContextJSON: "[]", ContextStatus: FeedbackContextCaptured,
		ContextVersion: 1, CreatedAt: 1700000000, UpdatedAt: 1700000000,
		ExpiresAt: 1700000000 + FeedbackExpirySeconds, Revision: 1,
	}
	err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return InsertDismissFeedbackTx(ctx, tx, fb)
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("commit failure err = %v, want deferred FK error", err)
	}
	// Failed transaction must not leave uncommitted rows on the pinned connection.
	var count int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismiss_feedback`).Scan(&count); err != nil {
		t.Fatalf("read after failed commit: %v", err)
	}
	if count != 0 {
		t.Fatalf("failed commit leaked %d dismiss_feedback rows", count)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fk_guard_child`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed commit leaked fk_guard_child rows=%d err=%v", count, err)
	}
	// The pinned connection must be usable for a fresh transaction/read.
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO fk_guard_target(id) VALUES ('ok-target')`)
		return err
	}); err != nil {
		t.Fatalf("next write tx after failed commit: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fk_guard_target`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("next write result count=%d err=%v", count, err)
	}
	// Remove the trigger: retrying the same feedback insert must succeed cleanly.
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER fail_feedback_commit`)
		return err
	}); err != nil {
		t.Fatalf("drop trigger: %v", err)
	}
	if err := st.WithWriteTx(ctx, func(tx *sql.Tx) error {
		return InsertDismissFeedbackTx(ctx, tx, fb)
	}); err != nil {
		t.Fatalf("retry insert after trigger removed: %v", err)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismiss_feedback WHERE id = ?`, fb.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("retry feedback count=%d err=%v", count, err)
	}
}
