package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Dismiss feedback logical constants.
const (
	FeedbackScopeSameChat      = "same_chat"
	FeedbackContextVersion     = 1
	FeedbackExpirySeconds      = int64(180 * 24 * 3600)
	DismissUndoWindowSeconds   = int64(12)
	MaxFeedbackPerTalker       = 30
	MaxFeedbackPerAccount      = 300
	DismissOperationReceiptTTL = int64(24 * 3600)
)

// Feedback context_status values (mirrors the migration CHECK constraint).
const (
	FeedbackContextCaptured         = "captured"
	FeedbackContextUnavailable      = "unavailable"
	FeedbackContextAnchorMissing    = "anchor_missing"
	FeedbackContextLegacyUnverified = "legacy_unverified"
	FeedbackContextUnsupported      = "unsupported"
)

// Dismiss operation states.
const (
	DismissOperationCommitted = "committed"
	DismissOperationUndone    = "undone"
)

var (
	// ErrRevisionConflict indicates an optimistic-concurrency revision mismatch.
	ErrRevisionConflict = errors.New("store: revision conflict")
	// ErrRequestConflict indicates a request_id already used by another operation.
	ErrRequestConflict = errors.New("store: request id conflict")
)

// DismissFeedback is one persisted same-chat negative-feedback example.
type DismissFeedback struct {
	ID               string `json:"id"`
	OperationID      string `json:"operation_id"`
	SourceTaskID     string `json:"source_task_id"`
	SourceAccount    string `json:"source_account"`
	SourceTalker     string `json:"source_talker"`
	SourceTalkerName string `json:"source_talker_name"`
	SourceSeq        int64  `json:"source_seq"`
	SourceTime       int64  `json:"source_time"`
	TaskTitle        string `json:"task_title"`
	Reason           string `json:"reason"`
	Scope            string `json:"scope"`
	ContextJSON      string `json:"-"`
	ContextStatus    string `json:"context_status"`
	ContextVersion   int    `json:"context_version"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
	ExpiresAt        int64  `json:"expires_at"`
	Revision         int    `json:"revision"`
}

// DismissFeedbackTalk is one group filter entry with its full valid count.
type DismissFeedbackTalk struct {
	Talker     string `json:"talker"`
	TalkerName string `json:"talker_name"`
	Count      int    `json:"count"`
}

// DismissFeedbackFilter controls ListDismissFeedback paging and optional filters.
type DismissFeedbackFilter struct {
	Account string
	Now     int64
	Limit   int
	Offset  int
	Talker  string
	Query   string
}

// DismissFeedbackPage is one page plus full-account totals and talk breakdown.
type DismissFeedbackPage struct {
	Items []DismissFeedback
	Total int
	Talks []DismissFeedbackTalk
}

// DismissOperation is one idempotent dismiss receipt (committed or undone).
type DismissOperation struct {
	ID                 string
	RequestID          string
	TaskID             string
	SourceAccount      string
	RequestFingerprint string
	TaskSnapshotJSON   string
	FeedbackID         string
	FeedbackRevision   int
	State              string
	ResultJSON         string
	CreatedAt          int64
	UndoExpiresAt      int64
}

// TaskSnapshot captures every persisted task field needed to restore the exact
// original row (including immutable origin anchors).
type TaskSnapshot struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	Status           string `json:"status"`
	Priority         string `json:"priority"`
	Platform         string `json:"platform"`
	SourceType       string `json:"source_type"`
	SourceAccount    string `json:"source_account"`
	SourceTalker     string `json:"source_talker"`
	SourceTalkerName string `json:"source_talker_name"`
	SourceSeq        int64  `json:"source_seq"`
	SourceTime       int64  `json:"source_time"`
	OriginSourceSeq  int64  `json:"origin_source_seq"`
	OriginSourceTime int64  `json:"origin_source_time"`
	Deadline         string `json:"deadline"`
	DeadlineAt       int64  `json:"deadline_at"`
	DeadlineDate     string `json:"deadline_date"`
	DeadlineTime     string `json:"deadline_time"`
	LeadDays         int    `json:"lead_days"`
	LeadCategory     string `json:"lead_category"`
	EarlyStartDate   string `json:"early_start_date"`
	DedupHash        string `json:"dedup_hash"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
	CompletedAt      int64  `json:"completed_at"`
}

