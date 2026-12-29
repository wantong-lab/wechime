package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Bounded session_sync_state.last_status values.
const (
	SessionStatusOK       = "ok"
	SessionStatusFailed   = "failed"
	SessionStatusDeferred = "deferred"
)

// Bounded session_sync_state.last_error_code values. Raw error strings (which
// may contain paths, wxids or upstream payloads) are NEVER persisted.
const (
	SessionErrNone              = ""
	SessionErrRead              = "read_error"
	SessionErrLLM               = "llm_error"
	SessionErrLLMTruncated      = "llm_truncated"
	SessionErrVisionUnsupported = "vision_unsupported"
	SessionErrDecrypt           = "decrypt_error"
	SessionErrTimeout           = "timeout"
	SessionErrCancelled         = "cancelled"
	SessionErrStore             = "store_error"
	SessionErrInternal          = "internal_error"
)

// SessionSyncState mirrors one session_sync_state row.
type SessionSyncState struct {
	Account             string `json:"account"`
	Talker              string `json:"talker"`
	LastScannedAt       int64  `json:"last_scanned_at"`
	LastStatus          string `json:"last_status"`
	DeferredSince       int64  `json:"deferred_since"`
	PendingFloorTS      int64  `json:"pending_floor_ts"`
	ConsecutiveFailures int    `json:"consecutive_failures"`
	NextRetryAt         int64  `json:"next_retry_at"`
	LastErrorCode       string `json:"last_error_code"`
	SkippedVoiceCount   int64  `json:"skipped_voice_count"`
	UpdatedAt           int64  `json:"updated_at"`
}

// SessionDeferral describes one active session left unscanned by max_sessions.
type SessionDeferral struct {
	Talker         string
	PendingFloorTS int64
}

// NormalizeSessionErrorCode maps any input to the bounded enum set.
func NormalizeSessionErrorCode(code string) string {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case SessionErrNone, "ok", "none":
		return SessionErrNone
	case SessionErrRead, "read", "load_error":
		return SessionErrRead
	case SessionErrLLM:
		return SessionErrLLM
	case SessionErrLLMTruncated, "truncated", "llm_length":
		return SessionErrLLMTruncated
	case SessionErrVisionUnsupported, "vision", "image_unsupported":
		return SessionErrVisionUnsupported
	case SessionErrDecrypt:
		return SessionErrDecrypt
	case SessionErrTimeout:
		return SessionErrTimeout
	case SessionErrCancelled, "canceled":
		return SessionErrCancelled
	case SessionErrStore, "save_error", "advance_error":
		return SessionErrStore
	case SessionErrInternal:
		return SessionErrInternal
	default:
		return SessionErrInternal
	}
}

// SessionRetryBackoff returns the exponential retry delay for the given
// consecutive failure count: 2m -> 5m -> 15m -> 30m -> 60m (capped).
func SessionRetryBackoff(consecutiveFailures int) time.Duration {
	if consecutiveFailures <= 0 {
		consecutiveFailures = 1
	}
	var seconds int
	switch {
	case consecutiveFailures == 1:
		seconds = 120
	case consecutiveFailures == 2:
		seconds = 300
	case consecutiveFailures == 3:
		seconds = 900
	case consecutiveFailures == 4:
		seconds = 1800
	default:
		seconds = 3600
	}
	return time.Duration(seconds) * time.Second
}

const sessionSyncStateColumns = `account, talker, last_scanned_at, last_status, deferred_since,
	pending_floor_ts, consecutive_failures, next_retry_at, last_error_code,
	skipped_voice_count, updated_at`

func scanSessionSyncState(sc scanner) (SessionSyncState, error) {
	var st SessionSyncState
	err := sc.Scan(&st.Account, &st.Talker, &st.LastScannedAt, &st.LastStatus, &st.DeferredSince,
		&st.PendingFloorTS, &st.ConsecutiveFailures, &st.NextRetryAt, &st.LastErrorCode,
		&st.SkippedVoiceCount, &st.UpdatedAt)
	return st, err
}

