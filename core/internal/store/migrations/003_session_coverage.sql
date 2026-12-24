-- Session coverage and fair-scheduling state (v1.8.0).

CREATE TABLE IF NOT EXISTS session_sync_state (
    account TEXT NOT NULL,
    talker TEXT NOT NULL,
    last_scanned_at INTEGER NOT NULL DEFAULT 0,
    last_status TEXT NOT NULL DEFAULT '',
    deferred_since INTEGER NOT NULL DEFAULT 0,
    pending_floor_ts INTEGER NOT NULL DEFAULT 0,
    consecutive_failures INTEGER NOT NULL DEFAULT 0,
    next_retry_at INTEGER NOT NULL DEFAULT 0,
    last_error_code TEXT NOT NULL DEFAULT '',
    skipped_voice_count INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (account, talker)
);

CREATE INDEX IF NOT EXISTS idx_session_sync_state_account_status
    ON session_sync_state(account, last_status);

ALTER TABLE sync_runs ADD COLUMN sessions_deferred INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sync_runs ADD COLUMN skipped_voice_messages INTEGER NOT NULL DEFAULT 0;
