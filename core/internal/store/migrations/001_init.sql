-- Initial Phase 1 schema: tasks, per-session watermarks, decrypt cache, sync runs.

CREATE TABLE IF NOT EXISTS tasks (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'todo',
    priority TEXT NOT NULL DEFAULT 'normal',
    platform TEXT NOT NULL DEFAULT 'macos',
    source_type TEXT NOT NULL DEFAULT 'manual',
    source_account TEXT NOT NULL DEFAULT '',
    source_talker TEXT NOT NULL DEFAULT '',
    source_talker_name TEXT NOT NULL DEFAULT '',
    source_seq INTEGER NOT NULL DEFAULT 0,
    source_time INTEGER NOT NULL DEFAULT 0,
    deadline TEXT NOT NULL DEFAULT '',
    deadline_at INTEGER NOT NULL DEFAULT 0,
    deadline_date TEXT NOT NULL DEFAULT '',
    deadline_time TEXT NOT NULL DEFAULT '',
    lead_days INTEGER NOT NULL DEFAULT 0,
    lead_category TEXT NOT NULL DEFAULT 'none',
    early_start_date TEXT NOT NULL DEFAULT '',
    dedup_hash TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    completed_at INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_tasks_status ON tasks(status);
CREATE INDEX IF NOT EXISTS idx_tasks_priority ON tasks(priority);
CREATE INDEX IF NOT EXISTS idx_tasks_platform ON tasks(platform);
CREATE INDEX IF NOT EXISTS idx_tasks_deadline_date ON tasks(deadline_date);
CREATE INDEX IF NOT EXISTS idx_tasks_source_talker ON tasks(source_account, source_talker);
CREATE UNIQUE INDEX IF NOT EXISTS idx_tasks_active_dedup
    ON tasks(dedup_hash)
    WHERE dedup_hash <> '' AND status <> 'done';

CREATE TABLE IF NOT EXISTS session_watermarks (
    account TEXT NOT NULL,
    talker TEXT NOT NULL,
    last_seq INTEGER NOT NULL DEFAULT 0,
    last_ts INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account, talker)
);

CREATE INDEX IF NOT EXISTS idx_session_watermarks_account ON session_watermarks(account);

CREATE TABLE IF NOT EXISTS db_decrypt_state (
    account TEXT NOT NULL,
    rel_path TEXT NOT NULL,
    db_size INTEGER NOT NULL DEFAULT 0,
    db_mtime_ns INTEGER NOT NULL DEFAULT 0,
    wal_size INTEGER NOT NULL DEFAULT 0,
    wal_mtime_ns INTEGER NOT NULL DEFAULT 0,
    plain_path TEXT NOT NULL DEFAULT '',
    plain_size INTEGER NOT NULL DEFAULT 0,
    mode TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account, rel_path)
);

CREATE TABLE IF NOT EXISTS sync_runs (
    id TEXT PRIMARY KEY,
    mode TEXT NOT NULL,
    trigger_type TEXT NOT NULL DEFAULT 'manual',
    status TEXT NOT NULL DEFAULT 'running',
    account TEXT NOT NULL DEFAULT '',
    lookback_hours INTEGER NOT NULL DEFAULT 0,
    started_at INTEGER NOT NULL DEFAULT 0,
    finished_at INTEGER NOT NULL DEFAULT 0,
    duration_ms INTEGER NOT NULL DEFAULT 0,
    sessions_scanned INTEGER NOT NULL DEFAULT 0,
    sessions_with_new INTEGER NOT NULL DEFAULT 0,
    sessions_failed INTEGER NOT NULL DEFAULT 0,
    total_new_messages INTEGER NOT NULL DEFAULT 0,
    tasks_created INTEGER NOT NULL DEFAULT 0,
    tasks_deduplicated INTEGER NOT NULL DEFAULT 0,
    llm_calls INTEGER NOT NULL DEFAULT 0,
    watermarks_advanced INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    summary TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_sync_runs_started ON sync_runs(started_at DESC);
