# Durable Workflow Engine

A production-oriented, self-hosted **durable workflow engine** for defining and running versioned DAG workflows as code. It provides crash-safe execution, resumable state, horizontally scalable workers, and a React control plane for operating runs in real time.

## Overview

This monorepo implements an end-to-end workflow platform:

- **Workflow definitions as code** - versioned workflow specs with steps, dependencies (DAG), retries, timeouts, backoff, and per-workflow concurrency limits.
- **Durable execution state** - PostgreSQL is the source of truth; step/run transitions are persisted as an append-only event log (`run_events`) with projections for fast reads.
- **Crash-safe workers** - workers claim tasks with `FOR UPDATE SKIP LOCKED`, heartbeat leases, and reclaim expired leases so dead workers’ tasks are reassigned without duplicate completion.
- **Exactly-once completion semantics** - lease-fenced commits and per-step idempotency keys prevent duplicate side effects on retries/recovery.
- **Operational controls** - REST API for publish/run/cancel/retry, cron schedules and delayed starts, dead-letter queue, artifact upload, and manual recovery actions.
- **Observability built in** - OpenTelemetry traces per run (Tempo), Prometheus metrics, and a preloaded Grafana dashboard.
- **Dashboard UI** - React + TypeScript app with run list, step timeline/logs/trace views, retry/cancel actions, worker/DLQ/schedule pages, and EN/FR/JA UI switcher.
- **Demo pipeline** - multilingual document pipeline: PDF/image upload → OCR (eng/fra/jpn, including Japanese) → language detection → translation to the other two languages via LLM (with deterministic offline fallback) → summary → stored results.

```mermaid
flowchart LR
  UI[React dashboard / visual DAG editor] --> API[Go API + scheduler]
  API --> PG[(PostgreSQL event log + state)]
  API --> W[Scalable Go workers]
  W --> PG
  W --> OCR[Tesseract eng/fra/jpn]
  W --> LLM[OpenAI-compatible LLM]
  API --> P[Prometheus]
  W --> P
  P --> G[Grafana]
```

## Quickstart

```bash
docker compose up --build
# Windows PowerShell: docker compose up --build
curl http://localhost:8088/healthz
```

Open the dashboard at `http://localhost:3000`, API at `http://localhost:8088`, Grafana at `http://localhost:3001`, and Prometheus at `http://localhost:9090`. For short-lived chaos runs, use `LEASE_DURATION=5s RECOVERY_INTERVAL=1s docker compose up -d --build --wait`.

Publish the demo workflow:

```powershell
$body = Get-Content workflows/document-pipeline.json -Raw
Invoke-RestMethod http://localhost:8088/v1/workflows -Method Post -ContentType application/json -Body $body
$upload = Invoke-RestMethod http://localhost:8088/v1/artifacts -Method Post -Form @{ file = Get-Item .\example.png }
Invoke-RestMethod http://localhost:8088/v1/workflows/document-pipeline/runs -Method Post -ContentType application/json -Headers @{ 'Idempotency-Key'='doc-001' } -Body (@{ input = @{ path = $upload.path } } | ConvertTo-Json)
```

The upload API accepts PDF, PNG, JPEG, and TIFF, placing the file in the shared durable `workflow-files` volume. The worker invokes Tesseract with `eng+fra+jpn`; its extracted text and results are saved in Postgres. Set `LLM_ENDPOINT`, `LLM_API_KEY`, and optionally `LLM_MODEL` on `worker` for an OpenAI-compatible translation/summarization provider. Without them the demo uses a deterministic offline fallback.

## Durability model

Postgres is authoritative. Workflow/step transitions append to `run_events`; projections in `workflow_runs` and `step_runs` serve reads. Workers claim tasks using `FOR UPDATE SKIP LOCKED`, renew leases, and only the current lease holder can commit completion. Lease expiry causes reclamation. Activities receive a stable idempotency key and the LLM adapter forwards it as `Idempotency-Key`.

The visual editor publishes a normal immutable workflow version. Edges become `dependsOn`; it validates the same DAG rules as the REST API.

## Operations

```bash
docker compose up --scale worker=3
docker compose --profile load run --rm -e API_URL=http://api:8080 k6 run /scripts/workflows.js
API_URL=http://localhost:8088 DURATION=60s RATE=5 bash load/chaos.sh
# Windows: powershell -ExecutionPolicy Bypass -File load/chaos.ps1 -Seconds 60
```

See [docs/architecture.md](docs/architecture.md) and [BENCHMARKS.md](BENCHMARKS.md). Do not treat the baseline table as measurements; run the benchmark on your target hardware.

## Screenshots

### Dashboard Home
![Dashboard home](screenshots/01-dashboard-home.jpg)

### Runs
![Runs](screenshots/04-dashboard-runs.jpg)

### Dead Letters
![Dead letters](screenshots/05-dashboard-deadletters.jpg)

### Schedules
![Schedules](screenshots/06-dashboard-schedules.jpg)

### Workers
![Workers](screenshots/07-dashboard-workers.jpg)

### Observability
![Observability](screenshots/08-dashboard-observability.jpg)

### Pipelines
![Pipelines](screenshots/09-dashboard-pipelines.jpg)

### Grafana Dashboard
![Grafana dashboard](screenshots/10-grafana-dashboard.jpg)

### Prometheus Targets
![Prometheus targets](screenshots/11-prometheus-targets.jpg)

### Runs After Smoke Test
![Runs after smoke test](screenshots/12-dashboard-runs-after-smoke.jpg)

### Grafana Dashboard (After Smoke)
![Grafana dashboard after smoke](screenshots/13-grafana-dashboard-after-smoke.jpg)