// SnapshotTask builds the persisted-field snapshot for atomic undo.
func SnapshotTask(t Task) TaskSnapshot {
	return TaskSnapshot{
		ID: t.ID, Title: t.Title, Detail: t.Detail, Status: t.Status, Priority: t.Priority,
		Platform: t.Platform, SourceType: t.SourceType, SourceAccount: t.SourceAccount,
		SourceTalker: t.SourceTalker, SourceTalkerName: t.SourceTalkerName,
		SourceSeq: t.SourceSeq, SourceTime: t.SourceTime,
		OriginSourceSeq: t.OriginSourceSeq, OriginSourceTime: t.OriginSourceTime,
		Deadline: t.Deadline, DeadlineAt: t.DeadlineAt, DeadlineDate: t.DeadlineDate,
		DeadlineTime: t.DeadlineTime, LeadDays: t.LeadDays, LeadCategory: t.LeadCategory,
		EarlyStartDate: t.EarlyStartDate, DedupHash: t.DedupHash,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, CompletedAt: t.CompletedAt,
	}
}

// Task converts the snapshot back to a store.Task.
func (s TaskSnapshot) Task() Task {
	return Task{
		ID: s.ID, Title: s.Title, Detail: s.Detail, Status: s.Status, Priority: s.Priority,
		Platform: s.Platform, SourceType: s.SourceType, SourceAccount: s.SourceAccount,
		SourceTalker: s.SourceTalker, SourceTalkerName: s.SourceTalkerName,
		SourceSeq: s.SourceSeq, SourceTime: s.SourceTime,
		OriginSourceSeq: s.OriginSourceSeq, OriginSourceTime: s.OriginSourceTime,
		Deadline: s.Deadline, DeadlineAt: s.DeadlineAt, DeadlineDate: s.DeadlineDate,
		DeadlineTime: s.DeadlineTime, LeadDays: s.LeadDays, LeadCategory: s.LeadCategory,
		EarlyStartDate: s.EarlyStartDate, DedupHash: s.DedupHash,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, CompletedAt: s.CompletedAt,
	}
}

// MarshalTaskSnapshot encodes the full persisted task snapshot.
func MarshalTaskSnapshot(t Task) (string, error) {
	raw, err := json.Marshal(SnapshotTask(t))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// ParseTaskSnapshot decodes a persisted task snapshot.
func ParseTaskSnapshot(raw string) (Task, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Task{}, errors.New("store: empty task snapshot")
	}
	var snap TaskSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return Task{}, err
	}
	return snap.Task(), nil
}

