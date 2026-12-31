// Package store implements the single-writer SQLite WAL application store
// (tasks, per-session watermarks, decryption cache state and sync runs).
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

var (
	// ErrNotFound indicates the requested row does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrDuplicateTask indicates an active task with the same dedup hash exists.
	ErrDuplicateTask = errors.New("store: active duplicate task exists")
	// ErrInvalidInput indicates a validation failure.
	ErrInvalidInput = errors.New("store: invalid input")
	// ErrClosed indicates the store is closed.
	ErrClosed = errors.New("store: closed")
)

// DuplicateTaskError carries the existing active task ID.
type DuplicateTaskError struct {
	ExistingID string
}

func (e *DuplicateTaskError) Error() string {
	return "store: active duplicate task exists (" + e.ExistingID + ")"
}

// Unwrap allows errors.Is(err, ErrDuplicateTask).
func (e *DuplicateTaskError) Unwrap() error { return ErrDuplicateTask }

// Options tunes Store opening.
type Options struct {
	Now            func() time.Time
	BusyTimeoutMS  int
	MaxOpenConns   int
	DisableMigrate bool
}

// Store wraps the application SQLite database with serialized writes.
type Store struct {
	db      *sql.DB
	path    string
	now     func() time.Time
	writeMu sync.Mutex
	closed  atomic.Bool
}

