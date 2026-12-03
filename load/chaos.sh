#!/usr/bin/env bash
# Run from the repository root. It intentionally uses a short worker lease so
# CI validates recovery quickly; the default production lease remains 30s.
set -euo pipefail

compose=(docker compose -f deploy/docker-compose.yml)
api_url="${API_URL:-http://localhost:8088}"
run_id="chaos-$(date +%s)-$RANDOM"
workflow="chaos-sleep"
duration="${DURATION:-8s}"
rate="${RATE:-3}"

require() { command -v "$1" >/dev/null || { echo "missing required command: $1" >&2; exit 1; }; }
require curl
require jq

curl -fsS "${api_url}/readyz" >/dev/null

definition=$(cat <<'JSON'
{
  "name": "chaos-sleep",
  "status": "published",
  "spec": {
    "concurrencyLimit": 0,
    "steps": [{
      "id": "hold-lease",
      "kind": "sleep",
      "timeout": "30s",
      "retry": {"maxAttempts": 3, "initialBackoff": "1s"},
      "input": {"duration": "4s"}
    }]
  }
}
JSON
)

# A duplicate publish is harmless: each CI run uses a clean database, while a
# local rerun simply creates the next immutable version.
curl -fsS -X POST "${api_url}/v1/workflows" -H 'Content-Type: application/json' -d "$definition" >/dev/null

echo "Starting k6 load (${rate} runs/s for ${duration}) with run marker ${run_id}"
"${compose[@]}" --profile load run --rm \
  -e WORKFLOW="$workflow" \
  -e RUN_ID="$run_id" \
  -e INPUT_JSON="{\"chaosRun\":\"${run_id}\"}" \
  -e RATE="$rate" \
  -e DURATION="$duration" \
  k6 run /scripts/workflows.js &
k6_pid=$!

# Wait until leases exist, then kill/recreate the worker twice while requests
# continue. A completion fence means an old worker cannot commit after expiry.
sleep 2
for _ in 1 2; do
  worker_id=$("${compose[@]}" ps -q worker | tr -d '\r\n')
  if [[ -n "$worker_id" ]]; then
    echo "Killing worker ${worker_id:0:12}"
    docker kill "$worker_id" >/dev/null || true
    "${compose[@]}" up -d --no-deps worker >/dev/null
  fi
  sleep $((1 + RANDOM % 2))
done

wait "$k6_pid"

# 5s lease + 1s reclaim sweep + 4s activity, with room for queued work.
runs='[]'
count=0
pending=1
deadline=$((SECONDS + 90))
while (( SECONDS < deadline )); do
  payload=$(curl -fsS "${api_url}/v1/runs?limit=200" 2>/dev/null || true)
  if [[ -n "$payload" ]]; then
    runs=$(jq --arg marker "$run_id" '[.items[]? | select(.input.chaosRun == $marker)]' <<<"$payload")
    count=$(jq 'length' <<<"$runs")
    pending=$(jq '[.[] | select(.status != "succeeded")] | length' <<<"$runs")
    if (( count > 0 && pending == 0 )); then
      break
    fi
  fi
  sleep 2
done

if (( count == 0 || pending != 0 )); then
  echo "Chaos runs did not all succeed before timeout" >&2
  echo "$runs" >&2
  exit 1
fi

recovered=0
while read -r id; do
  detail=$(curl -fsS "${api_url}/v1/runs/${id}")
  succeeded=$(jq '[.events[] | select(.type == "step.succeeded")] | length' <<<"$detail")
  leased=$(jq '[.events[] | select(.type == "step.leased")] | length' <<<"$detail")
  if (( succeeded != 1 )); then
    echo "Run ${id} violated exactly-once completion: succeeded=${succeeded}" >&2
    exit 1
  fi
  if (( leased >= 2 )); then
    recovered=$((recovered + 1))
  fi
done < <(jq -r '.[].id' <<<"$runs")

if (( recovered == 0 )); then
  echo "No run was reclaimed after a worker kill" >&2
  exit 1
fi
echo "PASS: ${count} k6-submitted runs completed exactly once; ${recovered} were lease-recovered."