// ComputeTaskRevision returns a stable 128-bit SHA-256 prefix (32 hex chars)
// over every core persisted field of the task. Computed projections are
// intentionally excluded so they cannot affect optimistic concurrency.
func ComputeTaskRevision(t Task) string {
	payload, _ := json.Marshal(struct {
		ID               string `json:"id"`
		Title            string `json:"title"`
		Detail           string `json:"detail"`
		Status           string `json:"status"`
		Priority         string `json:"priority"`
		Platform         string `json:"platform"`
		SourceType       string `json:"source_type"`
		SourceAccount    string `json:"source_account"`
		SourceTalker     string `json:"source_talker"`
		SourceTalkerName string `json:"source_talker_name"`
		SourceSeq        int64  `json:"source_seq"`
		SourceTime       int64  `json:"source_time"`
		OriginSourceSeq  int64  `json:"origin_source_seq"`
		OriginSourceTime int64  `json:"origin_source_time"`
		Deadline         string `json:"deadline"`
		DeadlineAt       int64  `json:"deadline_at"`
		DeadlineDate     string `json:"deadline_date"`
		DeadlineTime     string `json:"deadline_time"`
		LeadDays         int    `json:"lead_days"`
		LeadCategory     string `json:"lead_category"`
		EarlyStartDate   string `json:"early_start_date"`
		DedupHash        string `json:"dedup_hash"`
		CreatedAt        int64  `json:"created_at"`
		UpdatedAt        int64  `json:"updated_at"`
		CompletedAt      int64  `json:"completed_at"`
	}{
		ID: t.ID, Title: t.Title, Detail: t.Detail, Status: t.Status, Priority: t.Priority,
		Platform: t.Platform, SourceType: t.SourceType, SourceAccount: t.SourceAccount,
		SourceTalker: t.SourceTalker, SourceTalkerName: t.SourceTalkerName,
		SourceSeq: t.SourceSeq, SourceTime: t.SourceTime,
		OriginSourceSeq: t.OriginSourceSeq, OriginSourceTime: t.OriginSourceTime,
		Deadline: t.Deadline, DeadlineAt: t.DeadlineAt, DeadlineDate: t.DeadlineDate,
		DeadlineTime: t.DeadlineTime, LeadDays: t.LeadDays, LeadCategory: t.LeadCategory,
		EarlyStartDate: t.EarlyStartDate, DedupHash: t.DedupHash,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, CompletedAt: t.CompletedAt,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:16])
}

// WithWriteTx exposes the serialized write transaction with *sql.Tx helpers so
// the API can compose multi-table atomic operations without re-entering writeMu.
func (s *Store) WithWriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.withWriteTx(ctx, fn)
}

type rowScanner interface {
	Scan(dest ...any) error
}

// GetTaskTx reads one task inside an existing write transaction.
func GetTaskTx(ctx context.Context, tx *sql.Tx, id string) (*Task, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	row := tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get task tx: %w", err)
	}
	return &t, nil
}

// InsertTaskTx validates and inserts a task inside an existing transaction.
func (s *Store) InsertTaskTx(ctx context.Context, tx *sql.Tx, in Task) (Task, error) {
	now := s.now()
	t := in
	if err := s.normalizeTask(&t, now); err != nil {
		return Task{}, err
	}
	if t.DedupHash != "" {
		var existingID string
		err := tx.QueryRowContext(ctx,
			"SELECT id FROM tasks WHERE dedup_hash = ? AND dedup_hash <> '' AND status <> 'done' LIMIT 1",
			t.DedupHash,
		).Scan(&existingID)
		switch {
		case err == nil:
			return Task{}, &DuplicateTaskError{ExistingID: existingID}
		case !errors.Is(err, sql.ErrNoRows):
			return Task{}, fmt.Errorf("store: check duplicate task: %w", err)
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO tasks (`+taskColumns+`) VALUES `+
		`(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.Title, t.Detail, t.Status, t.Priority, t.Platform, t.SourceType,
		t.SourceAccount, t.SourceTalker, t.SourceTalkerName, t.SourceSeq, t.SourceTime,
		t.OriginSourceSeq, t.OriginSourceTime,
		t.Deadline, t.DeadlineAt, t.DeadlineDate, t.DeadlineTime, t.LeadDays, t.LeadCategory,
		t.EarlyStartDate, t.DedupHash, t.CreatedAt, t.UpdatedAt, t.CompletedAt,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return Task{}, &DuplicateTaskError{}
		}
		return Task{}, fmt.Errorf("store: insert task tx: %w", err)
	}
	return t, nil
}

// DeleteTaskTx deletes a task inside an existing transaction and returns rows affected.
func DeleteTaskTx(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	res, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", strings.TrimSpace(id))
	if err != nil {
		return 0, fmt.Errorf("store: delete task tx: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete task rows: %w", err)
	}
	return n, nil
}

const dismissFeedbackColumns = `id, operation_id, source_task_id, source_account, source_talker,
	source_talker_name, source_seq, source_time, task_title, reason, scope, context_json,
	context_status, context_version, created_at, updated_at, expires_at, revision`

func scanDismissFeedback(sc rowScanner) (DismissFeedback, error) {
	var f DismissFeedback
	err := sc.Scan(
		&f.ID, &f.OperationID, &f.SourceTaskID, &f.SourceAccount, &f.SourceTalker,
		&f.SourceTalkerName, &f.SourceSeq, &f.SourceTime, &f.TaskTitle, &f.Reason, &f.Scope, &f.ContextJSON,
		&f.ContextStatus, &f.ContextVersion, &f.CreatedAt, &f.UpdatedAt, &f.ExpiresAt, &f.Revision,
	)
	return f, err
}

// GetDismissFeedback returns one valid (unexpired) feedback row for account.
func (s *Store) GetDismissFeedback(ctx context.Context, id, account string, now int64) (*DismissFeedback, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+dismissFeedbackColumns+` FROM dismiss_feedback
		 WHERE id = ? AND source_account = ? AND expires_at > ?`,
		strings.TrimSpace(id), strings.TrimSpace(account), now)
	f, err := scanDismissFeedback(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get dismiss feedback: %w", err)
	}
	return &f, nil
}

