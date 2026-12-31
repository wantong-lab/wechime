package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"wx-todo-studio/core/internal/redact"
	"wx-todo-studio/core/internal/ulid"
)

// Task is the persisted to-do item. Computed lead-time fields are populated
// by the API/pipeline enrichment layer and left zero by the store.
type Task struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	Status           string `json:"status"`
	Priority         string `json:"priority"`
	Platform         string `json:"platform"`
	SourceType       string `json:"source_type"`
	SourceAccount    string `json:"source_account,omitempty"`
	SourceTalker     string `json:"source_talker,omitempty"`
	SourceTalkerName string `json:"source_talker_name,omitempty"`
	// SourceTalkerDisplayName is a non-persisted output projection for unnamed
	// @chatroom talks; persisted SourceTalkerName stays raw.
	SourceTalkerDisplayName string `json:"source_talker_display_name,omitempty"`
	SourceSeq               int64  `json:"source_seq,omitempty"`
	SourceTime              int64  `json:"source_time,omitempty"`
	OriginSourceSeq         int64  `json:"origin_source_seq"`
	OriginSourceTime        int64  `json:"origin_source_time"`
	Deadline                string `json:"deadline"`
	DeadlineAt              int64  `json:"deadline_at,omitempty"`
	DeadlineDate            string `json:"deadline_date,omitempty"`
	DeadlineTime            string `json:"deadline_time,omitempty"`
	LeadDays                int    `json:"lead_days"`
	LeadCategory            string `json:"lead_category"`
	EarlyStartDate          string `json:"early_start_date,omitempty"`
	DedupHash               string `json:"dedup_hash,omitempty"`
	CreatedAt               int64  `json:"created_at"`
	UpdatedAt               int64  `json:"updated_at"`
	CompletedAt             int64  `json:"completed_at,omitempty"`

	// Computed (not persisted) urgency metadata.
	IsExpired         bool     `json:"is_expired"`
	IsInAdvanceWindow bool     `json:"is_in_advance_window"`
	AdvanceBucket     string   `json:"advance_bucket,omitempty"`
	AdvanceBadge      string   `json:"advance_badge,omitempty"`
	DaysLeft          *int     `json:"days_left,omitempty"`
	HoursLeft         *float64 `json:"hours_left,omitempty"`
	// TaskRevision is a non-persisted SHA-256 digest of all persisted fields,
	// attached by the API layer to task read/write responses.
	TaskRevision string `json:"task_revision,omitempty"`
}

// TaskPatch applies partial updates; nil fields are unchanged.
type TaskPatch struct {
	Title            *string
	Detail           *string
	Status           *string
	Priority         *string
	Platform         *string
	Deadline         *string
	DeadlineAt       *int64
	DeadlineDate     *string
	DeadlineTime     *string
	LeadDays         *int
	LeadCategory     *string
	EarlyStartDate   *string
	DedupHash        *string
	SourceTalkerName *string
}

// TaskFilter controls ListTasks filtering, sorting and pagination.
type TaskFilter struct {
	Status     string
	Priority   string
	Platform   string
	SourceType string
	Search     string
	Sort       string
	Limit      int
	Offset     int
	Now        time.Time
}

