package store

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/example/durable-workflow-engine/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct{ Pool *pgxpool.Pool }

func Open(ctx context.Context, url string) (*Store, error) {
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, err
	}
	if err = p.Ping(ctx); err != nil {
		p.Close()
		return nil, err
	}
	return &Store{p}, nil
}
func (s *Store) Close() { s.Pool.Close() }

func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.Pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		var applied bool
		err = s.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version=$1)`, entry.Name()).Scan(&applied)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		sql, err := migrations.ReadFile("migrations/" + entry.Name())
		if err != nil {
			return err
		}
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, string(sql)); err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES($1)`, entry.Name())
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", entry.Name(), err)
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
	}
	return nil
}

// Workflow is the API projection of one immutable definition version.
type Workflow struct {
	ID               string              `json:"id"`
	Name             string              `json:"name"`
	Version          int                 `json:"version"`
	Status           string              `json:"status"`
	Spec             domain.WorkflowSpec `json:"spec"`
	ConcurrencyLimit int                 `json:"concurrencyLimit"`
	CreatedAt        time.Time           `json:"createdAt"`
}

// Run is the API projection of one execution of a workflow version.
type Run struct {
	ID              string          `json:"id"`
	WorkflowID      string          `json:"workflowId"`
	WorkflowName    string          `json:"workflowName"`
	WorkflowVersion int             `json:"workflowVersion"`
	Status          string          `json:"status"`
	IdempotencyKey  *string         `json:"idempotencyKey"`
	Input           json.RawMessage `json:"input"`
	ScheduledFor    time.Time       `json:"scheduledFor"`
	StartedAt       *time.Time      `json:"startedAt"`
	FinishedAt      *time.Time      `json:"finishedAt"`
	CreatedAt       time.Time       `json:"createdAt"`
	TraceID         string          `json:"traceId"`
	StepTotal       int             `json:"stepTotal"`
	StepDone        int             `json:"stepDone"`
	StepFailed      int             `json:"stepFailed"`
}

// Step is the API projection of one node in a run's DAG.
type Step struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Activity       string          `json:"activity"`
	Status         string          `json:"status"`
	Attempt        int             `json:"attempt"`
	MaxAttempts    int             `json:"maxAttempts"`
	DependsOn      []string        `json:"dependsOn"`
	Input          json.RawMessage `json:"input"`
	Output         json.RawMessage `json:"output"`
	Error          json.RawMessage `json:"error"`
	LeaseOwner     *string         `json:"leaseOwner"`
	IdempotencyKey string          `json:"idempotencyKey"`
	StartedAt      *time.Time      `json:"startedAt"`
	FinishedAt     *time.Time      `json:"finishedAt"`
	DurationMS     int64           `json:"durationMs"`
}

func (s *Store) CreateWorkflow(ctx context.Context, name string, spec domain.WorkflowSpec, status string) (Workflow, error) {
	b, err := json.Marshal(spec)
	if err != nil {
		return Workflow{}, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Workflow{}, err
	}
	defer tx.Rollback(ctx)
	// The version number is MAX(version)+1, so two concurrent publishes of the
	// same name must be serialised rather than retried on a serialisation error.
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, name); err != nil {
		return Workflow{}, err
	}
	var w Workflow
	var raw []byte
	err = tx.QueryRow(ctx, `INSERT INTO workflow_definitions(name,version,status,definition,concurrency_limit)
		SELECT $1,COALESCE(MAX(version),0)+1,$2,$3,$4 FROM workflow_definitions WHERE name=$1
		RETURNING id,name,version,status,definition,concurrency_limit,created_at`,
		name, status, b, spec.ConcurrencyLimit).Scan(&w.ID, &w.Name, &w.Version, &w.Status, &raw, &w.ConcurrencyLimit, &w.CreatedAt)
	if err != nil {
		return Workflow{}, err
	}
	if err = json.Unmarshal(raw, &w.Spec); err != nil {
		return Workflow{}, err
	}
	// run_events is a per-run log; the definition row plus its version and
	// created_at is the audit trail for a publish.
	return w, tx.Commit(ctx)
}

