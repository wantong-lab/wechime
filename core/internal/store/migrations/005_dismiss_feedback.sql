-- Dismiss feedback loop (v2.0): immutable task origin anchors, same-chat
-- feedback examples, and short-lived atomic dismiss operations for Undo.

ALTER TABLE tasks ADD COLUMN origin_source_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN origin_source_time INTEGER NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS dismiss_feedback (
    id TEXT PRIMARY KEY,
    operation_id TEXT NOT NULL UNIQUE,
    source_task_id TEXT NOT NULL,
    source_account TEXT NOT NULL,
    source_talker TEXT NOT NULL,
    source_talker_name TEXT NOT NULL DEFAULT '',
    source_seq INTEGER NOT NULL DEFAULT 0,
    source_time INTEGER NOT NULL DEFAULT 0,

    task_title TEXT NOT NULL,
    reason TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT 'same_chat' CHECK (scope IN ('same_chat')),
    context_json TEXT NOT NULL DEFAULT '[]',
    context_status TEXT NOT NULL CHECK (
        context_status IN ('captured', 'unavailable', 'anchor_missing', 'legacy_unverified', 'unsupported')
    ),
    context_version INTEGER NOT NULL DEFAULT 1,

    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1)
);

CREATE INDEX IF NOT EXISTS idx_feedback_same_chat
    ON dismiss_feedback(source_account, source_talker, updated_at DESC, id ASC);
CREATE INDEX IF NOT EXISTS idx_feedback_expiry
    ON dismiss_feedback(expires_at);

CREATE TABLE IF NOT EXISTS dismiss_operations (
    id TEXT PRIMARY KEY,
    request_id TEXT NOT NULL UNIQUE,
    task_id TEXT NOT NULL,
    source_account TEXT NOT NULL,
    request_fingerprint TEXT NOT NULL,
    task_snapshot_json TEXT NOT NULL DEFAULT '',
    feedback_id TEXT NOT NULL,
    feedback_revision INTEGER NOT NULL CHECK (feedback_revision >= 1),
    state TEXT NOT NULL CHECK (state IN ('committed', 'undone')),
    result_json TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    undo_expires_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_dismiss_operations_expiry
    ON dismiss_operations(undo_expires_at);
CREATE INDEX IF NOT EXISTS idx_dismiss_operations_task
    ON dismiss_operations(task_id, created_at DESC);
