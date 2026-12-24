package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// ReminderLink maps one local task to its Apple Reminders reminder.
type ReminderLink struct {
	TaskID     string `json:"task_id"`
	ReminderID string `json:"reminder_id"`
	ListName   string `json:"list_name"`
	LastStatus string `json:"last_status"`
	LastHash   string `json:"last_hash"`
	UpdatedAt  int64  `json:"updated_at"`
}

// ListReminderLinks returns all persisted task -> reminder links ordered by
// task ID.
func (s *Store) ListReminderLinks(ctx context.Context) ([]ReminderLink, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, reminder_id, list_name, last_status, last_hash, updated_at FROM task_reminders ORDER BY task_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list reminder links: %w", err)
	}
	defer rows.Close()
	out := []ReminderLink{}
	for rows.Next() {
		var l ReminderLink
		if err := rows.Scan(&l.TaskID, &l.ReminderID, &l.ListName, &l.LastStatus, &l.LastHash, &l.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan reminder link: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate reminder links: %w", err)
	}
	return out, nil
}

// UpsertReminderLink inserts or replaces the link for one task.
func (s *Store) UpsertReminderLink(ctx context.Context, link ReminderLink) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	link.TaskID = strings.TrimSpace(link.TaskID)
	link.ReminderID = strings.TrimSpace(link.ReminderID)
	link.ListName = strings.TrimSpace(link.ListName)
	link.LastStatus = strings.ToLower(strings.TrimSpace(link.LastStatus))
	if link.LastStatus == "" {
		link.LastStatus = "todo"
	}
	link.LastHash = strings.TrimSpace(link.LastHash)
	if link.TaskID == "" || link.ReminderID == "" {
		return fmt.Errorf("%w: task_id and reminder_id are required", ErrInvalidInput)
	}
	if link.UpdatedAt <= 0 {
		link.UpdatedAt = s.now().Unix()
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO task_reminders
			(task_id, reminder_id, list_name, last_status, last_hash, updated_at)
			VALUES (?,?,?,?,?,?)
			ON CONFLICT(task_id) DO UPDATE SET
				reminder_id = excluded.reminder_id,
				list_name = excluded.list_name,
				last_status = excluded.last_status,
				last_hash = excluded.last_hash,
				updated_at = excluded.updated_at`,
			link.TaskID, link.ReminderID, link.ListName, link.LastStatus, link.LastHash, link.UpdatedAt,
		)
		if err != nil {
			return fmt.Errorf("store: upsert reminder link: %w", err)
		}
		return nil
	})
}

// DeleteReminderLink removes the link for taskID (idempotent when absent).
func (s *Store) DeleteReminderLink(ctx context.Context, taskID string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return fmt.Errorf("%w: task_id is required", ErrInvalidInput)
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM task_reminders WHERE task_id = ?`, taskID); err != nil {
			return fmt.Errorf("store: delete reminder link: %w", err)
		}
		return nil
	})
}
