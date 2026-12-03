-- Delayed starts need a pre-queue state, and uploads need to be addressable
-- from the dashboard instead of only existing as an opaque volume path.
ALTER TABLE workflow_runs DROP CONSTRAINT workflow_runs_status_check;
ALTER TABLE workflow_runs ADD CONSTRAINT workflow_runs_status_check
  CHECK (status IN ('scheduled','queued','running','succeeded','failed','cancelled'));
CREATE INDEX workflow_runs_due_idx ON workflow_runs(scheduled_for) WHERE status = 'scheduled';

CREATE TABLE artifacts (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  run_id UUID REFERENCES workflow_runs(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('document','result')),
  filename TEXT NOT NULL,
  path TEXT NOT NULL,
  content_type TEXT,
  size_bytes BIGINT NOT NULL DEFAULT 0 CHECK (size_bytes >= 0),
  metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX artifacts_recent_idx ON artifacts(created_at DESC);

-- Dead letters are listed unresolved-first and need a run lookup for the UI.
CREATE INDEX dead_letters_open_idx ON dead_letters(created_at DESC) WHERE resolved_at IS NULL;