func (s *Store) ListWorkflows(ctx context.Context) ([]Workflow, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id,name,version,status,definition,concurrency_limit,created_at FROM workflow_definitions ORDER BY name,version DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Workflow{}
	for rows.Next() {
		var w Workflow
		var raw []byte
		if err = rows.Scan(&w.ID, &w.Name, &w.Version, &w.Status, &raw, &w.ConcurrencyLimit, &w.CreatedAt); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &w.Spec); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// LatestWorkflow returns the newest published version of a workflow.
func (s *Store) LatestWorkflow(ctx context.Context, name string) (Workflow, error) {
	var w Workflow
	var raw []byte
	err := s.Pool.QueryRow(ctx, `SELECT id,name,version,status,definition,concurrency_limit,created_at FROM workflow_definitions WHERE name=$1 AND status='published' ORDER BY version DESC LIMIT 1`, name).Scan(&w.ID, &w.Name, &w.Version, &w.Status, &raw, &w.ConcurrencyLimit, &w.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, fmt.Errorf("published workflow %q not found", name)
	}
	if err != nil {
		return w, err
	}
	return w, json.Unmarshal(raw, &w.Spec)
}

// CreateRun materialises the whole DAG up front so the event log is the single
// source of truth for what the run intended to execute, even if the API dies
// immediately after returning. A future scheduledFor leaves every step blocked;
// the scheduler releases the root steps when the run comes due.
func (s *Store) CreateRun(ctx context.Context, name, key string, input json.RawMessage, scheduledFor time.Time) (Run, bool, error) {
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Run{}, false, err
	}
	defer tx.Rollback(ctx)
	var workflowID string
	var raw []byte
	run := Run{WorkflowName: name}
	if err = tx.QueryRow(ctx, `SELECT id,version,definition FROM workflow_definitions WHERE name=$1 AND status='published' ORDER BY version DESC LIMIT 1`, name).Scan(&workflowID, &run.WorkflowVersion, &raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Run{}, false, fmt.Errorf("published workflow %q not found", name)
		}
		return Run{}, false, err
	}
	run.WorkflowID = workflowID
	if key != "" {
		var existing Run
		e := tx.QueryRow(ctx, runSelect+` WHERE r.idempotency_key=$2 AND r.workflow_definition_id=$1`, workflowID, key).Scan(runFields(&existing)...)
		if e == nil {
			return existing, true, tx.Commit(ctx)
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return Run{}, false, e
		}
	}
	var spec domain.WorkflowSpec
	if err = json.Unmarshal(raw, &spec); err != nil {
		return Run{}, false, err
	}
	delayed := scheduledFor.After(time.Now())
	status := "queued"
	if delayed {
		status = "scheduled"
	}
	if !delayed {
		scheduledFor = time.Now()
	}
	parent := traceparentFromCtx(ctx)
	err = tx.QueryRow(ctx, `INSERT INTO workflow_runs(workflow_definition_id,input,idempotency_key,status,scheduled_for,traceparent) VALUES($1,$2,$3,$4,$5,$6) RETURNING id,status,created_at`,
		workflowID, input, nullString(key), status, scheduledFor, parent).Scan(&run.ID, &run.Status, &run.CreatedAt)
	if err != nil {
		return Run{}, false, err
	}
	if parts := strings.Split(parent, "-"); len(parts) == 4 {
		run.TraceID = parts[1]
	}
	if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,event_type,payload) VALUES($1,'run.created',
		jsonb_build_object('workflow',$2::text,'version',$3::integer,'status',$4::text,'scheduledFor',$5::timestamptz))`,
		run.ID, name, run.WorkflowVersion, status, scheduledFor); err != nil {
		return Run{}, false, err
	}
	for _, step := range spec.Steps {
		stepStatus := "blocked"
		if !delayed && len(step.DependsOn) == 0 {
			stepStatus = "queued"
		}
		attempts := step.Retry.MaxAttempts
		if attempts <= 0 {
			attempts = 1
		}
		timeout, err := durationOr(step.Timeout, 300*time.Second)
		if err != nil {
			return Run{}, false, fmt.Errorf("step %q timeout: %w", step.ID, err)
		}
		backoff, err := durationOr(step.Retry.InitialBackoff, time.Second)
		if err != nil {
			return Run{}, false, fmt.Errorf("step %q backoff: %w", step.ID, err)
		}
		stepInput, err := json.Marshal(step.Input)
		if err != nil {
			return Run{}, false, err
		}
		if string(stepInput) == "null" {
			stepInput = []byte(`{}`)
		}
		dependsOn := step.DependsOn
		if dependsOn == nil {
			dependsOn = []string{}
		}
		var stepID string
		err = tx.QueryRow(ctx, `INSERT INTO step_runs(run_id,step_name,activity_name,status,max_attempts,depends_on,input,idempotency_key,timeout_seconds,initial_backoff_seconds)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`,
			run.ID, step.ID, step.Kind, stepStatus, attempts, dependsOn, stepInput, fmt.Sprintf("%s:%s", run.ID, step.ID), wholeSeconds(timeout), wholeSeconds(backoff)).Scan(&stepID)
		if err != nil {
			return Run{}, false, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.created',
			jsonb_build_object('step',$3::text,'status',$4::text,'activity',$5::text))`, run.ID, stepID, step.ID, stepStatus, step.Kind); err != nil {
			return Run{}, false, err
		}
		if stepStatus == "queued" {
			if _, err = tx.Exec(ctx, `INSERT INTO task_queue(step_run_id) VALUES($1)`, stepID); err != nil {
				return Run{}, false, err
			}
		}
		run.StepTotal++
	}
	if err = tx.Commit(ctx); err != nil {
		return Run{}, false, err
	}
	run.Input = input
	run.ScheduledFor = scheduledFor
	if key != "" {
		run.IdempotencyKey = &key
	}
	return run, false, nil
}