// GetDismissFeedbackAny reads one feedback row regardless of expiry (used by undo).
func GetDismissFeedbackAnyTx(ctx context.Context, tx *sql.Tx, id string) (*DismissFeedback, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+dismissFeedbackColumns+` FROM dismiss_feedback WHERE id = ?`, strings.TrimSpace(id))
	f, err := scanDismissFeedback(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get dismiss feedback tx: %w", err)
	}
	return &f, nil
}

// InsertDismissFeedbackTx inserts one feedback row inside an existing transaction.
func InsertDismissFeedbackTx(ctx context.Context, tx *sql.Tx, f DismissFeedback) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO dismiss_feedback (`+dismissFeedbackColumns+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.ID, f.OperationID, f.SourceTaskID, f.SourceAccount, f.SourceTalker,
		f.SourceTalkerName, f.SourceSeq, f.SourceTime, f.TaskTitle, f.Reason, f.Scope, f.ContextJSON,
		f.ContextStatus, f.ContextVersion, f.CreatedAt, f.UpdatedAt, f.ExpiresAt, f.Revision,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrRequestConflict
		}
		return fmt.Errorf("store: insert dismiss feedback: %w", err)
	}
	return nil
}

// DeleteDismissFeedbackTx deletes one feedback row inside an existing transaction.
func DeleteDismissFeedbackTx(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM dismiss_feedback WHERE id = ?`, id)
	if err != nil {
		return 0, fmt.Errorf("store: delete dismiss feedback: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: delete dismiss feedback rows: %w", err)
	}
	return n, nil
}

