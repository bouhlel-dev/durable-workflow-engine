package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Task struct {
	StepRunID, RunID, StepName, ActivityName, IdempotencyKey string
	TraceParent                                              string
	Attempt, MaxAttempts                                     int
	Timeout, InitialBackoff                                  time.Duration
	EnqueuedAt                                               time.Time
	Input                                                    json.RawMessage
}

// ClaimTask makes claiming and lease assignment a single database transaction.
// A task is never handed to two live workers at the same time.
func (s *Store) ClaimTask(ctx context.Context, workerID string, lease time.Duration) (*Task, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var task Task
	var timeoutSeconds, backoffSeconds int
	err = tx.QueryRow(ctx, `
WITH candidate AS (
 SELECT q.step_run_id
 FROM task_queue q
 JOIN step_runs sr ON sr.id=q.step_run_id
 JOIN workflow_runs r ON r.id=sr.run_id
 JOIN workflow_definitions wd ON wd.id=r.workflow_definition_id
 WHERE q.claimed_by IS NULL AND q.available_at <= now() AND sr.status='queued' AND r.status IN ('queued','running')
   AND (wd.concurrency_limit=0 OR (
      SELECT count(*) FROM step_runs active
      JOIN workflow_runs active_run ON active_run.id=active.run_id
      WHERE active_run.workflow_definition_id=r.workflow_definition_id AND active.status IN ('leased','running')
   ) < wd.concurrency_limit)
 ORDER BY q.priority DESC, q.available_at, q.created_at
 FOR UPDATE OF q SKIP LOCKED
 LIMIT 1
), claimed AS (
 UPDATE task_queue q SET claimed_by=$1, lease_expires_at=now()+$2::interval
 FROM candidate c WHERE q.step_run_id=c.step_run_id
 RETURNING q.step_run_id, q.created_at
)
UPDATE step_runs sr SET status='leased', lease_owner=$1, lease_expires_at=now()+$2::interval,
 heartbeat_at=now(), attempt=attempt+1, started_at=COALESCE(sr.started_at,now())
FROM claimed c, workflow_runs r
WHERE sr.id=c.step_run_id AND r.id=sr.run_id
RETURNING sr.id,sr.run_id,sr.step_name,sr.activity_name,sr.idempotency_key,sr.attempt,sr.max_attempts,sr.timeout_seconds,sr.initial_backoff_seconds,sr.input,c.created_at,r.traceparent`, workerID, lease.String()).Scan(
		&task.StepRunID, &task.RunID, &task.StepName, &task.ActivityName, &task.IdempotencyKey, &task.Attempt, &task.MaxAttempts, &timeoutSeconds, &backoffSeconds, &task.Input, &task.EnqueuedAt, &task.TraceParent)
	if err == pgx.ErrNoRows {
		return nil, tx.Commit(ctx)
	}
	if err != nil {
		return nil, err
	}
	task.Timeout = time.Duration(timeoutSeconds) * time.Second
	task.InitialBackoff = time.Duration(backoffSeconds) * time.Second
	if _, err = tx.Exec(ctx, `UPDATE workflow_runs SET status='running',started_at=COALESCE(started_at,now()) WHERE id=$1 AND status='queued'`, task.RunID); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.leased',jsonb_build_object('workerId',$3::text,'attempt',$4::integer))`, task.RunID, task.StepRunID, workerID, task.Attempt); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &task, nil
}