// GetSessionSyncState returns (nil, nil) when no state row exists.
func (s *Store) GetSessionSyncState(ctx context.Context, account, talker string) (*SessionSyncState, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if account == "" || talker == "" {
		return nil, fmt.Errorf("%w: account and talker are required", ErrInvalidInput)
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+sessionSyncStateColumns+` FROM session_sync_state WHERE account = ? AND talker = ?`,
		account, talker,
	)
	st, err := scanSessionSyncState(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get session sync state: %w", err)
	}
	return &st, nil
}

// ListSessionSyncStates returns all session_sync_state rows for an account.
func (s *Store) ListSessionSyncStates(ctx context.Context, account string) ([]SessionSyncState, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return nil, fmt.Errorf("%w: account is required", ErrInvalidInput)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+sessionSyncStateColumns+` FROM session_sync_state WHERE account = ? ORDER BY talker ASC`,
		account,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list session sync states: %w", err)
	}
	defer rows.Close()
	out := []SessionSyncState{}
	for rows.Next() {
		st, err := scanSessionSyncState(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan session sync state: %w", err)
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate session sync states: %w", err)
	}
	return out, nil
}

func readSessionStateTx(ctx context.Context, tx *sql.Tx, account, talker string) (*SessionSyncState, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+sessionSyncStateColumns+` FROM session_sync_state WHERE account = ? AND talker = ?`,
		account, talker,
	)
	st, err := scanSessionSyncState(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &st, nil
}

// CommitSessionSync atomically advances the lexicographic (create_time, seq)
// watermark (when seq/ts are non-zero) and records a successful scan in
// session_sync_state, accumulating skipped voice notes only inside this commit
// transaction so retries/failures never double-count. Returns whether the
// stored watermark advanced.
func (s *Store) CommitSessionSync(ctx context.Context, account, talker string, seq, ts int64, at time.Time, voiceSkipped int) (bool, error) {
	if err := s.ensureOpen(); err != nil {
		return false, err
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if account == "" || talker == "" {
		return false, fmt.Errorf("%w: account and talker are required", ErrInvalidInput)
	}
	if seq < 0 {
		seq = 0
	}
	if ts < 0 {
		ts = 0
	}
	if voiceSkipped < 0 {
		voiceSkipped = 0
	}
	nowUnix := s.now().Unix()
	if !at.IsZero() {
		nowUnix = at.Unix()
	}
	changed := false
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		changed = false
		if seq != 0 || ts != 0 {
			var oldSeq, oldTS int64
			err := tx.QueryRowContext(ctx,
				"SELECT last_seq, last_ts FROM session_watermarks WHERE account = ? AND talker = ?",
				account, talker,
			).Scan(&oldSeq, &oldTS)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				if _, ierr := tx.ExecContext(ctx,
					"INSERT INTO session_watermarks(account, talker, last_seq, last_ts, updated_at) VALUES(?,?,?,?,?)",
					account, talker, seq, ts, nowUnix,
				); ierr != nil {
					return fmt.Errorf("store: insert watermark: %w", ierr)
				}
				changed = true
			case err != nil:
				return fmt.Errorf("store: load watermark: %w", err)
			default:
				advance := oldTS == 0 && ts > 0 ||
					ts > oldTS ||
					(ts == oldTS && seq > oldSeq)
				if advance {
					if _, uerr := tx.ExecContext(ctx,
						"UPDATE session_watermarks SET last_seq = ?, last_ts = ?, updated_at = ? WHERE account = ? AND talker = ?",
						seq, ts, nowUnix, account, talker,
					); uerr != nil {
						return fmt.Errorf("store: update watermark: %w", uerr)
					}
					changed = true
				}
			}
		}
		old, err := readSessionStateTx(ctx, tx, account, talker)
		if err != nil {
			return fmt.Errorf("store: load session sync state: %w", err)
		}
		oldSkipped := int64(0)
		if old != nil {
			oldSkipped = old.SkippedVoiceCount
		}
		newSkipped := oldSkipped + int64(voiceSkipped)
		if old == nil {
			if _, ierr := tx.ExecContext(ctx,
				`INSERT INTO session_sync_state (`+sessionSyncStateColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
				account, talker, nowUnix, SessionStatusOK, 0, 0, 0, 0, SessionErrNone, newSkipped, nowUnix,
			); ierr != nil {
				return fmt.Errorf("store: insert session sync state: %w", ierr)
			}
			return nil
		}
		if _, uerr := tx.ExecContext(ctx, `UPDATE session_sync_state SET
			last_scanned_at=?, last_status=?, deferred_since=0, pending_floor_ts=0,
			consecutive_failures=0, next_retry_at=0, last_error_code='',
			skipped_voice_count=?, updated_at=?
			WHERE account=? AND talker=?`,
			nowUnix, SessionStatusOK, newSkipped, nowUnix, account, talker,
		); uerr != nil {
			return fmt.Errorf("store: update session sync state: %w", uerr)
		}
		return nil
	})
	return changed, err
}