// ListDismissFeedback returns one filtered page, the matching total, and the
// full valid-group breakdown for account.
func (s *Store) ListDismissFeedback(ctx context.Context, f DismissFeedbackFilter) (DismissFeedbackPage, error) {
	if err := s.ensureOpen(); err != nil {
		return DismissFeedbackPage{}, err
	}
	account := strings.TrimSpace(f.Account)
	if account == "" {
		return DismissFeedbackPage{}, fmt.Errorf("%w: account is required", ErrInvalidInput)
	}
	if f.Limit <= 0 {
		f.Limit = 20
	}
	if f.Limit > 50 {
		f.Limit = 50
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	where := []string{"source_account = ?", "expires_at > ?"}
	args := []any{account, f.Now}
	if talker := strings.TrimSpace(f.Talker); talker != "" {
		where = append(where, "source_talker = ?")
		args = append(args, talker)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pat := "%" + escapeLike(strings.ToLower(q)) + "%"
		where = append(where, `(lower(task_title) LIKE ? ESCAPE '\' OR lower(reason) LIKE ? ESCAPE '\' OR lower(source_talker_name) LIKE ? ESCAPE '\')`)
		args = append(args, pat, pat, pat)
	}
	baseWhere := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM dismiss_feedback WHERE `+baseWhere, args...).Scan(&total); err != nil {
		return DismissFeedbackPage{}, fmt.Errorf("store: count dismiss feedback: %w", err)
	}
	queryArgs := append(append([]any(nil), args...), f.Limit, f.Offset)
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+dismissFeedbackColumns+` FROM dismiss_feedback WHERE `+baseWhere+`
		 ORDER BY updated_at DESC, id ASC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return DismissFeedbackPage{}, fmt.Errorf("store: list dismiss feedback: %w", err)
	}
	defer rows.Close()
	items := []DismissFeedback{}
	for rows.Next() {
		item, serr := scanDismissFeedback(rows)
		if serr != nil {
			return DismissFeedbackPage{}, fmt.Errorf("store: scan dismiss feedback: %w", serr)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return DismissFeedbackPage{}, fmt.Errorf("store: iterate dismiss feedback: %w", err)
	}
	// The talk filter is intentionally built from ALL valid rows for the account
	// so pagination/search can never hide groups from the filter dropdown.
	talkRows, err := s.db.QueryContext(ctx,
		`SELECT source_talker, source_talker_name, updated_at FROM dismiss_feedback
		 WHERE source_account = ? AND expires_at > ? ORDER BY updated_at DESC, id ASC`,
		account, f.Now)
	if err != nil {
		return DismissFeedbackPage{}, fmt.Errorf("store: list dismiss feedback talks: %w", err)
	}
	defer talkRows.Close()
	type talkAgg struct {
		name  string
		count int
		seen  bool
	}
	talksBy := map[string]*talkAgg{}
	for talkRows.Next() {
		var talker, name string
		var updated int64
		if err := talkRows.Scan(&talker, &name, &updated); err != nil {
			return DismissFeedbackPage{}, fmt.Errorf("store: scan dismiss feedback talk: %w", err)
		}
		talker = strings.TrimSpace(talker)
		if talker == "" {
			continue
		}
		agg := talksBy[talker]
		if agg == nil {
			agg = &talkAgg{name: strings.TrimSpace(name)}
			talksBy[talker] = agg
		}
		if !agg.seen && strings.TrimSpace(name) != "" {
			agg.name = strings.TrimSpace(name)
			agg.seen = true
		}
		agg.count++
	}
	if err := talkRows.Err(); err != nil {
		return DismissFeedbackPage{}, fmt.Errorf("store: iterate dismiss feedback talks: %w", err)
	}
	talks := make([]DismissFeedbackTalk, 0, len(talksBy))
	for talker, agg := range talksBy {
		talks = append(talks, DismissFeedbackTalk{Talker: talker, TalkerName: agg.name, Count: agg.count})
	}
	sort.SliceStable(talks, func(i, j int) bool {
		if talks[i].Count != talks[j].Count {
			return talks[i].Count > talks[j].Count
		}
		return talks[i].Talker < talks[j].Talker
	})
	return DismissFeedbackPage{Items: items, Total: total, Talks: talks}, nil
}

// UpdateDismissFeedbackReasonTx edits reason, refreshes expiry and revision+1.
func UpdateDismissFeedbackReasonTx(ctx context.Context, tx *sql.Tx, id, account string, now int64, reason string) (DismissFeedback, error) {
	current, err := getFeedbackForUpdateTx(ctx, tx, id, account, now)
	if err != nil {
		return DismissFeedback{}, err
	}
	current.Reason = reason
	current.UpdatedAt = now
	current.ExpiresAt = now + FeedbackExpirySeconds
	current.Revision++
	if err := updateDismissFeedbackTx(ctx, tx, *current); err != nil {
		return DismissFeedback{}, err
	}
	return *current, nil
}

// UpdateDismissFeedbackContextTx replaces context_json/context_status and revision+1.
func UpdateDismissFeedbackContextTx(ctx context.Context, tx *sql.Tx, id, account string, now int64, contextJSON, contextStatus string) (DismissFeedback, error) {
	current, err := getFeedbackForUpdateTx(ctx, tx, id, account, now)
	if err != nil {
		return DismissFeedback{}, err
	}
	current.ContextJSON = contextJSON
	current.ContextStatus = contextStatus
	current.UpdatedAt = now
	current.ExpiresAt = now + FeedbackExpirySeconds
	current.Revision++
	if err := updateDismissFeedbackTx(ctx, tx, *current); err != nil {
		return DismissFeedback{}, err
	}
	return *current, nil
}

// DeleteDismissFeedbackWithRevisionTx deletes a feedback row if revision matches.
func DeleteDismissFeedbackWithRevisionTx(ctx context.Context, tx *sql.Tx, id, account string, now int64, revision int) (DismissFeedback, error) {
	current, err := getFeedbackForUpdateTx(ctx, tx, id, account, now)
	if err != nil {
		return DismissFeedback{}, err
	}
	if current.Revision != revision {
		return *current, ErrRevisionConflict
	}
	if _, err := DeleteDismissFeedbackTx(ctx, tx, id); err != nil {
		return DismissFeedback{}, err
	}
	return *current, nil
}

func getFeedbackForUpdateTx(ctx context.Context, tx *sql.Tx, id, account string, now int64) (*DismissFeedback, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+dismissFeedbackColumns+` FROM dismiss_feedback
		 WHERE id = ? AND source_account = ? AND expires_at > ?`,
		strings.TrimSpace(id), strings.TrimSpace(account), now)
	f, err := scanDismissFeedback(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get dismiss feedback for update: %w", err)
	}
	return &f, nil
}