// ResolveInput expands {$from:"stepId.path.to.value"} references at dispatch time.
func (s *Store) ResolveInput(ctx context.Context, task Task) (json.RawMessage, error) {
	var input any
	if err := json.Unmarshal(task.Input, &input); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT step_name,output FROM step_runs WHERE run_id=$1 AND output IS NOT NULL`, task.RunID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	outputs := map[string]any{}
	for rows.Next() {
		var name string
		var raw []byte
		if err = rows.Scan(&name, &raw); err != nil {
			return nil, err
		}
		var value any
		if err = json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		outputs[name] = value
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var runInput []byte
	if err = s.Pool.QueryRow(ctx, `SELECT input FROM workflow_runs WHERE id=$1`, task.RunID).Scan(&runInput); err != nil {
		return nil, err
	}
	var runValue any
	if err = json.Unmarshal(runInput, &runValue); err != nil {
		return nil, err
	}
	outputs["run"] = map[string]any{"input": runValue}
	resolved, err := resolveRefs(input, outputs)
	if err != nil {
		return nil, err
	}
	return json.Marshal(resolved)
}

func resolveRefs(v any, outputs map[string]any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := x["$from"].(string); ok && len(x) == 1 {
			parts := strings.Split(ref, ".")
			current, ok := outputs[parts[0]]
			if !ok {
				return nil, fmt.Errorf("reference step %q has no output", parts[0])
			}
			for _, part := range parts[1:] {
				object, ok := current.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("reference %q is not an object", ref)
				}
				current, ok = object[part]
				if !ok {
					return nil, fmt.Errorf("reference %q does not exist", ref)
				}
			}
			return current, nil
		}
		result := map[string]any{}
		for k, child := range x {
			next, err := resolveRefs(child, outputs)
			if err != nil {
				return nil, err
			}
			result[k] = next
		}
		return result, nil
	case []any:
		result := make([]any, len(x))
		for i, child := range x {
			next, err := resolveRefs(child, outputs)
			if err != nil {
				return nil, err
			}
			result[i] = next
		}
		return result, nil
	default:
		return v, nil
	}
}

func (s *Store) Heartbeat(ctx context.Context, workerID, stepRunID string, lease time.Duration) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE step_runs SET heartbeat_at=now(),lease_expires_at=now()+$1::interval WHERE id=$2 AND lease_owner=$3 AND status IN ('leased','running')`, lease.String(), stepRunID, workerID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, tx.Commit(ctx)
	}
	if _, err = tx.Exec(ctx, `UPDATE task_queue SET lease_expires_at=now()+$1::interval WHERE step_run_id=$2 AND claimed_by=$3`, lease.String(), stepRunID, workerID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// CompleteTask is the commit fence: only the worker holding the current lease
// can commit a result. Activity integrations receive Task.IdempotencyKey and
// must use it for their own externally-visible side effects.
func (s *Store) CompleteTask(ctx context.Context, workerID string, task Task, output json.RawMessage) (bool, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var status, runStatus string
	// Locking the run row first serialises the completion of its steps. Without
	// it, two parents that finish in the same instant each read the other as still
	// running, so neither one releases the join step and the run stalls blocked.
	err = tx.QueryRow(ctx, `SELECT status FROM workflow_runs WHERE id=$1 FOR UPDATE`, task.RunID).Scan(&runStatus)
	if err == pgx.ErrNoRows {
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `SELECT status FROM step_runs WHERE id=$1 AND lease_owner=$2 AND lease_expires_at>now() FOR UPDATE`, task.StepRunID, workerID).Scan(&status)
	if err == pgx.ErrNoRows {
		return false, tx.Commit(ctx)
	}
	if err != nil {
		return false, err
	}
	if status != "leased" && status != "running" {
		return false, tx.Commit(ctx)
	}
	if len(output) == 0 {
		output = []byte(`{}`)
	}
	// A cancelled run must stay cancelled even if the worker finished its
	// in-flight step after the operator pressed cancel.
	if runStatus == "cancelled" {
		if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='cancelled',output=$1,finished_at=now(),lease_owner=NULL,lease_expires_at=NULL WHERE id=$2`, output, task.StepRunID); err != nil {
			return false, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM task_queue WHERE step_run_id=$1`, task.StepRunID); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.discarded',jsonb_build_object('reason','run_cancelled','attempt',$3::integer))`, task.RunID, task.StepRunID, task.Attempt)
		return true, firstErr(err, tx.Commit(ctx))
	}
	if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='succeeded',output=$1,finished_at=now(),lease_owner=NULL,lease_expires_at=NULL WHERE id=$2`, output, task.StepRunID); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM task_queue WHERE step_run_id=$1`, task.StepRunID); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.succeeded',jsonb_build_object('attempt',$3::integer))`, task.RunID, task.StepRunID, task.Attempt); err != nil {
		return false, err
	}
	// Only queue blocked children after every dependency has succeeded. The
	// unique task_queue key makes this idempotent even under racing completions.
	if _, err = tx.Exec(ctx, `WITH ready AS (UPDATE step_runs child SET status='queued',available_at=now() WHERE child.run_id=$1 AND child.status='blocked' AND NOT EXISTS (SELECT 1 FROM unnest(child.depends_on) dep JOIN step_runs parent ON parent.run_id=child.run_id AND parent.step_name=dep WHERE parent.status<>'succeeded') RETURNING child.id,child.run_id,child.step_name), enqueued AS (INSERT INTO task_queue(step_run_id) SELECT id FROM ready ON CONFLICT DO NOTHING RETURNING step_run_id) INSERT INTO run_events(run_id,step_run_id,event_type,payload) SELECT ready.run_id,ready.id,'step.queued',jsonb_build_object('step',ready.step_name) FROM ready JOIN enqueued ON enqueued.step_run_id=ready.id`, task.RunID); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `UPDATE workflow_runs SET status='succeeded',finished_at=now() WHERE id=$1 AND status IN ('queued','running') AND NOT EXISTS (SELECT 1 FROM step_runs WHERE run_id=$1 AND status NOT IN ('succeeded','cancelled'))`, task.RunID); err != nil {
		return false, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,event_type,payload) SELECT $1,'run.succeeded','{}'::jsonb WHERE EXISTS (SELECT 1 FROM workflow_runs WHERE id=$1 AND status='succeeded')`, task.RunID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

func (s *Store) FailTask(ctx context.Context, workerID string, task Task, cause error, delay time.Duration) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var attempt, max int
	var runID, runStatus string
	if err = tx.QueryRow(ctx, `SELECT run_id FROM step_runs WHERE id=$1`, task.StepRunID).Scan(&runID); err == pgx.ErrNoRows {
		return tx.Commit(ctx)
	} else if err != nil {
		return err
	}
	// Same run-level serialisation as CompleteTask: the dead-letter path parks and
	// fails sibling steps, so it must not interleave with their completions.
	if err = tx.QueryRow(ctx, `SELECT status FROM workflow_runs WHERE id=$1 FOR UPDATE`, runID).Scan(&runStatus); err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `SELECT attempt,max_attempts FROM step_runs WHERE id=$1 AND lease_owner=$2 AND lease_expires_at>now() FOR UPDATE`, task.StepRunID, workerID).Scan(&attempt, &max)
	if err == pgx.ErrNoRows {
		return tx.Commit(ctx)
	}
	if err != nil {
		return err
	}
	errPayload, _ := json.Marshal(map[string]string{"message": cause.Error(), "type": "activity_error"})
	if runStatus == "cancelled" {
		if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='cancelled',finished_at=now(),lease_owner=NULL,lease_expires_at=NULL WHERE id=$1`, task.StepRunID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM task_queue WHERE step_run_id=$1`, task.StepRunID)
		return firstErr(err, tx.Commit(ctx))
	}
	if attempt < max {
		if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='queued',error=$1,lease_owner=NULL,lease_expires_at=NULL,available_at=now()+$2::interval WHERE id=$3`, errPayload, delay.String(), task.StepRunID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE task_queue SET claimed_by=NULL,lease_expires_at=NULL,available_at=now()+$1::interval WHERE step_run_id=$2`, delay.String(), task.StepRunID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.retry_scheduled',jsonb_build_object('attempt',$3::integer,'error',$4::text,'delay',$5::text))`, runID, task.StepRunID, attempt, cause.Error(), delay.String())
	} else {
		if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='dead_letter',error=$1,finished_at=now(),lease_owner=NULL,lease_expires_at=NULL WHERE id=$2`, errPayload, task.StepRunID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM task_queue WHERE step_run_id=$1`, task.StepRunID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO dead_letters(step_run_id,reason,payload) VALUES($1,$2,$3)`, task.StepRunID, cause.Error(), errPayload); err != nil {
			return err
		}
		// The run can no longer complete; park everything still in flight so the
		// queue only ever holds work that can reach a terminal state.
		if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='blocked',lease_owner=NULL,lease_expires_at=NULL WHERE run_id=$1 AND status IN ('queued','leased','running')`, runID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM task_queue q USING step_runs s WHERE q.step_run_id=s.id AND s.run_id=$1`, runID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE workflow_runs SET status='failed',finished_at=now() WHERE id=$1 AND status<>'cancelled'`, runID); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.dead_lettered',jsonb_build_object('error',$3::text,'attempts',$4::integer))`, runID, task.StepRunID, cause.Error(), attempt); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,event_type,payload) VALUES($1,'run.failed',jsonb_build_object('step',$2::text))`, runID, task.StepName)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReclaimExpired returns tasks abandoned by dead workers to the queue.