// FailSessionSync records one failed incremental scan attempt with a bounded
// error code, exponential retry backoff and first-sync floor preservation.
func (s *Store) FailSessionSync(ctx context.Context, account, talker, errorCode string, at time.Time, pendingFloorTS int64) (SessionSyncState, error) {
	if err := s.ensureOpen(); err != nil {
		return SessionSyncState{}, err
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if account == "" || talker == "" {
		return SessionSyncState{}, fmt.Errorf("%w: account and talker are required", ErrInvalidInput)
	}
	nowUnix := s.now().Unix()
	if !at.IsZero() {
		nowUnix = at.Unix()
	}
	code := NormalizeSessionErrorCode(errorCode)
	var out SessionSyncState
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		old, err := readSessionStateTx(ctx, tx, account, talker)
		if err != nil {
			return fmt.Errorf("store: load session sync state: %w", err)
		}
		out = SessionSyncState{
			Account: account, Talker: talker, LastScannedAt: nowUnix,
			LastStatus: SessionStatusFailed, DeferredSince: 0,
		}
		if old != nil {
			out.ConsecutiveFailures = old.ConsecutiveFailures
			out.PendingFloorTS = old.PendingFloorTS
			out.SkippedVoiceCount = old.SkippedVoiceCount
		}
		out.ConsecutiveFailures++
		out.NextRetryAt = nowUnix + int64(SessionRetryBackoff(out.ConsecutiveFailures).Seconds())
		if pendingFloorTS > 0 && (out.PendingFloorTS <= 0 || pendingFloorTS < out.PendingFloorTS) {
			out.PendingFloorTS = pendingFloorTS
		}
		out.LastErrorCode = code
		out.UpdatedAt = nowUnix
		if old == nil {
			if _, ierr := tx.ExecContext(ctx,
				`INSERT INTO session_sync_state (`+sessionSyncStateColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
				out.Account, out.Talker, out.LastScannedAt, out.LastStatus, out.DeferredSince,
				out.PendingFloorTS, out.ConsecutiveFailures, out.NextRetryAt, out.LastErrorCode,
				out.SkippedVoiceCount, out.UpdatedAt,
			); ierr != nil {
				return fmt.Errorf("store: insert session failure state: %w", ierr)
			}
			return nil
		}
		if _, uerr := tx.ExecContext(ctx, `UPDATE session_sync_state SET
			last_scanned_at=?, last_status=?, deferred_since=0, pending_floor_ts=?,
			consecutive_failures=?, next_retry_at=?, last_error_code=?, updated_at=?
			WHERE account=? AND talker=?`,
			out.LastScannedAt, out.LastStatus, out.PendingFloorTS,
			out.ConsecutiveFailures, out.NextRetryAt, out.LastErrorCode, out.UpdatedAt,
			account, talker,
		); uerr != nil {
			return fmt.Errorf("store: update session failure state: %w", uerr)
		}
		return nil
	})
	return out, err
}