// Open opens (or creates) the SQLite WAL store at path and applies migrations.
func Open(ctx context.Context, path string, opts ...Options) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: empty database path", ErrInvalidInput)
	}
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.BusyTimeoutMS <= 0 {
		o.BusyTimeoutMS = 5000
	}
	if o.MaxOpenConns <= 0 {
		o.MaxOpenConns = 4
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store: resolve db path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("store: create db dir: %w", err)
	}
	u := &url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	q := u.Query()
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", o.BusyTimeoutMS))
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store: open db: %w", err)
	}
	db.SetMaxOpenConns(o.MaxOpenConns)
	maxIdle := o.MaxOpenConns
	if maxIdle > 2 {
		maxIdle = 2
	}
	db.SetMaxIdleConns(maxIdle)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: ping db: %w", err)
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("store: enable WAL: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		_ = db.Close()
		return nil, fmt.Errorf("store: SQLite declined WAL mode (got %q)", mode)
	}
	s := &Store{db: db, path: abs, now: o.Now}
	if err := s.protectFiles(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if !o.DisableMigrate {
		if err := s.applyMigrations(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if !o.DisableMigrate {
		if err := s.withWriteTx(ctx, func(tx *sql.Tx) error {
			return s.maintainDismissDataTx(ctx, tx, s.now().Unix())
		}); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if err := s.protectFiles(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) protectFiles() error {
	for _, p := range []string{s.path, s.path + "-wal", s.path + "-shm"} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			if err := os.Chmod(p, 0o600); err != nil {
				return fmt.Errorf("store: chmod db files: %w", err)
			}
		}
	}
	return nil
}

// Path returns the absolute database file path.
func (s *Store) Path() string { return s.path }

// Close checkpoints WAL and closes the underlying database.
func (s *Store) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	err := s.db.Close()
	_ = s.protectFiles()
	return err
}

func (s *Store) ensureOpen() error {
	if s == nil || s.closed.Load() {
		return ErrClosed
	}
	return nil
}

// discardPinnedConn forces the connection pool to drop a connection whose
// transaction state could not be proven clean after a failed rollback.
func discardPinnedConn(conn *sql.Conn) {
	if conn == nil {
		return
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

// withWriteTx serializes all write transactions within the process.
//
// It pins one *sql.Conn and begins the transaction on it. database/sql marks a
// Tx done before calling driver.Commit, so when SQLite rejects COMMIT (for
// example a deferred foreign-key violation) Tx.Rollback returns ErrTxDone
// while the underlying connection is still inside an open transaction with
// uncommitted rows. Those rows must never leak to later reads/retries, so we
// explicitly issue ROLLBACK on the pinned connection (and discard the
// connection if that rollback cannot be confirmed).
func (s *Store) withWriteTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.closed.Load() {
		return ErrClosed
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("store: begin write tx: %w", err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin write tx: %w", err)
	}
	if err := fn(tx); err != nil {
		if rerr := tx.Rollback(); rerr != nil && !errors.Is(rerr, sql.ErrTxDone) {
			discardPinnedConn(conn)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		rolledBack := false
		if rerr := tx.Rollback(); rerr == nil {
			rolledBack = true
		} else if errors.Is(rerr, sql.ErrTxDone) {
			// COMMIT was attempted and failed: SQLite leaves the transaction
			// open on this connection. Roll it back explicitly.
			if _, execErr := conn.ExecContext(context.Background(), "ROLLBACK"); execErr == nil {
				rolledBack = true
			}
		}
		if !rolledBack {
			discardPinnedConn(conn)
		}
		return fmt.Errorf("store: commit write tx: %w", err)
	}
	return nil
}

type migration struct {
	version int
	name    string
	sql     string
}

func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("store: read embedded migrations: %w", err)
	}
	var out []migration
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".sql") {
			continue
		}
		name := ent.Name()
		parts := strings.SplitN(name, "_", 2)
		if len(parts) < 2 {
			return nil, fmt.Errorf("store: invalid migration filename %q", name)
		}
		v, err := strconv.Atoi(parts[0])
		if err != nil {
			return nil, fmt.Errorf("store: invalid migration version in %q", name)
		}
		raw, err := fs.ReadFile(migrationsFS, "migrations/"+name)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %q: %w", name, err)
		}
		out = append(out, migration{version: v, name: name, sql: string(raw)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

func (s *Store) applyMigrations(ctx context.Context) error {
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at INTEGER NOT NULL
		)`); err != nil {
			return fmt.Errorf("store: create schema_migrations: %w", err)
		}
		applied := map[int]bool{}
		rows, err := tx.QueryContext(ctx, "SELECT version FROM schema_migrations")
		if err != nil {
			return fmt.Errorf("store: read migrations: %w", err)
		}
		for rows.Next() {
			var v int
			if err := rows.Scan(&v); err != nil {
				_ = rows.Close()
				return fmt.Errorf("store: scan migration: %w", err)
			}
			applied[v] = true
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("store: close migration rows: %w", err)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("store: iterate migrations: %w", err)
		}
		for _, m := range migrations {
			if applied[m.version] {
				continue
			}
			for _, stmt := range splitSQLStatements(m.sql) {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					return fmt.Errorf("store: apply migration %s: %w", m.name, err)
				}
			}
			if _, err := tx.ExecContext(ctx,
				"INSERT INTO schema_migrations(version, name, applied_at) VALUES(?,?,?)",
				m.version, m.name, s.now().Unix()); err != nil {
				return fmt.Errorf("store: record migration %s: %w", m.name, err)
			}
		}
		return nil
	})
}

// splitSQLStatements splits a SQL script on semicolons outside quotes/comments.
func splitSQLStatements(src string) []string {
	var out []string
	var b strings.Builder
	var inSingle, inDouble, inBacktick, lineComment, blockComment bool
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if lineComment {
			if ch == '\n' {
				lineComment = false
				b.WriteByte(ch)
			}
			continue
		}
		if blockComment {
			if ch == '*' && i+1 < len(src) && src[i+1] == '/' {
				blockComment = false
				i++
			}
			continue
		}
		if inSingle || inDouble || inBacktick {
			b.WriteByte(ch)
			if ch == '\\' && inSingle && i+1 < len(src) {
				b.WriteByte(src[i+1])
				i++
				continue
			}
			if (inSingle && ch == '\'') || (inDouble && ch == '"') || (inBacktick && ch == '`') {
				// Doubled quote escapes.
				if i+1 < len(src) && src[i+1] == ch {
					b.WriteByte(src[i+1])
					i++
					continue
				}
				inSingle, inDouble, inBacktick = false, false, false
			}
			continue
		}
		if ch == '-' && i+1 < len(src) && src[i+1] == '-' {
			lineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '*' {
			blockComment = true
			i++
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
			b.WriteByte(ch)
		case '"':
			inDouble = true
			b.WriteByte(ch)
		case '`':
			inBacktick = true
			b.WriteByte(ch)
		case ';':
			if stmt := strings.TrimSpace(b.String()); stmt != "" {
				out = append(out, stmt)
			}
			b.Reset()
		default:
			b.WriteByte(ch)
		}
	}
	if stmt := strings.TrimSpace(b.String()); stmt != "" {
		out = append(out, stmt)
	}
	return out
}