const taskColumns = `id, title, detail, status, priority, platform, source_type,
	source_account, source_talker, source_talker_name, source_seq, source_time,
	origin_source_seq, origin_source_time,
	deadline, deadline_at, deadline_date, deadline_time, lead_days, lead_category,
	early_start_date, dedup_hash, created_at, updated_at, completed_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanTask(sc scanner) (Task, error) {
	var t Task
	err := sc.Scan(
		&t.ID, &t.Title, &t.Detail, &t.Status, &t.Priority, &t.Platform, &t.SourceType,
		&t.SourceAccount, &t.SourceTalker, &t.SourceTalkerName, &t.SourceSeq, &t.SourceTime,
		&t.OriginSourceSeq, &t.OriginSourceTime,
		&t.Deadline, &t.DeadlineAt, &t.DeadlineDate, &t.DeadlineTime, &t.LeadDays, &t.LeadCategory,
		&t.EarlyStartDate, &t.DedupHash, &t.CreatedAt, &t.UpdatedAt, &t.CompletedAt,
	)
	return t, err
}

func normalizeStatus(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "todo", "open", "active":
		return "todo", nil
	case "doing", "in_progress", "in-progress":
		return "doing", nil
	case "done", "completed", "complete":
		return "done", nil
	default:
		return "", fmt.Errorf("%w: status must be todo, doing or done", ErrInvalidInput)
	}
}

func normalizePriority(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "normal", "medium", "med":
		return "normal", nil
	case "high", "urgent":
		return "high", nil
	case "low":
		return "low", nil
	default:
		return "", fmt.Errorf("%w: priority must be high, normal or low", ErrInvalidInput)
	}
}

func (s *Store) normalizeTask(t *Task, now time.Time) error {
	t.ID = strings.TrimSpace(t.ID)
	// Scrub secret-looking tokens BEFORE length validation/storage so tasks
	// never persist raw credentials from any write path (Create/Update/API).
	t.Title = strings.TrimSpace(redact.Scrub(strings.TrimSpace(t.Title)))
	t.Detail = strings.TrimSpace(redact.Scrub(strings.TrimSpace(t.Detail)))
	if t.Title == "" {
		return fmt.Errorf("%w: title must not be empty", ErrInvalidInput)
	}
	if len(t.Title) > 500 {
		return fmt.Errorf("%w: title is too long", ErrInvalidInput)
	}
	if len(t.Detail) > 20000 {
		return fmt.Errorf("%w: detail is too long", ErrInvalidInput)
	}
	st, err := normalizeStatus(t.Status)
	if err != nil {
		return err
	}
	t.Status = st
	pr, err := normalizePriority(t.Priority)
	if err != nil {
		return err
	}
	t.Priority = pr
	t.Platform = strings.ToLower(strings.TrimSpace(t.Platform))
	if t.Platform == "" {
		t.Platform = "macos"
	}
	t.SourceType = strings.ToLower(strings.TrimSpace(t.SourceType))
	if t.SourceType == "" {
		t.SourceType = "manual"
	}
	t.SourceAccount = strings.TrimSpace(t.SourceAccount)
	t.SourceTalker = strings.TrimSpace(t.SourceTalker)
	t.SourceTalkerName = strings.TrimSpace(t.SourceTalkerName)
	t.Deadline = strings.TrimSpace(redact.Scrub(strings.TrimSpace(t.Deadline)))
	t.DeadlineDate = strings.TrimSpace(t.DeadlineDate)
	t.DeadlineTime = strings.TrimSpace(t.DeadlineTime)
	t.EarlyStartDate = strings.TrimSpace(t.EarlyStartDate)
	t.LeadCategory = strings.TrimSpace(t.LeadCategory)
	if t.LeadCategory == "" {
		t.LeadCategory = "none"
	}
	if t.LeadDays < 0 {
		return fmt.Errorf("%w: lead_days must not be negative", ErrInvalidInput)
	}
	if t.DeadlineAt < 0 {
		return fmt.Errorf("%w: deadline_at must not be negative", ErrInvalidInput)
	}
	if t.SourceSeq < 0 || t.SourceTime < 0 {
		return fmt.Errorf("%w: source seq/time must not be negative", ErrInvalidInput)
	}
	if t.OriginSourceSeq < 0 || t.OriginSourceTime < 0 {
		return fmt.Errorf("%w: origin source seq/time must not be negative", ErrInvalidInput)
	}
	t.DedupHash = strings.TrimSpace(t.DedupHash)
	if len(t.DedupHash) > 128 {
		return fmt.Errorf("%w: dedup_hash is too long", ErrInvalidInput)
	}
	if t.CreatedAt <= 0 {
		t.CreatedAt = now.Unix()
	}
	if t.UpdatedAt <= 0 {
		t.UpdatedAt = t.CreatedAt
	}
	if t.ID == "" {
		t.ID = ulid.New()
	}
	if len(t.ID) > 64 {
		return fmt.Errorf("%w: id is too long", ErrInvalidInput)
	}
	if t.Status == "done" {
		if t.CompletedAt <= 0 {
			t.CompletedAt = now.Unix()
		}
	} else {
		t.CompletedAt = 0
	}
	return nil
}

// CreateTask validates and inserts a task. Active dedup_hash conflicts return
// *DuplicateTaskError (errors.Is(err, ErrDuplicateTask)).
func (s *Store) CreateTask(ctx context.Context, in Task) (Task, error) {
	if err := s.ensureOpen(); err != nil {
		return Task{}, err
	}
	now := s.now()
	t := in
	if err := s.normalizeTask(&t, now); err != nil {
		return Task{}, err
	}
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		if t.DedupHash != "" {
			var existingID string
			err := tx.QueryRowContext(ctx,
				"SELECT id FROM tasks WHERE dedup_hash = ? AND dedup_hash <> '' AND status <> 'done' LIMIT 1",
				t.DedupHash,
			).Scan(&existingID)
			switch {
			case err == nil:
				return &DuplicateTaskError{ExistingID: existingID}
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("store: check duplicate task: %w", err)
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
				return &DuplicateTaskError{ExistingID: ""}
			}
			return fmt.Errorf("store: insert task: %w", err)
		}
		return nil
	})
	if err != nil {
		return Task{}, err
	}
	return t, nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint failed")
}

// GetTask returns one task by ID.
func (s *Store) GetTask(ctx context.Context, id string) (*Task, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id)
	t, err := scanTask(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("store: get task: %w", err)
	}
	return &t, nil
}

// UpdateTask applies patch fields atomically and returns the updated task.
func (s *Store) UpdateTask(ctx context.Context, id string, patch TaskPatch) (Task, error) {
	return s.UpdateTaskWith(ctx, id, func(existing *Task) error {
		if patch.Title != nil {
			existing.Title = *patch.Title
		}
		if patch.Detail != nil {
			existing.Detail = *patch.Detail
		}
		if patch.Priority != nil {
			existing.Priority = *patch.Priority
		}
		if patch.Platform != nil {
			existing.Platform = *patch.Platform
		}
		if patch.Deadline != nil {
			existing.Deadline = *patch.Deadline
		}
		if patch.DeadlineAt != nil {
			existing.DeadlineAt = *patch.DeadlineAt
		}
		if patch.DeadlineDate != nil {
			existing.DeadlineDate = *patch.DeadlineDate
		}
		if patch.DeadlineTime != nil {
			existing.DeadlineTime = *patch.DeadlineTime
		}
		if patch.LeadDays != nil {
			existing.LeadDays = *patch.LeadDays
		}
		if patch.LeadCategory != nil {
			existing.LeadCategory = *patch.LeadCategory
		}
		if patch.EarlyStartDate != nil {
			existing.EarlyStartDate = *patch.EarlyStartDate
		}
		if patch.DedupHash != nil {
			existing.DedupHash = *patch.DedupHash
		}
		if patch.SourceTalkerName != nil {
			existing.SourceTalkerName = *patch.SourceTalkerName
		}
		if patch.Status != nil {
			existing.Status = *patch.Status
		}
		return nil
	})
}

// UpdateTaskWith loads the task, applies mutate inside the serialized write
// transaction, and persists it atomically. Derived fields (lead-time metadata,
// completion timestamps, dedup checks) are therefore computed from the same
// consistent row state, preventing lost updates under concurrent PATCH calls.
func (s *Store) UpdateTaskWith(ctx context.Context, id string, mutate func(*Task) error) (Task, error) {
	if err := s.ensureOpen(); err != nil {
		return Task{}, err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return Task{}, ErrNotFound
	}
	now := s.now()
	var out Task
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ?`, id)
		existing, err := scanTask(row)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("store: load task for update: %w", err)
		}
		oldStatus := existing.Status
		oldCompleted := existing.CompletedAt
		// Immutable origin anchors: ordinary edits/progress updates may move
		// SourceSeq/SourceTime, but can never overwrite the original anchor.
		originSeq := existing.OriginSourceSeq
		originTime := existing.OriginSourceTime
		if mutate != nil {
			if err := mutate(&existing); err != nil {
				return err
			}
		}
		existing.ID = id // primary key is immutable
		existing.OriginSourceSeq = originSeq
		existing.OriginSourceTime = originTime
		// Normalize first so status aliases are resolved before completion logic.
		st, err := normalizeStatus(existing.Status)
		if err != nil {
			return err
		}
		existing.Status = st
		if st == "done" {
			if oldStatus != "done" || oldCompleted == 0 {
				existing.CompletedAt = now.Unix()
			} else {
				existing.CompletedAt = oldCompleted
			}
		} else {
			existing.CompletedAt = 0
		}
		existing.UpdatedAt = now.Unix()
		if err := s.normalizeTask(&existing, now); err != nil {
			return err
		}
		// normalizeTask resets UpdatedAt only when zero; keep completion semantics.
		if existing.Status == "done" && existing.CompletedAt == 0 {
			existing.CompletedAt = now.Unix()
		}
		if existing.Status != "done" {
			existing.CompletedAt = 0
		}
		if existing.DedupHash != "" && existing.Status != "done" {
			var otherID string
			err := tx.QueryRowContext(ctx,
				"SELECT id FROM tasks WHERE dedup_hash = ? AND id <> ? AND dedup_hash <> '' AND status <> 'done' LIMIT 1",
				existing.DedupHash, existing.ID,
			).Scan(&otherID)
			switch {
			case err == nil:
				return &DuplicateTaskError{ExistingID: otherID}
			case !errors.Is(err, sql.ErrNoRows):
				return fmt.Errorf("store: check duplicate task: %w", err)
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE tasks SET
			title=?, detail=?, status=?, priority=?, platform=?, source_type=?,
			source_account=?, source_talker=?, source_talker_name=?, source_seq=?, source_time=?,
			origin_source_seq=?, origin_source_time=?,
			deadline=?, deadline_at=?, deadline_date=?, deadline_time=?, lead_days=?, lead_category=?,
			early_start_date=?, dedup_hash=?, created_at=?, updated_at=?, completed_at=?
			WHERE id=?`,
			existing.Title, existing.Detail, existing.Status, existing.Priority, existing.Platform, existing.SourceType,
			existing.SourceAccount, existing.SourceTalker, existing.SourceTalkerName, existing.SourceSeq, existing.SourceTime,
			existing.OriginSourceSeq, existing.OriginSourceTime,
			existing.Deadline, existing.DeadlineAt, existing.DeadlineDate, existing.DeadlineTime, existing.LeadDays, existing.LeadCategory,
			existing.EarlyStartDate, existing.DedupHash, existing.CreatedAt, existing.UpdatedAt, existing.CompletedAt,
			existing.ID,
		)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return &DuplicateTaskError{}
			}
			return fmt.Errorf("store: update task: %w", err)
		}
		out = existing
		return nil
	})
	if err != nil {
		return Task{}, err
	}
	return out, nil
}

// DeleteTask removes a task by ID.
func (s *Store) DeleteTask(ctx context.Context, id string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return ErrNotFound
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE id = ?", id)
		if err != nil {
			return fmt.Errorf("store: delete task: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: delete task rows: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ClearDone deletes all completed tasks and returns the deleted count.
func (s *Store) ClearDone(ctx context.Context) (int64, error) {
	if err := s.ensureOpen(); err != nil {
		return 0, err
	}
	var deleted int64
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM tasks WHERE status = 'done'")
		if err != nil {
			return fmt.Errorf("store: clear done tasks: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: clear done rows: %w", err)
		}
		deleted = n
		return nil
	})
	return deleted, err
}

// BulkUpdateTasks atomically applies action ("done", "todo" or "delete") to
// all given task IDs inside a single SQLite transaction. IDs are trimmed and
// deduplicated; missing IDs are ignored. It returns the number of matched rows
// affected.
func (s *Store) BulkUpdateTasks(ctx context.Context, ids []string, action string) (int64, error) {
	affected, _, err := s.BulkUpdateTasksDetailed(ctx, ids, action)
	return affected, err
}

// BulkUpdateTasksDetailed is BulkUpdateTasks returning both the exact count
// and the IDs of rows actually modified/deleted in statement order.
func (s *Store) BulkUpdateTasksDetailed(ctx context.Context, ids []string, action string) (int64, []string, error) {
	if err := s.ensureOpen(); err != nil {
		return 0, nil, err
	}
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "done", "todo", "delete":
	default:
		return 0, nil, fmt.Errorf("%w: action must be done, todo or delete", ErrInvalidInput)
	}
	cleaned := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			return 0, nil, fmt.Errorf("%w: task id must not be empty", ErrInvalidInput)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleaned = append(cleaned, id)
	}
	if len(cleaned) == 0 {
		return 0, nil, fmt.Errorf("%w: ids must not be empty", ErrInvalidInput)
	}
	now := s.now().Unix()
	var affected int64
	affectedIDs := make([]string, 0, len(cleaned))
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		var stmt *sql.Stmt
		var err error
		switch action {
		case "delete":
			stmt, err = tx.PrepareContext(ctx, `DELETE FROM tasks WHERE id = ?`)
		case "done":
			stmt, err = tx.PrepareContext(ctx, `UPDATE tasks SET
				status = 'done',
				completed_at = CASE WHEN status = 'done' AND completed_at > 0 THEN completed_at ELSE ? END,
				updated_at = ?
				WHERE id = ?`)
		case "todo":
			stmt, err = tx.PrepareContext(ctx, `UPDATE tasks SET
				status = 'todo', completed_at = 0, updated_at = ?
				WHERE id = ?`)
		}
		if err != nil {
			return fmt.Errorf("store: prepare bulk %s: %w", action, err)
		}
		defer stmt.Close()
		for _, id := range cleaned {
			var res sql.Result
			var execErr error
			switch action {
			case "delete":
				res, execErr = stmt.ExecContext(ctx, id)
			case "done":
				res, execErr = stmt.ExecContext(ctx, now, now, id)
			case "todo":
				res, execErr = stmt.ExecContext(ctx, now, id)
			}
			if execErr != nil {
				if action == "todo" && isUniqueConstraintErr(execErr) {
					return &DuplicateTaskError{}
				}
				return fmt.Errorf("store: bulk %s task: %w", action, execErr)
			}
			n, rowsErr := res.RowsAffected()
			if rowsErr != nil {
				return fmt.Errorf("store: bulk rows affected: %w", rowsErr)
			}
			if n > 0 {
				affected += n
				affectedIDs = append(affectedIDs, id)
			}
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return affected, affectedIDs, nil
}

// ListTasks returns filtered/sorted/paginated tasks and the pre-pagination count.
func (s *Store) ListTasks(ctx context.Context, f TaskFilter) ([]Task, int, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, 0, err
	}
	now := f.Now
	if now.IsZero() {
		now = s.now()
	}
	where := make([]string, 0, 4)
	args := make([]any, 0, 4)
	if status := strings.ToLower(strings.TrimSpace(f.Status)); status != "" && status != "all" {
		switch status {
		case "open", "active":
			where = append(where, "status <> 'done'")
		case "completed":
			where = append(where, "status = 'done'")
		case "todo", "doing", "done":
			where = append(where, "status = ?")
			args = append(args, status)
		default:
			return nil, 0, fmt.Errorf("%w: invalid status filter", ErrInvalidInput)
		}
	}
	if prio := strings.ToLower(strings.TrimSpace(f.Priority)); prio != "" && prio != "all" {
		p, err := normalizePriority(prio)
		if err != nil {
			return nil, 0, err
		}
		where = append(where, "priority = ?")
		args = append(args, p)
	}
	if plat := strings.ToLower(strings.TrimSpace(f.Platform)); plat != "" {
		where = append(where, "platform = ?")
		args = append(args, plat)
	}
	if src := strings.ToLower(strings.TrimSpace(f.SourceType)); src != "" {
		switch src {
		case "wechat", "manual":
			where = append(where, "source_type = ?")
			args = append(args, src)
		default:
			return nil, 0, fmt.Errorf("%w: source_type must be wechat or manual", ErrInvalidInput)
		}
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		pat := "%" + escapeLike(strings.ToLower(search)) + "%"
		where = append(where,
			`(lower(title) LIKE ? ESCAPE '\' OR lower(detail) LIKE ? ESCAPE '\' OR lower(source_talker_name) LIKE ? ESCAPE '\' OR lower(source_talker) LIKE ? ESCAPE '\')`)
		args = append(args, pat, pat, pat, pat)
	}
	query := `SELECT ` + taskColumns + ` FROM tasks`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list tasks: %w", err)
	}
	defer rows.Close()
	tasks := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("store: scan task: %w", err)
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store: iterate tasks: %w", err)
	}
	sortTasks(tasks, f.Sort, now)
	total := len(tasks)
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		return []Task{}, total, nil
	}
	tasks = tasks[offset:]
	if f.Limit > 0 && len(tasks) > f.Limit {
		tasks = tasks[:f.Limit]
	}
	return tasks, total, nil
}

