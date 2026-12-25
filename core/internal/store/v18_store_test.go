package store

import (
	"context"
	"testing"
	"time"
)

func TestV18SessionCoverageMigrationAndState(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return now }

	// New columns exist with zero defaults.
	run, err := st.CreateSyncRun(ctx, SyncRun{Mode: "incremental", Trigger: "manual", Account: "acct1", StartedAt: now.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	if run.SessionsDeferred != 0 || run.SkippedVoiceMessages != 0 {
		t.Fatalf("new sync run fields = %+v", run)
	}
	if _, err := st.db.ExecContext(ctx, `SELECT sessions_deferred, skipped_voice_messages, last_error_code FROM sync_runs r JOIN session_sync_state s ON 1=0 LIMIT 0`); err != nil {
		t.Fatalf("migration columns missing: %v", err)
	}

	// Failures use bounded enum codes, exponential backoff 2m->5m->15m->30m->60m,
	// and preserve the earliest first-sync floor.
	wantDelays := []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute, 60 * time.Minute, 60 * time.Minute}
	start := now
	for i, want := range wantDelays {
		at := start.Add(time.Duration(i) * time.Minute)
		floor := start.Add(-3 * time.Hour).Unix()
		if i > 0 {
			floor -= int64(i * 60) // earlier floor must win
		}
		state, err := st.FailSessionSync(ctx, "acct1", "talkerA", "raw error /secret path", at, floor)
		if err != nil {
			t.Fatal(err)
		}
		if state.ConsecutiveFailures != i+1 {
			t.Fatalf("failures = %d, want %d", state.ConsecutiveFailures, i+1)
		}
		if got := time.Unix(state.NextRetryAt, 0).Sub(at); got != want {
			t.Fatalf("backoff[%d] = %v, want %v", i, got, want)
		}
		if state.LastErrorCode != SessionErrInternal {
			t.Fatalf("unbounded error code persisted: %q", state.LastErrorCode)
		}
	}
	state, err := st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if err != nil || state == nil {
		t.Fatalf("state = %+v err=%v", state, err)
	}
	if state.PendingFloorTS != start.Add(-3*time.Hour).Unix()-300 {
		t.Fatalf("pending floor not earliest: %d", state.PendingFloorTS)
	}
	// NormalizeSessionErrorCode maps known values and rejects arbitrary text.
	for raw, want := range map[string]string{
		"read_error": SessionErrRead, "llm_truncated": SessionErrLLMTruncated,
		"timeout": SessionErrTimeout, "cancelled": SessionErrCancelled, "bogus": SessionErrInternal,
	} {
		if got := NormalizeSessionErrorCode(raw); got != want {
			t.Fatalf("normalize(%q) = %q, want %q", raw, got, want)
		}
	}

	// Commit advances watermark atomically with state OK, clears deferral and
	// failure counters, and accumulates voice skips only on commit.
	changed, err := st.CommitSessionSync(ctx, "acct1", "talkerA", 10, now.Unix(), now, 2)
	if err != nil || !changed {
		t.Fatalf("commit = %v err=%v", changed, err)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state == nil || state.LastStatus != SessionStatusOK || state.ConsecutiveFailures != 0 ||
		state.DeferredSince != 0 || state.PendingFloorTS != 0 || state.SkippedVoiceCount != 2 {
		t.Fatalf("state after commit = %+v", state)
	}
	wm, err := st.GetWatermark(ctx, "acct1", "talkerA")
	if err != nil || wm == nil || wm.LastSeq != 10 || wm.LastTS != now.Unix() {
		t.Fatalf("watermark = %+v err=%v", wm, err)
	}
	changed, err = st.CommitSessionSync(ctx, "acct1", "talkerA", 9, now.Unix(), now, 1)
	if err != nil || changed {
		t.Fatalf("older commit changed=%v err=%v", changed, err)
	}
	state, _ = st.GetSessionSyncState(ctx, "acct1", "talkerA")
	if state.SkippedVoiceCount != 3 {
		t.Fatalf("voice accumulation = %d, want 3", state.SkippedVoiceCount)
	}
}

func TestV18MarkSessionsDeferredAndCoverageScoped(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	at1 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	at2 := at1.Add(10 * time.Minute)
	st.now = func() time.Time { return at1 }

	// Existing deferred row preserves its earliest deferred_since and floor.
	if err := st.MarkSessionsDeferred(ctx, "acct1", []SessionDeferral{{Talker: "t1", PendingFloorTS: 500}}, at1); err != nil {
		t.Fatal(err)
	}
	st.now = func() time.Time { return at2 }
	if err := st.MarkSessionsDeferred(ctx, "acct1", []SessionDeferral{{Talker: "t1", PendingFloorTS: 200}, {Talker: "t2", PendingFloorTS: 300}}, at2); err != nil {
		t.Fatal(err)
	}
	s1, _ := st.GetSessionSyncState(ctx, "acct1", "t1")
	if s1 == nil || s1.LastStatus != SessionStatusDeferred || s1.DeferredSince != at1.Unix() || s1.PendingFloorTS != 200 {
		t.Fatalf("t1 deferred state = %+v", s1)
	}
	s2, _ := st.GetSessionSyncState(ctx, "acct1", "t2")
	if s2 == nil || s2.DeferredSince != at2.Unix() || s2.PendingFloorTS != 300 {
		t.Fatalf("t2 deferred state = %+v", s2)
	}
	// One failed session and one other-account deferred session must not leak
	// into acct1 coverage.
	if _, err := st.FailSessionSync(ctx, "acct1", "t3", "read_error", at2, 0); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkSessionsDeferred(ctx, "acct2", []SessionDeferral{{Talker: "t4"}}, at2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CommitSessionSync(ctx, "acct1", "t2", 0, 0, at2, 4); err != nil {
		t.Fatal(err)
	}

	// Latest completed run for acct1 only; a newer failed/running run or other
	// account completed run is ignored.
	r1, err := st.CreateSyncRun(ctx, SyncRun{Mode: "incremental", Trigger: "manual", Account: "acct1", Status: "completed", StartedAt: at1.Unix(), SessionsDeferred: 2, SkippedVoiceMessages: 3})
	if err != nil {
		t.Fatal(err)
	}
	_ = st.FinishSyncRun(ctx, r1)
	if _, err := st.CreateSyncRun(ctx, SyncRun{Mode: "incremental", Trigger: "manual", Account: "acct1", Status: "completed", StartedAt: at2.Unix(), SessionsDeferred: 5, SkippedVoiceMessages: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSyncRun(ctx, SyncRun{Mode: "incremental", Trigger: "manual", Account: "acct1", Status: "failed", StartedAt: at2.Add(time.Minute).Unix(), SessionsDeferred: 99}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSyncRun(ctx, SyncRun{Mode: "incremental", Trigger: "manual", Account: "acct2", Status: "completed", StartedAt: at2.Add(2 * time.Minute).Unix(), SessionsDeferred: 88}); err != nil {
		t.Fatal(err)
	}

	// t1 remains deferred (t2 committed), t3 failed.
	cov, err := st.GetSyncCoverage(ctx, "acct1")
	if err != nil {
		t.Fatal(err)
	}
	if cov.DeferredSessions != 1 || cov.FailedSessions != 1 || cov.OldestDeferredAt != at1.Unix() ||
		cov.SkippedVoiceTotal != 4 || cov.LastRunSessionsDeferred != 5 || cov.LastRunSkippedVoice != 7 {
		t.Fatalf("coverage = %+v", cov)
	}
	got, err := st.GetSyncRun(ctx, r1.ID)
	if err != nil || got == nil || got.SessionsDeferred != 2 || got.SkippedVoiceMessages != 3 || got.Status != "completed" {
		t.Fatalf("get sync run = %+v err=%v", got, err)
	}
}

func TestV18ReconcileSessionDeferralsAtomicActions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	at1 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	at2 := at1.Add(10 * time.Minute)
	st.now = func() time.Time { return at1 }

	// Seed watermarks: reconciliation must never disturb session_watermarks.
	if _, err := st.AdvanceWatermark(ctx, "acct1", "deferred_keep", 12, 1700000000); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdvanceWatermark(ctx, "acct1", "suspended_keep", 7, 1700000100); err != nil {
		t.Fatal(err)
	}

	// Seed one previously-scanned deferred row with voice telemetry for both
	// proven-empty and suspended outcomes.
	for talker, voice := range map[string]int64{"proven_empty": 3, "suspended_keep": 2} {
		if _, err := st.CommitSessionSync(ctx, "acct1", talker, 0, 0, at1, int(voice)); err != nil {
			t.Fatal(err)
		}
		if err := st.MarkSessionsDeferred(ctx, "acct1", []SessionDeferral{{Talker: talker, PendingFloorTS: 800}}, at1); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MarkSessionsDeferred(ctx, "acct1", []SessionDeferral{
		{Talker: "deferred_keep", PendingFloorTS: 900},
		{Talker: "selected_keep", PendingFloorTS: 600},
	}, at1); err != nil {
		t.Fatal(err)
	}
	// Failed rows (consecutive_failures > 0) must never be cleared or reset by
	// deferral reconciliation.
	for talker, floor := range map[string]int64{"failed_proven": 400, "failed_suspended": 350, "failed_deferred": 350} {
		if _, err := st.FailSessionSync(ctx, "acct1", talker, SessionErrRead, at1, floor); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.MarkSessionsDeferred(ctx, "acct1", []SessionDeferral{
		{Talker: "failed_proven"}, {Talker: "failed_suspended"}, {Talker: "failed_deferred"},
	}, at1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FailSessionSync(ctx, "acct1", "failed_deferred", SessionErrRead, at1, 350); err != nil {
		t.Fatal(err)
	}
	// Another account's identically named rows must stay isolated.
	if err := st.MarkSessionsDeferred(ctx, "acct2", []SessionDeferral{
		{Talker: "deferred_keep", PendingFloorTS: 111},
		{Talker: "proven_empty", PendingFloorTS: 222},
		{Talker: "suspended_keep", PendingFloorTS: 333},
	}, at1); err != nil {
		t.Fatal(err)
	}
	// A third account seeds the cancellation rollback check.
	if err := st.MarkSessionsDeferred(ctx, "acct3", []SessionDeferral{{Talker: "c3_keep", PendingFloorTS: 10}}, at1); err != nil {
		t.Fatal(err)
	}

	if err := st.ReconcileSessionDeferrals(ctx, "acct1",
		[]SessionDeferral{
			{Talker: "deferred_keep", PendingFloorTS: 500},
			{Talker: "failed_deferred", PendingFloorTS: 999},
		},
		[]string{"proven_empty", "failed_proven"},
		[]string{"suspended_keep", "failed_suspended"},
		at2,
	); err != nil {
		t.Fatalf("ReconcileSessionDeferrals: %v", err)
	}

	get := func(account, talker string) *SessionSyncState {
		t.Helper()
		state, err := st.GetSessionSyncState(ctx, account, talker)
		if err != nil {
			t.Fatalf("get state %s/%s: %v", account, talker, err)
		}
		if state == nil {
			t.Fatalf("state %s/%s missing", account, talker)
		}
		return state
	}

	// Deferral upsert preserves earliest deferred_since and earliest floor.
	dk := get("acct1", "deferred_keep")
	if dk.LastStatus != SessionStatusDeferred || dk.DeferredSince != at1.Unix() || dk.PendingFloorTS != 500 {
		t.Fatalf("deferred_keep = %+v", dk)
	}
	// Failed deferral preserves failures and earliest floor, sets deferred_since
	// from the first deferral timestamp.
	fd := get("acct1", "failed_deferred")
	if fd.LastStatus != SessionStatusDeferred || fd.ConsecutiveFailures != 2 ||
		fd.PendingFloorTS != 350 || fd.DeferredSince != at2.Unix() {
		t.Fatalf("failed_deferred = %+v", fd)
	}
	// provenEmpty clears deferred status and pending floor but keeps scan time
	// and skipped voice accounting.
	pe := get("acct1", "proven_empty")
	if pe.LastStatus != SessionStatusOK || pe.DeferredSince != 0 || pe.PendingFloorTS != 0 ||
		pe.LastScannedAt != at1.Unix() || pe.SkippedVoiceCount != 3 {
		t.Fatalf("proven_empty = %+v", pe)
	}
	// suspended clears deferred status while preserving pending_floor_ts, scan
	// time and skipped voice accounting.
	sk := get("acct1", "suspended_keep")
	if sk.LastStatus != SessionStatusOK || sk.DeferredSince != 0 || sk.PendingFloorTS != 800 ||
		sk.LastScannedAt != at1.Unix() || sk.SkippedVoiceCount != 2 {
		t.Fatalf("suspended_keep = %+v", sk)
	}
	// Selected (not passed to reconcile) rows stay deferred and untouched.
	sel := get("acct1", "selected_keep")
	if sel.LastStatus != SessionStatusDeferred || sel.DeferredSince != at1.Unix() || sel.PendingFloorTS != 600 {
		t.Fatalf("selected_keep = %+v", sel)
	}
	// Rows with consecutive_failures > 0 are never cleared by provenEmpty or
	// suspended updates.
	fp := get("acct1", "failed_proven")
	if fp.LastStatus != SessionStatusDeferred || fp.ConsecutiveFailures != 1 || fp.PendingFloorTS != 400 || fp.DeferredSince != at1.Unix() {
		t.Fatalf("failed_proven mutated: %+v", fp)
	}
	fs := get("acct1", "failed_suspended")
	if fs.LastStatus != SessionStatusDeferred || fs.ConsecutiveFailures != 1 || fs.PendingFloorTS != 350 {
		t.Fatalf("failed_suspended mutated: %+v", fs)
	}
	// Watermarks for reconciled talkers stay byte-for-byte untouched.
	if wm, err := st.GetWatermark(ctx, "acct1", "deferred_keep"); err != nil || wm == nil ||
		wm.LastSeq != 12 || wm.LastTS != 1700000000 {
		t.Fatalf("deferred_keep watermark mutated: %+v err=%v", wm, err)
	}
	if wm, err := st.GetWatermark(ctx, "acct1", "suspended_keep"); err != nil || wm == nil ||
		wm.LastSeq != 7 || wm.LastTS != 1700000100 {
		t.Fatalf("suspended_keep watermark mutated: %+v err=%v", wm, err)
	}

	// Account isolation: acct2 same-named rows keep their own state.
	a2d := get("acct2", "deferred_keep")
	if a2d.LastStatus != SessionStatusDeferred || a2d.PendingFloorTS != 111 || a2d.DeferredSince != at1.Unix() {
		t.Fatalf("acct2 deferred_keep = %+v", a2d)
	}
	a2p := get("acct2", "proven_empty")
	if a2p.LastStatus != SessionStatusDeferred || a2p.PendingFloorTS != 222 {
		t.Fatalf("acct2 proven_empty mutated: %+v", a2p)
	}
	a2s := get("acct2", "suspended_keep")
	if a2s.LastStatus != SessionStatusDeferred || a2s.PendingFloorTS != 333 {
		t.Fatalf("acct2 suspended_keep mutated: %+v", a2s)
	}

	// Coverage matches reconciled healthy deferred rows only.
	cov, err := st.GetSyncCoverage(ctx, "acct1")
	if err != nil {
		t.Fatal(err)
	}
	if cov.DeferredSessions != 2 || cov.FailedSessions != 3 || cov.OldestDeferredAt != at1.Unix() {
		t.Fatalf("coverage after reconcile = %+v", cov)
	}

	// A canceled context rolls back the whole transaction with no partial
	// deferral inserts or clears.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := st.ReconcileSessionDeferrals(cctx, "acct3",
		[]SessionDeferral{{Talker: "c3_new", PendingFloorTS: 42}},
		[]string{"c3_keep"}, nil, at2); err == nil {
		t.Fatal("canceled reconcile unexpectedly succeeded")
	}
	c3 := get("acct3", "c3_keep")
	if c3.LastStatus != SessionStatusDeferred || c3.PendingFloorTS != 10 {
		t.Fatalf("canceled reconcile partially applied: %+v", c3)
	}
	if state, err := st.GetSessionSyncState(ctx, "acct3", "c3_new"); err != nil || state != nil {
		t.Fatalf("canceled reconcile inserted c3_new: state=%+v err=%v", state, err)
	}
}
