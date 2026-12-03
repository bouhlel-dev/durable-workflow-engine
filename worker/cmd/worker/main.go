package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/example/durable-workflow-engine/internal/activities"
	"github.com/example/durable-workflow-engine/internal/observability"
	"github.com/example/durable-workflow-engine/internal/store"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdownTracing := observability.InitTracing(ctx, "workflow-worker")
	defer shutdownTracing(context.Background())
	st, err := store.Open(ctx, env("DATABASE_URL", "postgres://workflow:workflow@localhost:5432/workflow?sslmode=disable"))
	if err != nil {
		logger.Error("database connection failed", "error", err)
		os.Exit(1)
	}
	defer st.Close()
	metricsServer := &http.Server{Addr: env("METRICS_ADDR", ":9090"), Handler: promhttp.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = metricsServer.ListenAndServe() }()
	id := env("WORKER_ID", fmtID())
	lease := duration("LEASE_DURATION", 30*time.Second)
	poll := duration("POLL_INTERVAL", 200*time.Millisecond)
	concurrency := intEnv("WORKER_CONCURRENCY", 4)
	grace := duration("SHUTDOWN_GRACE", 25*time.Second)
	registry := activities.NewRegistry()
	logger.Info("worker started", "workerId", id, "concurrency", concurrency, "lease", lease.String(), "activities", registry.Names())

	// stateCtx outlives the signal so in-flight steps can still heartbeat and
	// commit while the worker drains; only the activity context is cancelled.
	stateCtx, drain := context.WithCancel(context.Background())
	var inflight sync.WaitGroup
	sem := make(chan struct{}, concurrency)
	go recoveryLoop(stateCtx, st, logger)
	go heartbeatLoop(stateCtx, st, id, logger)

loop:
	for {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break loop
		}
		task, err := st.ClaimTask(ctx, id, lease)
		if err != nil {
			<-sem
			if ctx.Err() != nil {
				break loop
			}
			logger.Error("claim failed", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
			continue
		}
		if task == nil {
			<-sem
			select {
			case <-ctx.Done():
			case <-time.After(poll):
			}
			continue
		}
		inflight.Add(1)
		go func(t store.Task) {
			defer inflight.Done()
			defer func() { <-sem }()
			run(stateCtx, st, registry, id, lease, t, logger)
		}(*task)
	}

	logger.Info("draining in-flight steps", "workerId", id, "grace", grace.String())
	waitTimeout(&inflight, grace)
	drain()
	metricsServer.Close()
	logger.Info("worker stopped", "workerId", id)
}

