package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"wx-todo-studio/core/internal/wechat"
)

// GetDecryptState returns (nil, nil) when no decrypt cache row exists.
func (s *Store) GetDecryptState(ctx context.Context, account, rel string) (*wechat.DecryptState, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	rel = strings.TrimSpace(rel)
	if account == "" || rel == "" {
		return nil, fmt.Errorf("%w: account and rel are required", ErrInvalidInput)
	}
	var st wechat.DecryptState
	err := s.db.QueryRowContext(ctx, `SELECT account, rel_path, db_size, db_mtime_ns, wal_size, wal_mtime_ns,
		plain_path, plain_size, mode, updated_at FROM db_decrypt_state WHERE account = ? AND rel_path = ?`,
		account, rel,
	).Scan(&st.Account, &st.RelPath, &st.DBSize, &st.DBMtimeNS, &st.WALSize, &st.WALMtimeNS,
		&st.PlainPath, &st.PlainSize, &st.Mode, &st.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get decrypt state: %w", err)
	}
	return &st, nil
}

// UpsertDecryptState stores the incremental decryption cache row.
func (s *Store) UpsertDecryptState(ctx context.Context, st wechat.DecryptState) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	st.Account = strings.TrimSpace(st.Account)
	st.RelPath = strings.TrimSpace(st.RelPath)
	if st.Account == "" || st.RelPath == "" {
		return fmt.Errorf("%w: account and rel_path are required", ErrInvalidInput)
	}
	if st.UpdatedAt <= 0 {
		st.UpdatedAt = s.now().Unix()
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO db_decrypt_state
			(account, rel_path, db_size, db_mtime_ns, wal_size, wal_mtime_ns, plain_path, plain_size, mode, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(account, rel_path) DO UPDATE SET
				db_size = excluded.db_size,
				db_mtime_ns = excluded.db_mtime_ns,
				wal_size = excluded.wal_size,
				wal_mtime_ns = excluded.wal_mtime_ns,
				plain_path = excluded.plain_path,
				plain_size = excluded.plain_size,
				mode = excluded.mode,
				updated_at = excluded.updated_at`,
			st.Account, st.RelPath, st.DBSize, st.DBMtimeNS, st.WALSize, st.WALMtimeNS,
			st.PlainPath, st.PlainSize, st.Mode, st.UpdatedAt,
		)
		if err != nil {
			return fmt.Errorf("store: upsert decrypt state: %w", err)
		}
		return nil
	})
}

// DeleteDecryptState removes one decrypt cache row (idempotent when absent).
func (s *Store) DeleteDecryptState(ctx context.Context, account, rel string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	account = strings.TrimSpace(account)
	rel = strings.TrimSpace(rel)
	if account == "" || rel == "" {
		return fmt.Errorf("%w: account and rel are required", ErrInvalidInput)
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM db_decrypt_state WHERE account = ? AND rel_path = ?`, account, rel); err != nil {
			return fmt.Errorf("store: delete decrypt state: %w", err)
		}
		return nil
	})
}

// ListDecryptStates lists decrypt cache rows for an account.
func (s *Store) ListDecryptStates(ctx context.Context, account string) ([]wechat.DecryptState, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return nil, fmt.Errorf("%w: account is required", ErrInvalidInput)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT account, rel_path, db_size, db_mtime_ns, wal_size, wal_mtime_ns,
		plain_path, plain_size, mode, updated_at FROM db_decrypt_state WHERE account = ? ORDER BY rel_path ASC`, account)
	if err != nil {
		return nil, fmt.Errorf("store: list decrypt states: %w", err)
	}
	defer rows.Close()
	out := []wechat.DecryptState{}
	for rows.Next() {
		var st wechat.DecryptState
		if err := rows.Scan(&st.Account, &st.RelPath, &st.DBSize, &st.DBMtimeNS, &st.WALSize, &st.WALMtimeNS,
			&st.PlainPath, &st.PlainSize, &st.Mode, &st.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan decrypt state: %w", err)
		}
		out = append(out, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate decrypt states: %w", err)
	}
	return out, nil
}
