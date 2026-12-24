package store

import (
	"context"
	"testing"
	"time"
)

func TestV181VisionUnsupportedStoreState(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return now }

	for raw, want := range map[string]string{
		"vision_unsupported":   SessionErrVisionUnsupported,
		" VISION_UNSUPPORTED ": SessionErrVisionUnsupported,
		"vision":               SessionErrVisionUnsupported,
	} {
		if got := NormalizeSessionErrorCode(raw); got != want {
			t.Fatalf("normalize(%q) = %q, want %q", raw, got, want)
		}
	}

	state, err := st.FailSessionSync(ctx, "acct1", "talkerA", SessionErrVisionUnsupported, now, 0)
	if err != nil {
		t.Fatal(err)
	}
	if state.LastErrorCode != SessionErrVisionUnsupported || state.LastStatus != SessionStatusFailed || state.ConsecutiveFailures != 1 {
		t.Fatalf("fail state = %+v", state)
	}
	got, err := st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if err != nil || got == nil || got.LastErrorCode != SessionErrVisionUnsupported {
		t.Fatalf("session state = %+v err=%v", got, err)
	}

	// SyncRun persists the bounded error_code and derives vision_unsupported.
	run, err := st.CreateSyncRun(ctx, SyncRun{
		Mode: "incremental", Trigger: "manual", Account: "acct1", Status: "running",
		StartedAt: now.Unix(), Error: "vision_unsupported: hint", ErrorCode: SessionErrVisionUnsupported,
	})
	if err != nil {
		t.Fatal(err)
	}
	if run.ErrorCode != SessionErrVisionUnsupported || !run.VisionUnsupported {
		t.Fatalf("created run = %+v", run)
	}
	if err := st.FinishSyncRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.GetSyncRun(ctx, run.ID)
	if err != nil || loaded == nil {
		t.Fatalf("get run = %+v err=%v", loaded, err)
	}
	if loaded.ErrorCode != SessionErrVisionUnsupported || !loaded.VisionUnsupported ||
		loaded.Error != "vision_unsupported: hint" {
		t.Fatalf("loaded run = %+v", loaded)
	}

	// Arbitrary codes are rejected back to the bounded empty enum.
	bogus, err := st.CreateSyncRun(ctx, SyncRun{
		Mode: "incremental", Trigger: "manual", Account: "acct1", StartedAt: now.Unix(),
		ErrorCode: "arbitrary_secret_path",
	})
	if err != nil {
		t.Fatal(err)
	}
	if bogus.ErrorCode != "" || bogus.VisionUnsupported {
		t.Fatalf("bogus run code persisted: %+v", bogus)
	}
	if err := st.FinishSyncRun(ctx, bogus); err != nil {
		t.Fatal(err)
	}
	loadedBogus, err := st.GetSyncRun(ctx, bogus.ID)
	if err != nil || loadedBogus.ErrorCode != "" || loadedBogus.VisionUnsupported {
		t.Fatalf("loaded bogus run = %+v err=%v", loadedBogus, err)
	}
}