// runColumns is the single projection the API reads runs through. Keeping it in
// one constant is what guarantees runFields stays column-aligned with the query.
const runColumns = `r.id,r.workflow_definition_id,w.name,w.version,r.status,r.idempotency_key,r.input,r.scheduled_for,r.started_at,r.finished_at,r.created_at,
	CASE WHEN r.traceparent LIKE '00-%' THEN split_part(r.traceparent,'-',2) ELSE '' END,
	(SELECT count(*) FROM step_runs s WHERE s.run_id=r.id),
	(SELECT count(*) FROM step_runs s WHERE s.run_id=r.id AND s.status='succeeded'),
	(SELECT count(*) FROM step_runs s WHERE s.run_id=r.id AND s.status IN ('failed','dead_letter'))`

const runFrom = `FROM workflow_runs r JOIN workflow_definitions w ON w.id=r.workflow_definition_id`

const runSelect = `SELECT ` + runColumns + ` ` + runFrom

func runFields(r *Run) []any {
	return []any{&r.ID, &r.WorkflowID, &r.WorkflowName, &r.WorkflowVersion, &r.Status, &r.IdempotencyKey, &r.Input, &r.ScheduledFor, &r.StartedAt, &r.FinishedAt, &r.CreatedAt, &r.TraceID, &r.StepTotal, &r.StepDone, &r.StepFailed}
}

// runDetailSelect appends the run's append-only log, in commit order, so the
// dashboard replays the same events the projections were built from.
const runDetailSelect = `SELECT ` + runColumns + `,COALESCE((SELECT jsonb_agg(jsonb_build_object(
	'id', e.id, 'type', e.event_type, 'stepRunId', e.step_run_id, 'payload', e.payload, 'occurredAt', e.occurred_at)
	ORDER BY e.id) FROM run_events e WHERE e.run_id=r.id), '[]'::jsonb) ` + runFrom

