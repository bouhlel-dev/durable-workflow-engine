package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type Schedule struct {
	ID           string          `json:"id"`
	WorkflowName string          `json:"workflowName"`
	Cron         string          `json:"cron"`
	Input        json.RawMessage `json:"input"`
	NextRunAt    time.Time       `json:"nextRunAt"`
	Enabled      bool            `json:"enabled"`
}

func (s *Store) ListSchedules(ctx context.Context) ([]Schedule, error) {
	rows, err := s.Pool.Query(ctx, `SELECT sc.id,w.name,sc.cron_expression,sc.input,sc.next_run_at,sc.enabled
		FROM schedules sc JOIN workflow_definitions w ON w.id=sc.workflow_definition_id ORDER BY sc.next_run_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		var item Schedule
		if err = rows.Scan(&item.ID, &item.WorkflowName, &item.Cron, &item.Input, &item.NextRunAt, &item.Enabled); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM schedules WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}

func (s *Store) CreateSchedule(ctx context.Context, workflowName, expression string, input json.RawMessage, next time.Time) (Schedule, error) {
	if len(input) == 0 {
		input = []byte(`{}`)
	}
	var item Schedule
	err := s.Pool.QueryRow(ctx, `INSERT INTO schedules(workflow_definition_id,cron_expression,input,next_run_at) SELECT id,$2,$3,$4 FROM workflow_definitions WHERE name=$1 AND status='published' ORDER BY version DESC LIMIT 1 RETURNING id,$1,cron_expression,input,next_run_at,enabled`, workflowName, expression, input, next).Scan(&item.ID, &item.WorkflowName, &item.Cron, &item.Input, &item.NextRunAt, &item.Enabled)
	if err == pgx.ErrNoRows {
		return item, fmt.Errorf("published workflow %q not found", workflowName)
	}
	return item, err
}
func (s *Store) MaterializeDueSchedules(ctx context.Context, now time.Time, next func(string, time.Time) (time.Time, error)) (int, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT id,cron_expression,next_run_at FROM schedules WHERE enabled AND next_run_at <= $1 FOR UPDATE SKIP LOCKED`, now)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type due struct {
		id, expr string
		at       time.Time
	}
	items := []due{}
	for rows.Next() {
		var d due
		if err = rows.Scan(&d.id, &d.expr, &d.at); err != nil {
			return 0, err
		}
		items = append(items, d)
	}
	if err = rows.Err(); err != nil {
		return 0, err
	}
	for _, d := range items {
		following, e := next(d.expr, d.at)
		if e != nil {
			return 0, e
		}
		if _, err = tx.Exec(ctx, `INSERT INTO schedule_fires(schedule_id,scheduled_for) VALUES($1,$2) ON CONFLICT DO NOTHING`, d.id, d.at); err != nil {
			return 0, err
		}
		if _, err = tx.Exec(ctx, `UPDATE schedules SET next_run_at=$1 WHERE id=$2`, following, d.id); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(items), nil
}

type PendingFire struct {
	ID, WorkflowName, Key string
	Input                 json.RawMessage
}

func (s *Store) PendingScheduleFires(ctx context.Context) ([]PendingFire, error) {
	rows, err := s.Pool.Query(ctx, `SELECT f.id,w.name,('schedule:'||f.id::text),s.input FROM schedule_fires f JOIN schedules s ON s.id=f.schedule_id JOIN workflow_definitions w ON w.id=s.workflow_definition_id WHERE f.status='pending' ORDER BY f.created_at LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingFire{}
	for rows.Next() {
		var f PendingFire
		if err = rows.Scan(&f.ID, &f.WorkflowName, &f.Key, &f.Input); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
func (s *Store) MarkScheduleFireEmitted(ctx context.Context, id string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE schedule_fires SET status='emitted' WHERE id=$1`, id)
	return err
}