func updateDismissFeedbackTx(ctx context.Context, tx *sql.Tx, f DismissFeedback) error {
	_, err := tx.ExecContext(ctx, `UPDATE dismiss_feedback SET
		reason = ?, context_json = ?, context_status = ?, context_version = ?,
		updated_at = ?, expires_at = ?, revision = ?
		WHERE id = ? AND source_account = ?`,
		f.Reason, f.ContextJSON, f.ContextStatus, f.ContextVersion,
		f.UpdatedAt, f.ExpiresAt, f.Revision, f.ID, f.SourceAccount)
	if err != nil {
		return fmt.Errorf("store: update dismiss feedback: %w", err)
	}
	return nil
}

// CheckDismissFeedbackRevisionTx verifies a row exists for account, is not
// expired, and matches revision, returning the current row.
func CheckDismissFeedbackRevisionTx(ctx context.Context, tx *sql.Tx, id, account string, now int64, revision int) (DismissFeedback, error) {
	current, err := getFeedbackForUpdateTx(ctx, tx, id, account, now)
	if err != nil {
		return DismissFeedback{}, err
	}
	if current.Revision != revision {
		return *current, ErrRevisionConflict
	}
	return *current, nil
}

const dismissOperationColumns = `id, request_id, task_id, source_account, request_fingerprint,
	task_snapshot_json, feedback_id, feedback_revision, state, result_json,
	created_at, undo_expires_at`

func scanDismissOperation(sc rowScanner) (DismissOperation, error) {
	var op DismissOperation
	err := sc.Scan(
		&op.ID, &op.RequestID, &op.TaskID, &op.SourceAccount, &op.RequestFingerprint,
		&op.TaskSnapshotJSON, &op.FeedbackID, &op.FeedbackRevision, &op.State, &op.ResultJSON,
		&op.CreatedAt, &op.UndoExpiresAt,
	)
	return op, err
}

// GetDismissOperationByRequestIDTx looks up an operation by its globally
// unique request_id (never filtered by account, to avoid UNIQUE collisions).
func GetDismissOperationByRequestIDTx(ctx context.Context, tx *sql.Tx, requestID string) (*DismissOperation, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+dismissOperationColumns+` FROM dismiss_operations WHERE request_id = ?`,
		strings.TrimSpace(requestID))
	op, err := scanDismissOperation(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get dismiss operation by request_id: %w", err)
	}
	return &op, nil
}

// GetDismissOperationByRequestID reads an operation by request_id outside a tx.
func (s *Store) GetDismissOperationByRequestID(ctx context.Context, requestID string) (*DismissOperation, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+dismissOperationColumns+` FROM dismiss_operations WHERE request_id = ?`,
		strings.TrimSpace(requestID))
	op, err := scanDismissOperation(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get dismiss operation: %w", err)
	}
	return &op, nil
}

