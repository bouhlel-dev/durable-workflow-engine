-- 005: one trace per run.
-- The API injects its W3C traceparent when a run is created and workers continue
-- that context, so every step of a run — including ones executed minutes later on
-- a different worker after a crash — lands in the same trace, searchable by run id.
ALTER TABLE workflow_runs ADD COLUMN IF NOT EXISTS traceparent TEXT NOT NULL DEFAULT '';