// PreservePendingFloors records the earliest first-sync floor for selected
// watermark-less sessions before worker dispatch so a mid-run timeout or
// shutdown cannot lose the earliest lookback floor across future runs. It only
// lowers pending_floor_ts (min(existing, floor)) and preserves existing
// last_status, deferred_since, failure counts, next_retry_at, error codes and
// skipped voice accounting.
func (s *Store) PreservePendingFloors(ctx context.Context, account string, floors any, at time.Time) error {
	var entries []SessionDeferral
	switch f := floors.(type) {
	case map[string]int64:
		for talker, floor := range f {
			entries = append(entries, SessionDeferral{Talker: talker, PendingFloorTS: floor})
		}
	case []SessionDeferral:
		entries = f
	}
	if len(entries) == 0 {
		return nil
	}
	if err := s.ensureOpen(); err != nil {
		return err
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return fmt.Errorf("%w: account is required", ErrInvalidInput)
	}
	nowUnix := s.now().Unix()
	if !at.IsZero() {
		nowUnix = at.Unix()
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		for _, ent := range entries {
			talker := strings.TrimSpace(ent.Talker)
			floor := ent.PendingFloorTS
			if talker == "" || floor <= 0 {
				continue
			}
			old, err := readSessionStateTx(ctx, tx, account, talker)
			if err != nil {
				return fmt.Errorf("store: load session sync state: %w", err)
			}
			if old == nil {
				if _, ierr := tx.ExecContext(ctx,
					`INSERT INTO session_sync_state (`+sessionSyncStateColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
					account, talker, 0, SessionStatusOK, 0, floor, 0, 0, SessionErrNone, 0, nowUnix,
				); ierr != nil {
					return fmt.Errorf("store: insert pending floor state: %w", ierr)
				}
				continue
			}
			if old.PendingFloorTS > 0 && old.PendingFloorTS <= floor {
				continue
			}
			if _, uerr := tx.ExecContext(ctx,
				`UPDATE session_sync_state SET pending_floor_ts=?, updated_at=? WHERE account=? AND talker=?`,
				floor, nowUnix, account, talker,
			); uerr != nil {
				return fmt.Errorf("store: update pending floor state: %w", uerr)
			}
		}
		return nil
	})
}

// MarkSessionsDeferred records active sessions left unscanned by max_sessions.
// It preserves each row's earliest deferred_since, earliest pending_floor_ts,
// watermarks and failure/voice accounting.
func (s *Store) MarkSessionsDeferred(ctx context.Context, account string, entries []SessionDeferral, at time.Time) error {
	return s.ReconcileSessionDeferrals(ctx, account, entries, nil, nil, at)
}