func run(parent context.Context, st *store.Store, registry activities.Registry, workerID string, lease time.Duration, task store.Task, log *slog.Logger) {
	execCtx, cancel := context.WithTimeout(parent, task.Timeout)
	defer cancel()
	observability.StepAttempts.WithLabelValues(task.ActivityName).Inc()
	if !task.EnqueuedAt.IsZero() {
		observability.StepQueueWait.WithLabelValues(task.ActivityName).Observe(time.Since(task.EnqueuedAt).Seconds())
	}
	started := time.Now()
	defer func() {
		observability.StepLatency.WithLabelValues(task.ActivityName).Observe(time.Since(started).Seconds())
	}()
	ctx, span := otel.Tracer("workflow-worker").Start(
		observability.SpanContextFromTraceparent(execCtx, task.TraceParent), "workflow.step "+task.StepName)
	defer span.End()
	span.SetAttributes(
		attribute.String("workflow.run_id", task.RunID),
		attribute.String("workflow.step_run_id", task.StepRunID),
		attribute.String("workflow.step", task.StepName),
		attribute.String("workflow.activity", task.ActivityName),
		attribute.String("workflow.worker_id", workerID),
		attribute.Int("workflow.attempt", task.Attempt))
	log.Info("step started", "runId", task.RunID, "stepRunId", task.StepRunID, "step", task.StepName,
		"activity", task.ActivityName, "attempt", task.Attempt, "workerId", workerID)

	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(atLeast(lease/3, time.Second))
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-parent.Done():
				return
			case <-ticker.C:
				ok, err := st.Heartbeat(parent, workerID, task.StepRunID, lease)
				if err != nil {
					log.Warn("heartbeat failed", "stepRunId", task.StepRunID, "error", err)
					continue
				}
				if !ok {
					log.Warn("lease lost, abandoning activity", "stepRunId", task.StepRunID)
					cancel()
					return
				}
			}
		}
	}()

	input, err := st.ResolveInput(parent, task)
	var output json.RawMessage
	if err == nil {
		output, err = registry.Execute(ctx, task.ActivityName, activities.Request{
			RunID: task.RunID, StepRunID: task.StepRunID, Activity: task.ActivityName,
			Attempt: task.Attempt, IdempotencyKey: task.IdempotencyKey, Input: input,
		})
	}
	if err == nil {
		committed, finishErr := st.CompleteTask(parent, workerID, task, output)
		if finishErr != nil {
			log.Error("completion failed", "runId", task.RunID, "stepRunId", task.StepRunID, "error", finishErr)
			return
		}
		if !committed {
			log.Warn("completion fenced by expired lease", "runId", task.RunID, "stepRunId", task.StepRunID)
			return
		}
		log.Info("step succeeded", "runId", task.RunID, "stepRunId", task.StepRunID, "step", task.StepName,
			"attempt", task.Attempt, "durationMs", time.Since(started).Milliseconds())
		return
	}
	observability.StepFailures.WithLabelValues(task.ActivityName).Inc()
	delay := exponentialBackoff(task.InitialBackoff, task.Attempt)
	if ctxErr := ctx.Err(); ctxErr != nil && parent.Err() == nil {
		err = fmt.Errorf("step timed out after %s: %w", task.Timeout, ctxErr)
	}
	if storeErr := st.FailTask(parent, workerID, task, err, delay); storeErr != nil {
		log.Error("failure recording failed", "runId", task.RunID, "stepRunId", task.StepRunID, "error", storeErr)
	}
	log.Warn("step failed", "runId", task.RunID, "stepRunId", task.StepRunID, "step", task.StepName,
		"attempt", task.Attempt, "retryIn", delay.String(), "error", err.Error())
}

// exponentialBackoff doubles the configured initial backoff per attempt and caps
// the shift so a large attempt count cannot overflow into a absurd delay.
func exponentialBackoff(initial time.Duration, attempt int) time.Duration {
	if initial <= 0 {
		initial = time.Second
	}
	shift := attempt - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 6 {
		shift = 6
	}
	return initial << shift
}

func recoveryLoop(ctx context.Context, s *store.Store, l *slog.Logger) {
	tick := time.NewTicker(duration("RECOVERY_INTERVAL", 5*time.Second))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if n, err := s.ReclaimExpired(ctx); err != nil {
				l.Error("recovery failed", "error", err)
			} else if n > 0 {
				observability.LeasesReclaimed.Add(float64(n))
				l.Warn("reclaimed expired task leases", "count", n)
			}
		}
	}
}

func heartbeatLoop(ctx context.Context, s *store.Store, id string, l *slog.Logger) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := s.BeatWorker(ctx, id); err != nil {
				l.Warn("worker heartbeat failed", "error", err)
			}
		}
	}
}

func waitTimeout(wg *sync.WaitGroup, timeout time.Duration) {
	finished := make(chan struct{})
	go func() { wg.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(timeout):
	}
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}
func duration(k string, d time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(k)); err == nil && v > 0 {
		return v
	}
	return d
}
func intEnv(k string, d int) int {
	var n int
	if _, err := fmt.Sscanf(os.Getenv(k), "%d", &n); err == nil && n > 0 {
		return n
	}
	return d
}
func atLeast(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

// fmtID must be unique across horizontally scaled containers that share a
// start second, otherwise two workers hold the same lease owner.
func fmtID() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("worker-%d", time.Now().UnixNano())
	}
	return "worker-" + time.Now().UTC().Format("20060102150405") + "-" + hex.EncodeToString(buf)
}