// CountDoneTasks returns the total number of status='done' tasks across the
// entire database, independent of pagination or list filters.
func (s *Store) CountDoneTasks(ctx context.Context) (int, error) {
	if err := s.ensureOpen(); err != nil {
		return 0, err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE status = 'done'").Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count done tasks: %w", err)
	}
	return n, nil
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func prioRank(p string) int {
	switch strings.ToLower(p) {
	case "high":
		return 0
	case "low":
		return 2
	default:
		return 1
	}
}

func parseTimeMinutes(hhmm string) int {
	hhmm = strings.TrimSpace(hhmm)
	if hhmm == "" {
		return 1440
	}
	parts := strings.Split(hhmm, ":")
	if len(parts) < 2 {
		return 1440
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 1440
	}
	return h*60 + m
}

// sortTasks sorts in place according to the requested sort mode.
func sortTasks(tasks []Task, mode string, now time.Time) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	switch mode {
	case "created", "created_at", "newest":
		sort.SliceStable(tasks, func(i, j int) bool {
			if tasks[i].CreatedAt != tasks[j].CreatedAt {
				return tasks[i].CreatedAt > tasks[j].CreatedAt
			}
			return tasks[i].ID > tasks[j].ID
		})
	case "updated", "updated_at":
		sort.SliceStable(tasks, func(i, j int) bool {
			if tasks[i].UpdatedAt != tasks[j].UpdatedAt {
				return tasks[i].UpdatedAt > tasks[j].UpdatedAt
			}
			return tasks[i].ID > tasks[j].ID
		})
	case "priority":
		sort.SliceStable(tasks, func(i, j int) bool {
			ri, rj := prioRank(tasks[i].Priority), prioRank(tasks[j].Priority)
			if ri != rj {
				return ri < rj
			}
			ki, kj := leadSortKey(tasks[i], now), leadSortKey(tasks[j], now)
			return compareLeadKeys(ki, kj) < 0
		})
	case "deadline":
		sort.SliceStable(tasks, func(i, j int) bool {
			ki, kj := deadlineSortKey(tasks[i], now), deadlineSortKey(tasks[j], now)
			return compareDeadlineKeys(ki, kj) < 0
		})
	case "title":
		sort.SliceStable(tasks, func(i, j int) bool {
			ti, tj := strings.ToLower(tasks[i].Title), strings.ToLower(tasks[j].Title)
			if ti != tj {
				return ti < tj
			}
			return tasks[i].ID < tasks[j].ID
		})
	default: // lead_time — advance-window and due-today tasks first, done last
		sort.SliceStable(tasks, func(i, j int) bool {
			return compareLeadKeys(leadSortKey(tasks[i], now), leadSortKey(tasks[j], now)) < 0
		})
	}
}