// ReconcileSessionDeferrals atomically applies one incremental run's session
// coverage reconciliation inside a single write transaction:
//   - deferrals are upserted identically to MarkSessionsDeferred (preserving
//     earliest deferred_since, earliest pending_floor_ts, failure and voice
//     accounting);
//   - provenEmpty talkers were deferred but now have no matching messages, so
//     both the deferred state and the pending first-sync floor are cleared;
//   - suspended talkers were deferred but temporarily excluded from scheduling
//     (watch_sessions / ignore_sessions / hidden / noise / absent), so the
//     deferred state is cleared while preserving pending_floor_ts, last
//     scanned time and skipped voice accounting.
func (s *Store) ReconcileSessionDeferrals(ctx context.Context, account string, deferrals []SessionDeferral, provenEmpty []string, suspended []string, at time.Time) error {
	if len(deferrals) == 0 && len(provenEmpty) == 0 && len(suspended) == 0 {
		return nil
	}
	if err := s.ensureOpen(); err != nil {
		return err
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return fmt.Errorf("%w: account is required", ErrInvalidInput)
	}
	nowUnix := s.now().Unix()
	if !at.IsZero() {
		nowUnix = at.Unix()
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		for _, ent := range deferrals {
			talker := strings.TrimSpace(ent.Talker)
			if talker == "" {
				continue
			}
			pending := ent.PendingFloorTS
			if pending < 0 {
				pending = 0
			}
			old, err := readSessionStateTx(ctx, tx, account, talker)
			if err != nil {
				return fmt.Errorf("store: load session sync state: %w", err)
			}
			if old == nil {
				since := nowUnix
				if _, ierr := tx.ExecContext(ctx,
					`INSERT INTO session_sync_state (`+sessionSyncStateColumns+`) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
					account, talker, 0, SessionStatusDeferred, since,
					pending, 0, 0, SessionErrNone, 0, nowUnix,
				); ierr != nil {
					return fmt.Errorf("store: insert deferred session state: %w", ierr)
				}
				continue
			}
			since := old.DeferredSince
			if since <= 0 {
				since = nowUnix
			}
			if pending <= 0 {
				pending = old.PendingFloorTS
			} else if old.PendingFloorTS > 0 && old.PendingFloorTS < pending {
				pending = old.PendingFloorTS
			}
			if _, uerr := tx.ExecContext(ctx, `UPDATE session_sync_state SET
				last_status=?, deferred_since=?, pending_floor_ts=?, updated_at=?
				WHERE account=? AND talker=?`,
				SessionStatusDeferred, since, pending, nowUnix, account, talker,
			); uerr != nil {
				return fmt.Errorf("store: update deferred session state: %w", uerr)
			}
		}
		for _, rawTalker := range provenEmpty {
			talker := strings.TrimSpace(rawTalker)
			if talker == "" {
				continue
			}
			if _, uerr := tx.ExecContext(ctx, `UPDATE session_sync_state SET
				last_status=?, deferred_since=0, pending_floor_ts=0, updated_at=?
				WHERE account=? AND talker=? AND last_status=? AND consecutive_failures=0`,
				SessionStatusOK, nowUnix, account, talker, SessionStatusDeferred,
			); uerr != nil {
				return fmt.Errorf("store: clear proven-empty session state: %w", uerr)
			}
		}
		for _, rawTalker := range suspended {
			talker := strings.TrimSpace(rawTalker)
			if talker == "" {
				continue
			}
			if _, uerr := tx.ExecContext(ctx, `UPDATE session_sync_state SET
				last_status=?, deferred_since=0, updated_at=?
				WHERE account=? AND talker=? AND last_status=? AND consecutive_failures=0`,
				SessionStatusOK, nowUnix, account, talker, SessionStatusDeferred,
			); uerr != nil {
				return fmt.Errorf("store: suspend deferred session state: %w", uerr)
			}
		}
		return nil
	})
}

// SyncCoverage is the account-scoped coverage summary returned by
// GET /v1/sync/coverage.
type SyncCoverage struct {
	Account                 string `json:"-"`
	DeferredSessions        int    `json:"deferred_sessions"`
	FailedSessions          int    `json:"failed_sessions"`
	OldestDeferredAt        int64  `json:"oldest_deferred_at"`
	SkippedVoiceTotal       int64  `json:"skipped_voice_total"`
	LastRunSessionsDeferred int    `json:"last_run_sessions_deferred"`
	LastRunSkippedVoice     int    `json:"last_run_skipped_voice"`
}

// GetSyncCoverage computes the coverage summary for one account.
func (s *Store) GetSyncCoverage(ctx context.Context, account string) (SyncCoverage, error) {
	if err := s.ensureOpen(); err != nil {
		return SyncCoverage{}, err
	}
	account = strings.TrimSpace(account)
	cov := SyncCoverage{Account: account}
	if account == "" {
		return cov, nil
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_sync_state WHERE account = ? AND last_status = ? AND consecutive_failures = 0`,
		account, SessionStatusDeferred,
	).Scan(&cov.DeferredSessions); err != nil {
		return SyncCoverage{}, fmt.Errorf("store: coverage deferred count: %w", err)
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_sync_state WHERE account = ? AND consecutive_failures > 0`,
		account,
	).Scan(&cov.FailedSessions); err != nil {
		return SyncCoverage{}, fmt.Errorf("store: coverage failed count: %w", err)
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MIN(deferred_since), 0) FROM session_sync_state
		 WHERE account = ? AND last_status = ? AND consecutive_failures = 0 AND deferred_since > 0`,
		account, SessionStatusDeferred,
	).Scan(&cov.OldestDeferredAt); err != nil {
		return SyncCoverage{}, fmt.Errorf("store: coverage oldest deferred: %w", err)
	}
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(skipped_voice_count), 0) FROM session_sync_state WHERE account = ?`,
		account,
	).Scan(&cov.SkippedVoiceTotal); err != nil {
		return SyncCoverage{}, fmt.Errorf("store: coverage skipped voice: %w", err)
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT sessions_deferred, skipped_voice_messages FROM sync_runs
		 WHERE account = ? AND status = 'completed'
		 ORDER BY started_at DESC, id DESC LIMIT 1`, account,
	)
	if err := row.Scan(&cov.LastRunSessionsDeferred, &cov.LastRunSkippedVoice); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SyncCoverage{}, fmt.Errorf("store: coverage last run: %w", err)
	}
	return cov, nil
}
