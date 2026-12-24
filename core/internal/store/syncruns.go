package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"wx-todo-studio/core/internal/ulid"
)

// SyncRun records one sync execution.
type SyncRun struct {
	ID                   string `json:"id"`
	Mode                 string `json:"mode"`
	Trigger              string `json:"trigger"`
	Status               string `json:"status"`
	Account              string `json:"account,omitempty"`
	LookbackHours        int    `json:"lookback_hours,omitempty"`
	StartedAt            int64  `json:"started_at"`
	FinishedAt           int64  `json:"finished_at,omitempty"`
	DurationMS           int64  `json:"duration_ms,omitempty"`
	SessionsScanned      int    `json:"sessions_scanned"`
	SessionsWithNew      int    `json:"sessions_with_new"`
	SessionsFailed       int    `json:"sessions_failed"`
	TotalNewMessages     int    `json:"total_new_messages"`
	TasksCreated         int    `json:"tasks_created"`
	TasksDeduplicated    int    `json:"tasks_deduplicated"`
	LLMCalls             int    `json:"llm_calls"`
	WatermarksAdvanced   int    `json:"watermarks_advanced"`
	SessionsDeferred     int    `json:"sessions_deferred"`
	SkippedVoiceMessages int    `json:"skipped_voice_messages"`
	Error                string `json:"error,omitempty"`
	ErrorCode            string `json:"error_code,omitempty"`
	VisionUnsupported    bool   `json:"vision_unsupported,omitempty"`
	Summary              string `json:"summary,omitempty"`
}

const syncRunColumns = `id, mode, trigger_type, status, account, lookback_hours,
	started_at, finished_at, duration_ms, sessions_scanned, sessions_with_new,
	sessions_failed, total_new_messages, tasks_created, tasks_deduplicated,
	llm_calls, watermarks_advanced, sessions_deferred, skipped_voice_messages, error, error_code, summary`

func scanSyncRun(sc scanner) (SyncRun, error) {
	var r SyncRun
	err := sc.Scan(&r.ID, &r.Mode, &r.Trigger, &r.Status, &r.Account, &r.LookbackHours,
		&r.StartedAt, &r.FinishedAt, &r.DurationMS, &r.SessionsScanned, &r.SessionsWithNew,
		&r.SessionsFailed, &r.TotalNewMessages, &r.TasksCreated, &r.TasksDeduplicated,
		&r.LLMCalls, &r.WatermarksAdvanced, &r.SessionsDeferred, &r.SkippedVoiceMessages,
		&r.Error, &r.ErrorCode, &r.Summary)
	if err != nil {
		return r, err
	}
	r.VisionUnsupported = r.ErrorCode == SessionErrVisionUnsupported
	return r, nil
}

// CreateSyncRun inserts a new run record (status defaults to running).
func (s *Store) CreateSyncRun(ctx context.Context, in SyncRun) (SyncRun, error) {
	if err := s.ensureOpen(); err != nil {
		return SyncRun{}, err
	}
	r := in
	r.ID = strings.TrimSpace(r.ID)
	if r.ID == "" {
		r.ID = ulid.New()
	}
	r.Mode = strings.ToLower(strings.TrimSpace(r.Mode))
	if r.Mode == "" {
		r.Mode = "incremental"
	}
	r.Trigger = strings.ToLower(strings.TrimSpace(r.Trigger))
	if r.Trigger == "" {
		r.Trigger = "manual"
	}
	r.Status = strings.ToLower(strings.TrimSpace(r.Status))
	if r.Status == "" {
		r.Status = "running"
	}
	r.Account = strings.TrimSpace(r.Account)
	r.Error = truncateRunes(r.Error, 500)
	r.ErrorCode = truncateRunes(strings.TrimSpace(r.ErrorCode), 64)
	if r.ErrorCode != SessionErrVisionUnsupported {
		r.ErrorCode = ""
	}
	r.VisionUnsupported = r.ErrorCode == SessionErrVisionUnsupported
	r.Summary = truncateRunes(r.Summary, 1000)
	if r.StartedAt <= 0 {
		r.StartedAt = s.now().Unix()
	}
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO sync_runs (`+syncRunColumns+`) VALUES `+
			`(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, r.Mode, r.Trigger, r.Status, r.Account, r.LookbackHours,
			r.StartedAt, r.FinishedAt, r.DurationMS, r.SessionsScanned, r.SessionsWithNew,
			r.SessionsFailed, r.TotalNewMessages, r.TasksCreated, r.TasksDeduplicated,
			r.LLMCalls, r.WatermarksAdvanced, r.SessionsDeferred, r.SkippedVoiceMessages,
			r.Error, r.ErrorCode, r.Summary,
		)
		if err != nil {
			return fmt.Errorf("store: create sync run: %w", err)
		}
		return nil
	})
	if err != nil {
		return SyncRun{}, err
	}
	return r, nil
}