func (s *Store) ReclaimExpired(ctx context.Context) (int64, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var reclaimed int64
	err = tx.QueryRow(ctx, `WITH expired AS (
		UPDATE step_runs SET status='queued',lease_owner=NULL,lease_expires_at=NULL,available_at=now()
		WHERE status IN ('leased','running') AND lease_expires_at<now()
		  AND run_id IN (SELECT id FROM workflow_runs WHERE status IN ('queued','running'))
		RETURNING id,run_id),
		requeued AS (UPDATE task_queue q SET claimed_by=NULL,lease_expires_at=NULL,available_at=now()
			FROM expired e WHERE q.step_run_id=e.id RETURNING 1),
		logged AS (INSERT INTO run_events(run_id,step_run_id,event_type,payload)
			SELECT run_id,id,'step.lease_reclaimed','{}'::jsonb FROM expired RETURNING 1)
		SELECT count(*) FROM expired`).Scan(&reclaimed)
	if err != nil {
		return 0, err
	}
	// A lease that outlived a cancelled run must not stay in a live state.
	if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='cancelled',finished_at=now(),lease_owner=NULL,lease_expires_at=NULL
		WHERE status IN ('leased','running') AND run_id IN (SELECT id FROM workflow_runs WHERE status='cancelled')`); err != nil {
		return 0, err
	}
	return reclaimed, tx.Commit(ctx)
}

func (s *Store) BeatWorker(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO worker_heartbeats(worker_id,last_seen_at) VALUES($1,now()) ON CONFLICT(worker_id) DO UPDATE SET last_seen_at=excluded.last_seen_at`, id)
	return err
}