type leadKey struct {
	bucket      int
	date        string
	timeMin     int
	extra       int
	urgencies   int
	prio        int
	id          string
	completedAt int64
	updatedAt   int64
}

type deadlineKey struct {
	hasDeadline bool
	date        string
	timeMin     int
	prio        int
	done        bool
	id          string
}

func leadSortKey(t Task, now time.Time) leadKey {
	k := leadKey{prio: prioRank(t.Priority), id: t.ID, completedAt: t.CompletedAt, updatedAt: t.UpdatedAt}
	today := now.Format("2006-01-02")
	if t.Status == "done" {
		k.bucket = 5
		return k
	}
	date := t.DeadlineDate
	hasDeadline := date != "" || t.DeadlineAt > 0
	if hasDeadline && date == "" {
		date = time.Unix(t.DeadlineAt, 0).Format("2006-01-02")
	}
	timeMin := parseTimeMinutes(t.DeadlineTime)
	if !hasDeadline {
		k.bucket = 3
		k.urgencies = 1
		if strings.Contains(t.Deadline, "尽快") || strings.EqualFold(t.Priority, "high") {
			k.urgencies = 0
		}
		return k
	}
	expired := false
	if t.DeadlineAt > 0 {
		expired = now.Unix() > t.DeadlineAt
	}
	if !expired && date < today {
		expired = true
	}
	k.date = date
	k.timeMin = timeMin
	early := t.EarlyStartDate
	if early == "" {
		early = date
	}
	k.extra = -t.LeadDays
	switch {
	case expired:
		k.bucket = 4
	case date == today:
		k.bucket = 0
	case today >= early && today <= date:
		k.bucket = 1
	default:
		k.bucket = 2
	}
	return k
}

