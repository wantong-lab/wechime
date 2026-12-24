package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Watermark tracks the processed message position for one account+talker.
type Watermark struct {
	Account   string `json:"account"`
	Talker    string `json:"talker"`
	LastSeq   int64  `json:"last_seq"`
	LastTS    int64  `json:"last_ts"`
	UpdatedAt int64  `json:"updated_at"`
}

// GetWatermark returns (nil, nil) when no watermark exists yet.
func (s *Store) GetWatermark(ctx context.Context, account, talker string) (*Watermark, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if account == "" || talker == "" {
		return nil, fmt.Errorf("%w: account and talker are required", ErrInvalidInput)
	}
	var w Watermark
	err := s.db.QueryRowContext(ctx,
		"SELECT account, talker, last_seq, last_ts, updated_at FROM session_watermarks WHERE account = ? AND talker = ?",
		account, talker,
	).Scan(&w.Account, &w.Talker, &w.LastSeq, &w.LastTS, &w.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("store: get watermark: %w", err)
	}
	return &w, nil
}

// ListWatermarks lists watermarks for an account ordered by talker.
func (s *Store) ListWatermarks(ctx context.Context, account string) ([]Watermark, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return nil, fmt.Errorf("%w: account is required", ErrInvalidInput)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT account, talker, last_seq, last_ts, updated_at FROM session_watermarks WHERE account = ? ORDER BY talker ASC",
		account,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list watermarks: %w", err)
	}
	defer rows.Close()
	out := []Watermark{}
	for rows.Next() {
		var w Watermark
		if err := rows.Scan(&w.Account, &w.Talker, &w.LastSeq, &w.LastTS, &w.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan watermark: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate watermarks: %w", err)
	}
	return out, nil
}

// AdvanceWatermark monotonically advances a talker's watermark comparing the
// pair (last_ts, last_seq) lexicographically: a newer create_time always wins
// (adopting its own sort_seq even when numerically lower), and within the same
// create_time only a strictly greater sort_seq advances. Lower/equal positions
// never roll back an existing watermark (per-account, per-talker independent).
// It returns true when the stored watermark increased or was first created.
func (s *Store) AdvanceWatermark(ctx context.Context, account, talker string, lastSeq, lastTS int64) (bool, error) {
	if err := s.ensureOpen(); err != nil {
		return false, err
	}
	account = strings.TrimSpace(account)
	talker = strings.TrimSpace(talker)
	if account == "" || talker == "" {
		return false, fmt.Errorf("%w: account and talker are required", ErrInvalidInput)
	}
	if lastSeq < 0 {
		lastSeq = 0
	}
	if lastTS < 0 {
		lastTS = 0
	}
	if lastSeq == 0 && lastTS == 0 {
		return false, nil
	}
	now := s.now().Unix()
	changed := false
	err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
		var oldSeq, oldTS int64
		err := tx.QueryRowContext(ctx,
			"SELECT last_seq, last_ts FROM session_watermarks WHERE account = ? AND talker = ?",
			account, talker,
		).Scan(&oldSeq, &oldTS)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO session_watermarks(account, talker, last_seq, last_ts, updated_at) VALUES(?,?,?,?,?)",
				account, talker, lastSeq, lastTS, now,
			); err != nil {
				return fmt.Errorf("store: insert watermark: %w", err)
			}
			changed = true
			return nil
		case err != nil:
			return fmt.Errorf("store: load watermark: %w", err)
		}
		advance := oldTS == 0 && lastTS > 0 ||
			lastTS > oldTS ||
			(lastTS == oldTS && lastSeq > oldSeq)
		if !advance {
			return nil
		}
		newSeq, newTS := lastSeq, lastTS
		if _, err := tx.ExecContext(ctx,
			"UPDATE session_watermarks SET last_seq = ?, last_ts = ?, updated_at = ? WHERE account = ? AND talker = ?",
			newSeq, newTS, now, account, talker,
		); err != nil {
			return fmt.Errorf("store: update watermark: %w", err)
		}
		changed = true
		return nil
	})
	return changed, err
}