// FinishSyncRun updates a run's final status, counters and timing.
func (s *Store) FinishSyncRun(ctx context.Context, r SyncRun) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if strings.TrimSpace(r.ID) == "" {
		return fmt.Errorf("%w: sync run id is required", ErrInvalidInput)
	}
	if r.FinishedAt <= 0 {
		r.FinishedAt = s.now().Unix()
	}
	if r.DurationMS <= 0 && r.StartedAt > 0 && r.FinishedAt >= r.StartedAt {
		r.DurationMS = (r.FinishedAt - r.StartedAt) * 1000
	}
	r.Error = truncateRunes(r.Error, 500)
	r.ErrorCode = truncateRunes(strings.TrimSpace(r.ErrorCode), 64)
	if r.ErrorCode != SessionErrVisionUnsupported {
		r.ErrorCode = ""
	}
	r.Summary = truncateRunes(r.Summary, 1000)
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sync_runs SET
			status=?, account=?, lookback_hours=?, finished_at=?, duration_ms=?,
			sessions_scanned=?, sessions_with_new=?, sessions_failed=?, total_new_messages=?,
			tasks_created=?, tasks_deduplicated=?, llm_calls=?, watermarks_advanced=?,
			sessions_deferred=?, skipped_voice_messages=?,
			error=?, error_code=?, summary=?
			WHERE id=?`,
			r.Status, r.Account, r.LookbackHours, r.FinishedAt, r.DurationMS,
			r.SessionsScanned, r.SessionsWithNew, r.SessionsFailed, r.TotalNewMessages,
			r.TasksCreated, r.TasksDeduplicated, r.LLMCalls, r.WatermarksAdvanced,
			r.SessionsDeferred, r.SkippedVoiceMessages,
			r.Error, r.ErrorCode, r.Summary, r.ID,
		)
		if err != nil {
			return fmt.Errorf("store: finish sync run: %w", err)
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// GetSyncRun returns one sync run.
func (s *Store) GetSyncRun(ctx context.Context, id string) (*SyncRun, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+syncRunColumns+` FROM sync_runs WHERE id = ?`, strings.TrimSpace(id))
	r, err := scanSyncRun(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get sync run: %w", err)
	}
	return &r, nil
}

// ListSyncRuns returns the most recent sync runs first.
func (s *Store) ListSyncRuns(ctx context.Context, limit int) ([]SyncRun, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+syncRunColumns+` FROM sync_runs ORDER BY started_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list sync runs: %w", err)
	}
	defer rows.Close()
	out := []SyncRun{}
	for rows.Next() {
		r, err := scanSyncRun(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan sync run: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate sync runs: %w", err)
	}
	return out, nil
}

// FailInterruptedSyncRuns marks runs left in "running" by a crash/restart as
// failed so clients do not observe stale in-progress runs.
func (s *Store) FailInterruptedSyncRuns(ctx context.Context) (int64, error) {
	if err := s.ensureOpen(); err != nil {
		return 0, err
	}
	now := s.now().Unix()
	var affected int64
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			"UPDATE sync_runs SET status='failed', error='interrupted by daemon restart', finished_at=? WHERE status='running'",
			now)
		if err != nil {
			return fmt.Errorf("store: fail interrupted sync runs: %w", err)
		}
		affected, _ = res.RowsAffected()
		return nil
	})
	return affected, err
}

func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