func compareLeadKeys(a, b leadKey) int {
	if a.bucket != b.bucket {
		return cmpInt(a.bucket, b.bucket)
	}
	switch a.bucket {
	case 5: // done last
		if c := cmpInt64Desc(a.completedAt, b.completedAt); c != 0 {
			return c
		}
		if c := cmpInt64Desc(a.updatedAt, b.updatedAt); c != 0 {
			return c
		}
		return cmpStrDesc(a.id, b.id)
	case 4: // expired: most recently expired first (date descending)
		if c := cmpStrDesc(a.date, b.date); c != 0 {
			return c
		}
		if c := cmpInt(a.timeMin, b.timeMin); c != 0 {
			return c
		}
		if c := cmpInt(a.prio, b.prio); c != 0 {
			return c
		}
		return cmpStr(a.id, b.id)
	case 3: // undated: urgent first
		if c := cmpInt(a.urgencies, b.urgencies); c != 0 {
			return c
		}
		if c := cmpInt(a.prio, b.prio); c != 0 {
			return c
		}
		return cmpStr(a.id, b.id)
	case 1: // advance window: soonest deadline, then larger lead window
		if c := cmpStr(a.date, b.date); c != 0 {
			return c
		}
		if c := cmpInt(a.timeMin, b.timeMin); c != 0 {
			return c
		}
		if c := cmpInt(a.extra, b.extra); c != 0 {
			return c
		}
		if c := cmpInt(a.prio, b.prio); c != 0 {
			return c
		}
		return cmpStr(a.id, b.id)
	default: // today(0) / future(2)
		if c := cmpStr(a.date, b.date); c != 0 {
			return c
		}
		if c := cmpInt(a.timeMin, b.timeMin); c != 0 {
			return c
		}
		if c := cmpInt(a.prio, b.prio); c != 0 {
			return c
		}
		return cmpStr(a.id, b.id)
	}
}

