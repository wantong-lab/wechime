package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenDefaultConnectionPoolBounds(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()
	if got := st.db.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("default MaxOpenConns = %d, want 4", got)
	}

	// Saturate the default pool with 4 concurrently reserved connections.
	conns := make([]*sql.Conn, 0, 4)
	for i := 0; i < 4; i++ {
		c, err := st.db.Conn(ctx)
		if err != nil {
			t.Fatalf("reserve conn %d: %v", i, err)
		}
		conns = append(conns, c)
	}
	if got := st.db.Stats().InUse; got != 4 {
		t.Fatalf("InUse while 4 conns reserved = %d, want 4", got)
	}
	for _, c := range conns {
		if err := c.Close(); err != nil {
			t.Fatalf("close reserved conn: %v", err)
		}
	}
	// MaxIdleConns must be min(2, MaxOpenConns) = 2, so at most 2 connections
	// stay idle after releasing 4.
	deadline := time.Now().Add(2 * time.Second)
	for {
		stats := st.db.Stats()
		if stats.InUse == 0 && stats.Idle == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("idle pool after release: idle=%d inUse=%d want idle=2 (min(2, MaxOpenConns))",
				stats.Idle, stats.InUse)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestOpenRespectsMaxOpenConnsOverride(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "app.db"), Options{MaxOpenConns: 2})
	if err != nil {
		t.Fatalf("Open override: %v", err)
	}
	defer func() { _ = st.Close() }()
	if got := st.db.Stats().MaxOpenConnections; got != 2 {
		t.Fatalf("overridden MaxOpenConns = %d, want 2", got)
	}

	st1, err := Open(ctx, filepath.Join(t.TempDir(), "app1.db"), Options{MaxOpenConns: 1})
	if err != nil {
		t.Fatalf("Open override 1: %v", err)
	}
	defer func() { _ = st1.Close() }()
	if got := st1.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("overridden MaxOpenConns = %d, want 1", got)
	}
	// With MaxOpenConns=1 the idle cap is min(2, 1) = 1; a single reserved
	// connection releases back to one idle connection without blocking.
	c, err := st1.db.Conn(ctx)
	if err != nil {
		t.Fatalf("reserve single conn: %v", err)
	}
	if got := st1.db.Stats().InUse; got != 1 {
		t.Fatalf("InUse = %d, want 1", got)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close single conn: %v", err)
	}
	if got := st1.db.Stats().Idle; got != 1 {
		t.Fatalf("idle pool with MaxOpenConns=1 = %d, want 1", got)
	}
}
