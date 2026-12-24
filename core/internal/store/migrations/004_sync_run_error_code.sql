-- Bounded run-level error code (v1.8.1): e.g. vision_unsupported when a model
-- rejects image input so clients can surface an actionable hint.

ALTER TABLE sync_runs ADD COLUMN error_code TEXT NOT NULL DEFAULT '';