type WorkerInfo struct {
	ID         string    `json:"id"`
	LastSeenAt time.Time `json:"lastSeenAt"`
	Tasks      int       `json:"tasks"`
	Handled    int       `json:"handled"`
	Active     bool      `json:"active"`
}

func (s *Store) ListWorkers(ctx context.Context) ([]WorkerInfo, error) {
	// lease_owner is cleared when a step commits, so the lifetime count comes from
	// the append-only log instead of the projection.
	rows, err := s.Pool.Query(ctx, `SELECT w.worker_id,w.last_seen_at,
			(SELECT count(*) FROM step_runs sr WHERE sr.lease_owner=w.worker_id AND sr.status IN ('leased','running'))::integer,
			(SELECT count(*) FROM run_events e WHERE e.event_type='step.leased' AND e.payload->>'workerId'=w.worker_id)::integer,
			w.last_seen_at>now()-interval '60 seconds'
		FROM worker_heartbeats w ORDER BY w.last_seen_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkerInfo{}
	for rows.Next() {
		var w WorkerInfo
		if err = rows.Scan(&w.ID, &w.LastSeenAt, &w.Tasks, &w.Handled, &w.Active); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) CancelRun(ctx context.Context, runID string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE workflow_runs SET status='cancelled',finished_at=now() WHERE id=$1 AND status IN ('queued','running','scheduled')`, runID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='cancelled',finished_at=now() WHERE run_id=$1 AND status IN ('blocked','queued')`, runID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM task_queue q USING step_runs s WHERE q.step_run_id=s.id AND s.run_id=$1`, runID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,event_type) VALUES($1,'run.cancelled')`, runID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// retryStepTx resets a step and its whole downstream subtree, so re-running a
// failed node replays the work that depended on its output rather than leaving
// stale or cancelled successors behind.
func retryStepTx(ctx context.Context, tx pgx.Tx, stepID string) (string, error) {
	var runID, stepName string
	err := tx.QueryRow(ctx, `SELECT run_id,step_name FROM step_runs WHERE id=$1 AND status IN ('failed','dead_letter','cancelled')`, stepID).Scan(&runID, &stepName)
	if err != nil {
		return "", err
	}
	// Same run-first lock order as the worker commit paths, so a manual retry
	// cannot interleave with a step of this run still finishing in the background.
	if _, err = tx.Exec(ctx, `SELECT 1 FROM workflow_runs WHERE id=$1 FOR UPDATE`, runID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `WITH RECURSIVE subtree AS (
		SELECT id,step_name FROM step_runs WHERE id=$1
		UNION ALL
		SELECT c.id,c.step_name FROM step_runs c JOIN subtree p ON c.run_id=(SELECT run_id FROM step_runs WHERE id=$1) AND p.step_name = ANY(c.depends_on))
		UPDATE step_runs SET status='blocked',attempt=0,error=NULL,output=NULL,started_at=NULL,finished_at=NULL,lease_owner=NULL,lease_expires_at=NULL,available_at=now()
		WHERE run_id=(SELECT run_id FROM step_runs WHERE id=$1) AND id IN (SELECT id FROM subtree)`, stepID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE step_runs SET status='queued' WHERE id=$1`, stepID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE dead_letters SET resolved_at=now() WHERE step_run_id=$1 AND resolved_at IS NULL`, stepID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO task_queue(step_run_id,available_at) VALUES($1,now())
		ON CONFLICT(step_run_id) DO UPDATE SET claimed_by=NULL,lease_expires_at=NULL,available_at=now()`, stepID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `UPDATE workflow_runs SET status='queued',finished_at=NULL,started_at=NULL WHERE id=$1 AND status IN ('failed','cancelled')`, runID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO run_events(run_id,step_run_id,event_type,payload) VALUES($1,$2,'step.manually_retried',jsonb_build_object('step',$3::text))`, runID, stepID, stepName); err != nil {
		return "", err
	}
	return runID, nil
}

func (s *Store) RetryStep(ctx context.Context, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = retryStepTx(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RetryRun re-queues every step that is not terminal-success and returns how
// many were reset.
func (s *Store) RetryRun(ctx context.Context, runID string) (int, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id FROM step_runs WHERE run_id=$1 AND status IN ('failed','dead_letter','cancelled') ORDER BY created_at`, runID)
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
	if len(ids) == 0 {
		return 0, pgx.ErrNoRows
	}
	for _, id := range ids {
		if _, err = retryStepTx(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	return len(ids), tx.Commit(ctx)
}

type DeadLetter struct {
	ID         string          `json:"id"`
	StepRunID  string          `json:"stepRunId"`
	RunID      string          `json:"runId"`
	Workflow   string          `json:"workflowName"`
	StepName   string          `json:"stepName"`
	Reason     string          `json:"reason"`
	Payload    json.RawMessage `json:"payload"`
	CreatedAt  time.Time       `json:"createdAt"`
	ResolvedAt *time.Time      `json:"resolvedAt"`
}

func (s *Store) ListDeadLetters(ctx context.Context, limit int) ([]DeadLetter, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.Pool.Query(ctx, `SELECT d.id,d.step_run_id,sr.run_id,w.name,sr.step_name,d.reason,d.payload,d.created_at,d.resolved_at
		FROM dead_letters d JOIN step_runs sr ON sr.id=d.step_run_id JOIN workflow_runs r ON r.id=sr.run_id JOIN workflow_definitions w ON w.id=r.workflow_definition_id
		ORDER BY d.resolved_at NULLS LAST, d.created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DeadLetter{}
	for rows.Next() {
		var d DeadLetter
		if err = rows.Scan(&d.ID, &d.StepRunID, &d.RunID, &d.Workflow, &d.StepName, &d.Reason, &d.Payload, &d.CreatedAt, &d.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) ResolveDeadLetter(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE dead_letters SET resolved_at=now() WHERE id=$1 AND resolved_at IS NULL`, id)
	return err
}

// LogLines projects the append-only event log into the readable stream the
// dashboard shows, so a run can be diagnosed without shipping a log collector.
func (s *Store) LogLines(ctx context.Context, runID string) ([]LogLine, error) {
	rows, err := s.Pool.Query(ctx, `SELECT e.id,e.event_type,COALESCE(sr.step_name,w.name||' v'||w.version::text),e.payload,e.occurred_at
		FROM run_events e LEFT JOIN step_runs sr ON sr.id=e.step_run_id
		JOIN workflow_runs r ON r.id=e.run_id JOIN workflow_definitions w ON w.id=r.workflow_definition_id
		WHERE e.run_id=$1 ORDER BY e.id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LogLine{}
	for rows.Next() {
		var l LogLine
		var raw []byte
		if err = rows.Scan(&l.Seq, &l.Type, &l.Source, &raw, &l.At); err != nil {
			return nil, err
		}
		var payload map[string]any
		_ = json.Unmarshal(raw, &payload)
		l.Payload = payload
		l.Message = logMessage(l.Type, payload)
		l.Level = logLevel(l.Type)
		out = append(out, l)
	}
	return out, rows.Err()
}

type LogLine struct {
	Seq     int            `json:"seq"`
	At      time.Time      `json:"at"`
	Level   string         `json:"level"`
	Type    string         `json:"type"`
	Source  string         `json:"source"`
	Message string         `json:"message"`
	Payload map[string]any `json:"payload"`
}

func logLevel(eventType string) string {
	switch {
	case strings.Contains(eventType, "dead_letter"), strings.Contains(eventType, "failed"), strings.Contains(eventType, "error"):
		return "error"
	case strings.Contains(eventType, "retry"), strings.Contains(eventType, "reclaim"), strings.Contains(eventType, "discard"), strings.Contains(eventType, "cancel"):
		return "warn"
	default:
		return "info"
	}
}

func logMessage(eventType string, payload map[string]any) string {
	switch eventType {
	case "run.created":
		return fmt.Sprintf("run created for %s v%v", payload["workflow"], payload["version"])
	case "step.leased":
		return fmt.Sprintf("attempt %v leased by %v", payload["attempt"], payload["workerId"])
	case "step.succeeded":
		return fmt.Sprintf("completed on attempt %v", payload["attempt"])
	case "step.retry_scheduled":
		return fmt.Sprintf("attempt %v failed: %v (retry in %v)", payload["attempt"], payload["error"], payload["delay"])
	case "step.dead_lettered":
		return fmt.Sprintf("dead-lettered after %v attempts: %v", payload["attempts"], payload["error"])
	case "step.queued":
		return fmt.Sprintf("step %v released to the queue", payload["step"])
	default:
		return eventType
	}
}

func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