// GetDismissOperationByIDTx loads one operation by id.
func GetDismissOperationByIDTx(ctx context.Context, tx *sql.Tx, id string) (*DismissOperation, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+dismissOperationColumns+` FROM dismiss_operations WHERE id = ?`, strings.TrimSpace(id))
	op, err := scanDismissOperation(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get dismiss operation: %w", err)
	}
	return &op, nil
}

// InsertDismissOperationTx inserts a committed receipt, requiring explicit
// non-empty feedback_id and feedback_revision >= 1.
func InsertDismissOperationTx(ctx context.Context, tx *sql.Tx, op DismissOperation) error {
	op.ID = strings.TrimSpace(op.ID)
	op.RequestID = strings.TrimSpace(op.RequestID)
	op.FeedbackID = strings.TrimSpace(op.FeedbackID)
	if op.ID == "" || op.RequestID == "" || op.FeedbackID == "" || op.FeedbackRevision < 1 {
		return fmt.Errorf("%w: dismiss operation requires id, request_id, feedback_id and feedback_revision", ErrInvalidInput)
	}
	if op.State == "" {
		op.State = DismissOperationCommitted
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO dismiss_operations (`+dismissOperationColumns+`)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		op.ID, op.RequestID, op.TaskID, op.SourceAccount, op.RequestFingerprint,
		op.TaskSnapshotJSON, op.FeedbackID, op.FeedbackRevision, op.State, op.ResultJSON,
		op.CreatedAt, op.UndoExpiresAt,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrRequestConflict
		}
		return fmt.Errorf("store: insert dismiss operation: %w", err)
	}
	return nil
}

// MarkDismissOperationUndoneTx marks an operation undone and clears snapshot.
func MarkDismissOperationUndoneTx(ctx context.Context, tx *sql.Tx, id string) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE dismiss_operations SET state = ?, task_snapshot_json = '' WHERE id = ?`,
		DismissOperationUndone, strings.TrimSpace(id))
	if err != nil {
		return fmt.Errorf("store: mark dismiss operation undone: %w", err)
	}
	return nil
}

// DismissOperationRequestIDs returns all request_ids that have a final SQLite
// receipt (committed or undone), used to release config journal entries.
func (s *Store) DismissOperationRequestIDs(ctx context.Context) (map[string]struct{}, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT request_id FROM dismiss_operations`)
	if err != nil {
		return nil, fmt.Errorf("store: list dismiss operation request ids: %w", err)
	}
	defer rows.Close()
	out := map[string]struct{}{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan dismiss operation request id: %w", err)
		}
		out[strings.TrimSpace(id)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate dismiss operation request ids: %w", err)
	}
	return out, nil
}

// MaintainDismissData runs the deterministic expiry/over-cap maintenance pass.
func (s *Store) MaintainDismissData(ctx context.Context) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		return s.maintainDismissDataTx(ctx, tx, s.now().Unix())
	})
}

// MaintainDismissDataAt runs the maintenance pass with an explicit wall-clock
// second (used by API handlers sharing their injected clock).
func (s *Store) MaintainDismissDataAt(ctx context.Context, now int64) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		return s.maintainDismissDataTx(ctx, tx, now)
	})
}

// MaintainDismissDataTx runs maintenance inside an existing write transaction.
func (s *Store) MaintainDismissDataTx(ctx context.Context, tx *sql.Tx, now int64) error {
	return s.maintainDismissDataTx(ctx, tx, now)
}