func deadlineSortKey(t Task, now time.Time) deadlineKey {
	k := deadlineKey{prio: prioRank(t.Priority), done: t.Status == "done", id: t.ID}
	date := t.DeadlineDate
	if date == "" && t.DeadlineAt > 0 {
		date = time.Unix(t.DeadlineAt, 0).Format("2006-01-02")
	}
	if date != "" {
		k.hasDeadline = true
		k.date = date
		k.timeMin = parseTimeMinutes(t.DeadlineTime)
	}
	return k
}

func compareDeadlineKeys(a, b deadlineKey) int {
	if a.hasDeadline != b.hasDeadline {
		if a.hasDeadline {
			return -1
		}
		return 1
	}
	if a.hasDeadline {
		if c := cmpStr(a.date, b.date); c != 0 {
			return c
		}
		if c := cmpInt(a.timeMin, b.timeMin); c != 0 {
			return c
		}
	}
	if a.done != b.done {
		if !a.done {
			return -1
		}
		return 1
	}
	if c := cmpInt(a.prio, b.prio); c != 0 {
		return c
	}
	return cmpStr(a.id, b.id)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func cmpInt64Desc(a, b int64) int {
	switch {
	case a > b:
		return -1
	case a < b:
		return 1
	default:
		return 0
	}
}

func cmpStr(a, b string) int {
	return strings.Compare(a, b)
}

func cmpStrDesc(a, b string) int {
	return strings.Compare(b, a)
}
