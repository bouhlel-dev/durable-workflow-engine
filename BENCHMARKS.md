# Benchmarks

Measured locally on 2026-12-02 with Docker Desktop, one API, one worker, and
PostgreSQL in Compose. This is a baseline—not a capacity claim for production
hardware.

## Reproduce

```bash
# Start the stack with fast lease recovery for a visible chaos run
LEASE_DURATION=5s RECOVERY_INTERVAL=1s docker compose up -d --build --wait

# Submit load
docker compose --profile load run --rm \
  -e WORKFLOW=echo-load -e RATE=10 -e DURATION=60s \
  k6 run /scripts/workflows.js

# Chaos: kill/restart workers during load and assert exactly-once completion
API_URL=http://localhost:8088 DURATION=60s RATE=5 bash load/chaos.sh
```

PowerShell equivalent: `powershell -ExecutionPolicy Bypass -File load/chaos.ps1 -Seconds 60`

## Baseline

| Metric | Measured value |
|---|---:|
| Accepted runs/s | 10.10 (101 runs in 10 seconds; 100% k6 checks) |
| p95 API submit latency | 5.48 ms |
| p95 `echo` step latency | 4.75 ms (Prometheus histogram query) |
| Lease recovery after worker kill | 30.34 s (first lease → replacement lease) |
| Exactly-once completion after kill | 1 `step.succeeded` event; 2 lease events |

Repeat the scenario on deployment hardware and replace this baseline with new measured values.
