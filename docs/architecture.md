# Architecture

## Components

- **API** (`api/`) - REST API, run submission, schedule materialization, artifact upload, trace proxy.
- **Worker** (`worker/`) - pulls ready steps with `FOR UPDATE SKIP LOCKED`, executes activities, heartbeats leases, reclaims expired work.
- **Web** (`web/`) - React dashboard for runs, step timeline/logs, retry/cancel, DLQ, schedules, workers, observability.
- **PostgreSQL** - authoritative state: workflow versions, run/step projections, append-only `run_events`, task queue, schedules, dead letters, artifacts.
- **Redis** - provisioned for future queue/cache extensions; current durable queue is PostgreSQL `task_queue`.
- **OTel Collector + Tempo + Prometheus + Grafana** - traces per run, metrics, preloaded dashboard.

## Durability model

1. **Event-sourced transitions** - every significant transition appends to `run_events`. `workflow_runs` and `step_runs` are read projections.
2. **Atomic claim** - workers claim from `task_queue`/`step_runs` in a transaction with `FOR UPDATE SKIP LOCKED`, setting lease owner and expiry.
3. **Lease fence** - heartbeats renew `lease_expires_at`; `CompleteTask`/`FailTask` only commit if the worker still owns the current lease.
4. **Recovery** - expired leases are reclaimed and requeued; activities receive stable idempotency keys (`runId:stepId`) so external side effects can be deduped.
5. **Exactly-once completion** - a step emits one `step.succeeded` event per successful commit; old workers cannot commit after lease loss.

## Key schema

- `workflow_definitions` - immutable versioned specs (`name`, `version`, JSON spec, concurrency limit).
- `workflow_runs` - run projection, status, input, idempotency key, scheduled_for, traceparent.
- `step_runs` - DAG node projection, dependencies, attempt, lease, timeout/backoff, input/output/error.
- `run_events` - append-only audit/event log.
- `task_queue` - claimable ready steps.
- `dead_letters` - exhausted retries, resolvable/retryable.
- `schedules` / `schedule_fires` - cron triggers with fire dedupe.
- `artifacts` - uploaded documents and stored paths.
- `worker_heartbeats` - worker liveness.
