package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestV19PreservePendingFloorsLowersFloorAndPreservesFields(t *testing.T) {
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	// Seed a row with skipped voice accounting and a failure/backoff state.
	if _, err := st.CommitSessionSync(ctx, "acct", "talker", 1, 100, now, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FailSessionSync(ctx, "acct", "talker", SessionErrLLM, now.Add(time.Minute), 800); err != nil {
		t.Fatal(err)
	}
	before, err := st.GetSessionSyncState(ctx, "acct", "talker")
	if err != nil || before == nil {
		t.Fatalf("before state = %+v err=%v", before, err)
	}
	if before.ConsecutiveFailures != 1 || before.SkippedVoiceCount != 2 || before.PendingFloorTS != 800 || before.LastStatus != SessionStatusFailed {
		t.Fatalf("seed state = %+v", before)
	}

	// Preserve only lowers the floor and keeps status/backoff/voice accounting.
	if err := st.PreservePendingFloors(ctx, "acct", []SessionDeferral{{Talker: "talker", PendingFloorTS: 400}}, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	after, err := st.GetSessionSyncState(ctx, "acct", "talker")
	if err != nil || after == nil {
		t.Fatalf("after state = %+v err=%v", after, err)
	}
	if after.PendingFloorTS != 400 {
		t.Fatalf("pending floor = %d, want 400", after.PendingFloorTS)
	}
	if after.LastStatus != SessionStatusFailed || after.ConsecutiveFailures != 1 ||
		after.NextRetryAt != before.NextRetryAt || after.LastErrorCode != SessionErrLLM ||
		after.SkippedVoiceCount != 2 || after.LastScannedAt != before.LastScannedAt {
		t.Fatalf("preserve clobbered fields: before=%+v after=%+v", before, after)
	}

	// A newer floor never raises the existing earlier pending floor.
	if err := st.PreservePendingFloors(ctx, "acct", []SessionDeferral{{Talker: "talker", PendingFloorTS: 900}}, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	raised, _ := st.GetSessionSyncState(ctx, "acct", "talker")
	if raised == nil || raised.PendingFloorTS != 400 {
		t.Fatalf("floor raised unexpectedly: %+v", raised)
	}

	// New watermark-less session gets a bounded OK row carrying the floor.
	if err := st.PreservePendingFloors(ctx, "acct", []SessionDeferral{{Talker: "new_talker", PendingFloorTS: 1234}}, now.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	created, err := st.GetSessionSyncState(ctx, "acct", "new_talker")
	if err != nil || created == nil {
		t.Fatalf("new state = %+v err=%v", created, err)
	}
	if created.PendingFloorTS != 1234 || created.LastStatus != SessionStatusOK || created.ConsecutiveFailures != 0 {
		t.Fatalf("new state = %+v", created)
	}
}
