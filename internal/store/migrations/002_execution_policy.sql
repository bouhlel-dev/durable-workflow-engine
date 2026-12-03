ALTER TABLE step_runs ADD COLUMN IF NOT EXISTS timeout_seconds INTEGER NOT NULL DEFAULT 300 CHECK (timeout_seconds > 0);
ALTER TABLE step_runs ADD COLUMN IF NOT EXISTS initial_backoff_seconds INTEGER NOT NULL DEFAULT 1 CHECK (initial_backoff_seconds >= 0);
