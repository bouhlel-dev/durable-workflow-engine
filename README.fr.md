# Moteur de workflows durables

Moteur auto-hébergé pour des workflows DAG versionnés, avec PostgreSQL comme source de vérité, workers résilients aux crashs, et tableau de bord React.

```mermaid
flowchart LR
  UI[Dashboard React / éditeur DAG] --> API[API Go + planificateur]
  API --> PG[(PostgreSQL : état + journal d'événements)]
  API --> W[Workers Go horizontaux]
  W --> PG
  W --> OCR[Tesseract eng/fra/jpn]
  W --> LLM[LLM compatible OpenAI]
  API --> P[Prometheus]
  W --> P
  P --> G[Grafana]
```

## Démarrage rapide

```bash
docker compose up --build
curl http://localhost:8088/healthz
```

Ouvrez `http://localhost:3000` (dashboard), `http://localhost:8088` (API), `http://localhost:3001` (Grafana), `http://localhost:9090` (Prometheus).

Publier le pipeline de démonstration :

```bash
curl -X POST http://localhost:8088/v1/workflows \
  -H 'Content-Type: application/json' \
  --data @workflows/document-pipeline.json
```

## Garanties

- **Durabilité** : transitions append-only dans `run_events`, projections dans `workflow_runs`/`step_runs`.
- **Reprise après crash** : baux avec `FOR UPDATE SKIP LOCKED`, heartbeat, expiration et réaffectation.
- **Exactly-once** : clôture protégée par le bail courant ; clé d'idempotence par étape.
- **Fonctionnalités** : retries/backoff/timeouts, dépendances DAG, versioning, cron/démarrage différé, DLQ, retry/cancel manuel, limite de concurrence par workflow.

Le pipeline démo OCR traite PDF/image en anglais/français/japonais (`eng+fra+jpn`), traduit vers les deux autres langues et résume. Configurez `LLM_ENDPOINT` et `LLM_API_KEY` pour un provider OpenAI compatible ; sinon un fallback hors ligne déterministe est utilisé.

Voir [README.md](README.md), [docs/architecture.md](docs/architecture.md), [BENCHMARKS.md](BENCHMARKS.md).