func (s *Store) maintainDismissDataTx(ctx context.Context, tx *sql.Tx, now int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM dismiss_feedback WHERE expires_at <= ?`, now); err != nil {
		return fmt.Errorf("store: purge expired feedback: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE dismiss_operations SET task_snapshot_json = ''
		 WHERE task_snapshot_json <> '' AND undo_expires_at <= ?`, now); err != nil {
		return fmt.Errorf("store: clear expired dismiss snapshots: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM dismiss_operations WHERE undo_expires_at <= ?`, now-DismissOperationReceiptTTL); err != nil {
		return fmt.Errorf("store: purge expired dismiss operations: %w", err)
	}
	// Protect feedback rows that are still reversible inside their undo window.
	protected := func(id string) bool {
		var n int
		err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM dismiss_operations
			 WHERE feedback_id = ? AND state = ? AND undo_expires_at > ?`,
			id, DismissOperationCommitted, now).Scan(&n)
		return err == nil && n > 0
	}
	trimTalker := func(talker, account string) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT id FROM dismiss_feedback
			 WHERE source_account = ? AND source_talker = ?
			 ORDER BY updated_at ASC, id ASC`, account, talker)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		excess := len(ids) - MaxFeedbackPerTalker
		for _, id := range ids {
			if excess <= 0 {
				break
			}
			if protected(id) {
				continue
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM dismiss_feedback WHERE id = ?`, id); err != nil {
				return err
			}
			excess--
		}
		return nil
	}
	// Per-talker caps.
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT source_account, source_talker FROM dismiss_feedback ORDER BY source_account ASC, source_talker ASC`)
	if err != nil {
		return fmt.Errorf("store: list feedback scopes for cap: %w", err)
	}
	type scope struct{ account, talker string }
	var scopes []scope
	for rows.Next() {
		var sc scope
		if err := rows.Scan(&sc.account, &sc.talker); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: scan feedback scope: %w", err)
		}
		scopes = append(scopes, sc)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: close feedback scopes: %w", err)
	}
	for _, sc := range scopes {
		if err := trimTalker(sc.talker, sc.account); err != nil {
			return fmt.Errorf("store: trim talker feedback: %w", err)
		}
	}
	// Per-account cap (oldest first, protected rows skipped).
	rows, err = tx.QueryContext(ctx,
		`SELECT id, source_account FROM dismiss_feedback ORDER BY updated_at ASC, id ASC`)
	if err != nil {
		return fmt.Errorf("store: list feedback for account cap: %w", err)
	}
	countByAccount := map[string]int{}
	type fbID struct{ id, account string }
	var all []fbID
	for rows.Next() {
		var item fbID
		if err := rows.Scan(&item.id, &item.account); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: scan feedback for account cap: %w", err)
		}
		countByAccount[item.account]++
		all = append(all, item)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: close feedback for account cap: %w", err)
	}
	for _, item := range all {
		if countByAccount[item.account] <= MaxFeedbackPerAccount {
			continue
		}
		if protected(item.id) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM dismiss_feedback WHERE id = ?`, item.id); err != nil {
			return fmt.Errorf("store: delete over-cap feedback: %w", err)
		}
		countByAccount[item.account]--
	}
	return nil
}

// Now is exposed for tests that need the store clock consistency.
func (s *Store) Now() time.Time { return s.now() }

// ListDismissFeedbackCandidates returns the deterministic same-account,
// same-chat active feedback candidates used by retrieval. The query is bounded
// to the most recently updated 30 rows in stable (updated_at DESC, id ASC)
// order; scoring, ranking and dedup happen in the pipeline.
func (s *Store) ListDismissFeedbackCandidates(ctx context.Context, account, talker string, now int64, limit int) ([]DismissFeedback, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if account == "" || talker == "" {
		return nil, fmt.Errorf("%w: account and talker are required", ErrInvalidInput)
	}
	if limit <= 0 || limit > 30 {
		limit = 30
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+dismissFeedbackColumns+` FROM dismiss_feedback
		WHERE source_account = ? AND source_talker = ? AND scope = ? AND expires_at > ?
		ORDER BY updated_at DESC, id ASC LIMIT ?`,
		account, talker, FeedbackScopeSameChat, now, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list dismiss feedback candidates: %w", err)
	}
	defer rows.Close()
	out := []DismissFeedback{}
	for rows.Next() {
		item, serr := scanDismissFeedback(rows)
		if serr != nil {
			return nil, fmt.Errorf("store: scan dismiss feedback candidate: %w", serr)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate dismiss feedback candidates: %w", err)
	}
	return out, nil
}
