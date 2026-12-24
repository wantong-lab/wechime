package store

import (
	"context"
	"strings"
	"testing"

	"wx-todo-studio/core/internal/wechat"
)

func TestV17TaskScrubBeforeValidationAndStorage(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir()+"/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	secretKey := "sk-" + strings.Repeat("a", 510)
	nearLimit := secretKey + " 续期堡垒机"
	if len(nearLimit) <= 500 {
		t.Fatalf("fixture raw title len = %d, want >500 before scrub", len(nearLimit))
	}
	created, err := st.CreateTask(ctx, Task{
		Title: nearLimit, Detail: "token Bearer abcdefghijklmnopqrstuvwxyz", Deadline: "sk-" + strings.Repeat("b", 32),
	})
	if err != nil {
		t.Fatalf("scrub-before-length CreateTask failed: %v", err)
	}
	if strings.Contains(created.Title, secretKey) || strings.Contains(created.Detail, "abcdefghijklmnopqrstuvwxyz") ||
		strings.Contains(created.Deadline, strings.Repeat("b", 32)) {
		t.Fatalf("raw secret persisted: %+v", created)
	}
	if !strings.Contains(created.Title, "sk-[REDACTED]") || !strings.Contains(created.Detail, "Bearer [REDACTED]") ||
		!strings.Contains(created.Deadline, "sk-[REDACTED]") {
		t.Fatalf("scrub markers missing: %+v", created)
	}
	got, err := st.GetTask(ctx, created.ID)
	if err != nil || got.Title != created.Title || got.Detail != created.Detail || got.Deadline != created.Deadline {
		t.Fatalf("stored task mismatch: %+v %v", got, err)
	}

	// Update path scrubs too before validation/storage.
	newTitle := "sk-" + strings.Repeat("c", 510) + " 更新"
	updated, err := st.UpdateTaskWith(ctx, created.ID, func(task *Task) error {
		task.Title = newTitle
		task.Detail = "Bearer zzzzzzzzzzzzzzzzzz"
		task.Deadline = "sk-" + strings.Repeat("d", 24)
		return nil
	})
	if err != nil {
		t.Fatalf("scrub-before-length UpdateTask failed: %v", err)
	}
	if strings.Contains(updated.Title, strings.Repeat("c", 510)) ||
		strings.Contains(updated.Detail, "zzzzzzzzzzzzzzzzzzzz") ||
		strings.Contains(updated.Deadline, strings.Repeat("d", 24)) {
		t.Fatalf("update leaked secret: %+v", updated)
	}
	if !strings.Contains(updated.Title, "sk-[REDACTED]") || !strings.Contains(updated.Detail, "Bearer [REDACTED]") {
		t.Fatalf("update scrub markers missing: %+v", updated)
	}
}

func TestV17DeleteDecryptStateIdempotent(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir()+"/app.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	state := wechat.DecryptState{
		Account: "acct1", RelPath: "message/message_4.db", DBSize: 100, DBMtimeNS: 200,
		WALSize: 0, WALMtimeNS: 0, PlainPath: "/tmp/plain.db", PlainSize: 100, Mode: "truncated", UpdatedAt: 123,
	}
	if err := st.UpsertDecryptState(ctx, state); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetDecryptState(ctx, "acct1", state.RelPath); err != nil || got == nil || got.Mode != "truncated" {
		t.Fatalf("stored decrypt state = %+v err=%v", got, err)
	}
	if err := st.DeleteDecryptState(ctx, "acct1", state.RelPath); err != nil {
		t.Fatalf("DeleteDecryptState: %v", err)
	}
	if got, err := st.GetDecryptState(ctx, "acct1", state.RelPath); err != nil || got != nil {
		t.Fatalf("state survived delete: %+v err=%v", got, err)
	}
	// Idempotent when absent.
	if err := st.DeleteDecryptState(ctx, "acct1", state.RelPath); err != nil {
		t.Fatalf("second DeleteDecryptState: %v", err)
	}
	if err := st.DeleteDecryptState(ctx, "", state.RelPath); err == nil {
		t.Fatal("expected validation error for empty account")
	}
}
