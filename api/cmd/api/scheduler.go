package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/example/durable-workflow-engine/internal/observability"
	"github.com/example/durable-workflow-engine/internal/store"
	"github.com/robfig/cron/v3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

type scheduler struct {
	store  *store.Store
	log    *slog.Logger
	parser cron.Parser
}

func newScheduler(s *store.Store, l *slog.Logger) *scheduler {
	return &scheduler{store: s, log: l, parser: cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)}
}
func (s *scheduler) next(expr string, from time.Time) (time.Time, error) {
	parsed, err := s.parser.Parse(expr)
	if err != nil {
		return time.Time{}, err
	}
	return parsed.Next(from), nil
}
func (s *scheduler) run(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if n, err := s.store.PromoteDueRuns(ctx, now); err != nil {
				s.log.Error("delayed run promotion failed", "error", err)
			} else if n > 0 {
				s.log.Info("delayed runs released", "count", n)
			}
			if _, err := s.store.MaterializeDueSchedules(ctx, now, s.next); err != nil {
				s.log.Error("schedule materialization failed", "error", err)
			}
			fires, err := s.store.PendingScheduleFires(ctx)
			if err != nil {
				s.log.Error("schedule fire read failed", "error", err)
				continue
			}
			for _, fire := range fires {
				// A span per fire gives scheduled runs the same single-trace-per-run
				// shape as runs submitted through the API.
				fireCtx, span := otel.Tracer("workflow-api").Start(ctx, "schedule.fire", trace.WithAttributes(
					attribute.String("workflow.schedule_id", fire.ID),
					attribute.String("workflow.name", fire.WorkflowName)))
				run, _, err := s.store.CreateRun(fireCtx, fire.WorkflowName, fire.Key, fire.Input, now)
				if err != nil {
					span.RecordError(err)
					span.SetStatus(codes.Error, "schedule run creation failed")
					span.End()
					s.log.Error("schedule run creation failed", "fire", fire.ID, "error", err)
					continue
				}
				span.SetAttributes(attribute.String("workflow.run_id", run.ID))
				span.End()
				observability.RunsSubmitted.WithLabelValues(fire.WorkflowName, run.Status).Inc()
				if err := s.store.MarkScheduleFireEmitted(ctx, fire.ID); err != nil {
					s.log.Error("schedule fire acknowledgement failed", "fire", fire.ID, "error", err)
				}
			}
		}
	}
}
