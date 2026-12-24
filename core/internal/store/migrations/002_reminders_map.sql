-- Opt-in Apple Reminders one-way sync link mapping (task_id -> reminder_id).

CREATE TABLE IF NOT EXISTS task_reminders (
    task_id TEXT PRIMARY KEY,
    reminder_id TEXT NOT NULL,
    list_name TEXT NOT NULL,
    last_status TEXT NOT NULL,
    last_hash TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
