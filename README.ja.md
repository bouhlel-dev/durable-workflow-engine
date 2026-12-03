# Durable Workflow Engine

PostgreSQL を信頼できる状態ストアとして使う、セルフホスト型のバージョン管理 DAG ワークフローエンジンです。クラッシュ耐性のあるワーカーと React ダッシュボードを含みます。

```mermaid
flowchart LR
  UI[React ダッシュボード / DAG エディタ] --> API[Go API + スケジューラ]
  API --> PG[(PostgreSQL: 状態 + イベントログ)]
  API --> W[水平スケール可能な Go ワーカー]
  W --> PG
  W --> OCR[Tesseract eng/fra/jpn]
  W --> LLM[OpenAI互換 LLM]
  API --> P[Prometheus]
  W --> P
  P --> G[Grafana]
```

## クイックスタート

```bash
docker compose up --build
curl http://localhost:8088/healthz
```

`http://localhost:3000`（ダッシュボード）、`http://localhost:8088`（API）、`http://localhost:3001`（Grafana）、`http://localhost:9090`（Prometheus）を開きます。

デモワークフローの公開：

```bash
curl -X POST http://localhost:8088/v1/workflows \
  -H 'Content-Type: application/json' \
  --data @workflows/document-pipeline.json
```

## 保証

- **耐久性**：`run_events` への追記型イベントログ、`workflow_runs`/`step_runs` は投影。
- **クラッシュ回復**：`FOR UPDATE SKIP LOCKED` による取得、ハートビート、リース期限切れによる再割当て。
- **Exactly-once**：現在のリース所有者のみが完了をコミット。ステップごとのべき等キー。
- **機能**：リトライ/バックオフ/タイムアウト、DAG依存、バージョン管理、cron/遅延開始、DLQ、手動再試行/キャンセル、ワークフロー単位の同時実行制限。

デモは PDF/画像を `eng+fra+jpn` で OCR し、言語検出、他2言語への翻訳、要約を行います。`LLM_ENDPOINT` と `LLM_API_KEY` を設定すると OpenAI 互換エンドポイントを使用し、未設定時は決定論的なオフライン代替を使います。

詳細は [README.md](README.md)、[docs/architecture.md](docs/architecture.md)、[BENCHMARKS.md](BENCHMARKS.md) を参照してください。