func (s *Store) ListRuns(ctx context.Context, status, workflow string, limit int) ([]Run, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	where, args := "WHERE TRUE", []any{}
	if status != "" && status != "all" {
		args = append(args, status)
		where += fmt.Sprintf(" AND r.status=$%d", len(args))
	}
	if workflow != "" {
		args = append(args, workflow)
		where += fmt.Sprintf(" AND w.name=$%d", len(args))
	}
	args = append(args, limit)
	rows, err := s.Pool.Query(ctx, runSelect+" "+where+fmt.Sprintf(" ORDER BY r.created_at DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		if err = rows.Scan(runFields(&r)...); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRun returns the run, its steps and the raw event log that produced them.
func (s *Store) GetRun(ctx context.Context, id string) (Run, []Step, json.RawMessage, error) {
	var r Run
	var events json.RawMessage
	err := s.Pool.QueryRow(ctx, runDetailSelect+` WHERE r.id=$1`, id).Scan(append(runFields(&r), &events)...)
	if err != nil {
		return r, nil, nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,step_name,activity_name,status,attempt,max_attempts,depends_on,input,output,error,
		lease_owner,idempotency_key,started_at,finished_at,
		COALESCE(EXTRACT(EPOCH FROM (COALESCE(finished_at,now())-started_at))*1000,0)::bigint
		FROM step_runs WHERE run_id=$1 ORDER BY COALESCE(started_at, created_at), step_name`, id)
	if err != nil {
		return r, nil, events, err
	}
	defer rows.Close()
	steps := []Step{}
	for rows.Next() {
		var st Step
		if err = rows.Scan(&st.ID, &st.Name, &st.Activity, &st.Status, &st.Attempt, &st.MaxAttempts, &st.DependsOn, &st.Input, &st.Output, &st.Error,
			&st.LeaseOwner, &st.IdempotencyKey, &st.StartedAt, &st.FinishedAt, &st.DurationMS); err != nil {
			return r, steps, events, err
		}
		steps = append(steps, st)
	}
	return r, steps, events, rows.Err()
}

// RunTraceID returns the trace id carried by the run, or an empty string when the
// run was submitted before trace propagation existed.
func (s *Store) RunTraceID(ctx context.Context, runID string) (string, error) {
	var id string
	err := s.Pool.QueryRow(ctx, `SELECT CASE WHEN traceparent LIKE '00-%' THEN split_part(traceparent,'-',2) ELSE '' END FROM workflow_runs WHERE id=$1`, runID).Scan(&id)
	return id, err
}

// PromoteDueRuns releases delayed runs whose start time has arrived and returns
// the number of runs moved into the queue.
func (s *Store) PromoteDueRuns(ctx context.Context, now time.Time) (int, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id FROM workflow_runs WHERE status='scheduled' AND scheduled_for<=$1 FOR UPDATE SKIP LOCKED LIMIT 50`, now)
	if err != nil {
		return 0, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err = tx.Exec(ctx, `UPDATE workflow_runs SET status='queued',started_at=now() WHERE id=$1`, id); err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `WITH ready AS (UPDATE step_runs SET status='queued',available_at=now()
			WHERE run_id=$1 AND status='blocked' AND depends_on='{}' RETURNING id,run_id,step_name)
			INSERT INTO run_events(run_id,step_run_id,event_type,payload) SELECT run_id,id,'step.queued',jsonb_build_object('step',step_name,'reason','run_started') FROM ready`, id); err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO task_queue(step_run_id) SELECT id FROM step_runs WHERE run_id=$1 AND status='queued'
			ON CONFLICT(step_run_id) DO NOTHING`, id); err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,event_type,payload) VALUES($1,'run.scheduled_started','{}'::jsonb)`, id); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit(ctx)
}

type Artifact struct {
	ID          string    `json:"id"`
	RunID       *string   `json:"runId"`
	Kind        string    `json:"kind"`
	Filename    string    `json:"filename"`
	Path        string    `json:"-"`
	ContentType *string   `json:"contentType"`
	SizeBytes   int64     `json:"sizeBytes"`
	CreatedAt   time.Time `json:"createdAt"`
}

func (s *Store) CreateArtifact(ctx context.Context, kind, filename, path, contentType string, size int64) (Artifact, error) {
	var a Artifact
	err := s.Pool.QueryRow(ctx, `INSERT INTO artifacts(kind,filename,path,content_type,size_bytes) VALUES($1,$2,$3,NULLIF($4,''),$5) RETURNING id,kind,filename,path,content_type,size_bytes,created_at`,
		kind, filename, path, contentType, size).Scan(&a.ID, &a.Kind, &a.Filename, &a.Path, &a.ContentType, &a.SizeBytes, &a.CreatedAt)
	return a, err
}
func (s *Store) AttachArtifactToRun(ctx context.Context, artifactID, runID string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE artifacts SET run_id=$2 WHERE id=$1`, artifactID, runID)
	return err
}
func (s *Store) GetArtifact(ctx context.Context, id string) (Artifact, error) {
	var a Artifact
	err := s.Pool.QueryRow(ctx, `SELECT id,run_id,kind,filename,path,content_type,size_bytes,created_at FROM artifacts WHERE id=$1`, id).Scan(&a.ID, &a.RunID, &a.Kind, &a.Filename, &a.Path, &a.ContentType, &a.SizeBytes, &a.CreatedAt)
	return a, err
}
func (s *Store) ListArtifacts(ctx context.Context, limit int) ([]Artifact, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT id,run_id,kind,filename,path,content_type,size_bytes,created_at FROM artifacts ORDER BY created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Artifact{}
	for rows.Next() {
		var a Artifact
		if err = rows.Scan(&a.ID, &a.RunID, &a.Kind, &a.Filename, &a.Path, &a.ContentType, &a.SizeBytes, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

type Stats struct {
	Runs        map[string]int `json:"runs"`
	QueueDepth  int            `json:"queueDepth"`
	Running     int            `json:"running"`
	DeadLetters int            `json:"deadLetters"`
	Workers     int            `json:"workers"`
	Workflows   int            `json:"workflows"`
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var out Stats
	var runs []struct {
		Status string
		Count  int
	}
	rows, err := s.Pool.Query(ctx, `SELECT status,count(*) FROM workflow_runs GROUP BY status`)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var item struct {
			Status string
			Count  int
		}
		if err = rows.Scan(&item.Status, &item.Count); err != nil {
			rows.Close()
			return out, err
		}
		runs = append(runs, item)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return out, err
	}
	out.Runs = map[string]int{"scheduled": 0, "queued": 0, "running": 0, "succeeded": 0, "failed": 0, "cancelled": 0}
	for _, item := range runs {
		out.Runs[item.Status] = item.Count
	}
	out.Runs["total"] = out.Runs["scheduled"] + out.Runs["queued"] + out.Runs["running"] + out.Runs["succeeded"] + out.Runs["failed"] + out.Runs["cancelled"]
	err = s.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM task_queue WHERE claimed_by IS NULL AND available_at<=now()),
		(SELECT count(*) FROM step_runs WHERE status IN ('leased','running')),
		(SELECT count(*) FROM dead_letters WHERE resolved_at IS NULL),
		(SELECT count(*) FROM worker_heartbeats WHERE last_seen_at>now()-interval '60 seconds'),
		(SELECT count(DISTINCT name) FROM workflow_definitions WHERE status='published')`).Scan(&out.QueueDepth, &out.Running, &out.DeadLetters, &out.Workers, &out.Workflows)
	return out, err
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// traceparentFromCtx captures the caller's active span so the worker can join the
// run's trace hours later instead of starting an orphan one per step.
func traceparentFromCtx(ctx context.Context) string {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	return carrier.Get("traceparent")
}
func durationOr(value string, fallback time.Duration) (time.Duration, error) {
	if value == "" {
		return fallback, nil
	}
	return time.ParseDuration(value)
}

// wholeSeconds converts a policy duration for the integer-second columns the
// schema enforces. A sub-second value must not round down to zero, which both a
// timeout and a backoff would otherwise do.
func wholeSeconds(d time.Duration) int {
	if d <= time.Second {
		return 1
	}
	return int(math.Ceil(d.Seconds()))
}
func IsUnique(err error) bool { return strings.Contains(fmt.Sprint(err), "duplicate key") }
