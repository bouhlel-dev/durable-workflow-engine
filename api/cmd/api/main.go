package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/example/durable-workflow-engine/internal/activities"
	"github.com/example/durable-workflow-engine/internal/domain"
	"github.com/example/durable-workflow-engine/internal/observability"
	"github.com/example/durable-workflow-engine/internal/store"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type api struct {
	store        *store.Store
	log          *slog.Logger
	scheduler    *scheduler
	registry     activities.Registry
	artifactDir  string
	tempoURL     string
	traceClient  *http.Client
	allowedHosts map[string]bool
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	shutdownTracing := observability.InitTracing(context.Background(), "workflow-api")
	defer shutdownTracing(context.Background())
	url := env("DATABASE_URL", "postgres://workflow:workflow@localhost:5432/workflow?sslmode=disable")
	bootCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := store.Open(bootCtx, url)
	if err != nil {
		logger.Error("database connection failed", "error", err)
		os.Exit(1)
	}
	defer st.Close()
	for attempt := 1; attempt <= 10; attempt++ {
		if err = st.Migrate(bootCtx); err == nil {
			break
		}
		select {
		case <-bootCtx.Done():
			logger.Error("migration failed", "error", err)
			os.Exit(1)
		case <-time.After(2 * time.Second):
		}
	}
	if err != nil {
		logger.Error("migration failed", "error", err)
		os.Exit(1)
	}
	observability.RegisterQueueDepth(st.Pool)
	observability.RegisterRunGauges(st.Pool)
	sched := newScheduler(st, logger)
	go sched.run(context.Background())
	a := api{
		store:        st,
		log:          logger,
		scheduler:    sched,
		registry:     activities.NewRegistry(),
		artifactDir:  env("ARTIFACT_DIR", "/data"),
		tempoURL:     strings.TrimSuffix(env("TEMPO_URL", "http://tempo:3200"), "/"),
		traceClient:  &http.Client{Timeout: 5 * time.Second},
		allowedHosts: map[string]bool{"http://localhost:3000": true, "http://localhost:5173": true, "http://127.0.0.1:5173": true},
	}
	for _, origin := range strings.Split(env("CORS_ORIGINS", ""), ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			a.allowedHosts[origin] = true
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.health)
	mux.HandleFunc("GET /readyz", a.health)
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("POST /v1/artifacts", a.uploadArtifact)
	mux.HandleFunc("GET /v1/artifacts", a.listArtifacts)
	mux.HandleFunc("GET /v1/artifacts/{id}", a.getArtifact)
	mux.HandleFunc("GET /v1/artifacts/{id}/content", a.downloadArtifact)
	mux.HandleFunc("GET /v1/workflows", a.listWorkflows)
	mux.HandleFunc("POST /v1/workflows", a.createWorkflow)
	mux.HandleFunc("POST /v1/workflows/{name}/runs", a.createRun)
	mux.HandleFunc("POST /v1/workflows/{name}/schedules", a.createSchedule)
	mux.HandleFunc("GET /v1/schedules", a.listSchedules)
	mux.HandleFunc("DELETE /v1/schedules/{id}", a.deleteSchedule)
	mux.HandleFunc("GET /v1/runs", a.listRuns)
	mux.HandleFunc("GET /v1/runs/{id}", a.getRun)
	mux.HandleFunc("GET /v1/runs/{id}/logs", a.getRunLogs)
	mux.HandleFunc("GET /v1/runs/{id}/trace", a.getRunTrace)
	mux.HandleFunc("POST /v1/runs/{id}/cancel", a.cancelRun)
	mux.HandleFunc("POST /v1/runs/{id}/retry", a.retryRun)
	mux.HandleFunc("POST /v1/steps/{id}/retry", a.retryStep)
	mux.HandleFunc("GET /v1/dead-letters", a.listDeadLetters)
	mux.HandleFunc("POST /v1/dead-letters/{id}/resolve", a.resolveDeadLetter)
	mux.HandleFunc("GET /v1/workers", a.listWorkers)
	mux.HandleFunc("GET /v1/activities", a.listActivities)
	mux.HandleFunc("GET /v1/stats", a.stats)
	server := http.Server{
		Addr:              env("HTTP_ADDR", ":8080"),
		Handler:           otelhttp.NewHandler(a.cors(a.logging(mux)), "workflow-api"),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	logger.Info("api listening", "addr", server.Addr, "artifactDir", a.artifactDir)
	if err = server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func (a api) health(w http.ResponseWriter, r *http.Request) {
	if err := a.store.Pool.Ping(r.Context()); err != nil {
		writeError(w, 503, "database unavailable")
		return
	}
	writeJSON(w, 200, map[string]string{"status": "ok"})
}

func (a api) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 50<<20)
	if err := r.ParseMultipartForm(50 << 20); err != nil {
		writeError(w, 400, "invalid upload: "+err.Error())
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, 400, "multipart field file is required")
		return
	}
	defer file.Close()
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !map[string]bool{".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".tif": true, ".tiff": true}[ext] {
		writeError(w, 400, "supported files: PDF, PNG, JPEG, TIFF")
		return
	}
	if err = os.MkdirAll(a.artifactDir, 0o750); err != nil {
		a.internalError(w, err)
		return
	}
	random := make([]byte, 12)
	if _, err = rand.Read(random); err != nil {
		a.internalError(w, err)
		return
	}
	name := hex.EncodeToString(random) + ext
	path := filepath.Join(a.artifactDir, name)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		a.internalError(w, err)
		return
	}
	written, copyErr := io.Copy(out, file)
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(path)
		a.internalError(w, firstErr(copyErr, closeErr))
		return
	}
	artifact, err := a.store.CreateArtifact(r.Context(), "document", filepath.Base(header.Filename), path, header.Header.Get("Content-Type"), written)
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 201, map[string]any{"artifact": artifact, "path": artifact.Path})
}

func (a api) listArtifacts(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := a.store.ListArtifacts(r.Context(), limit)
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a api) getArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := a.store.GetArtifact(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "artifact not found")
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, artifact)
}

// downloadArtifact resolves through the stored path only, so a tampered or
// relative database row can never escape the artifact volume.
func (a api) downloadArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := a.store.GetArtifact(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "artifact not found")
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	root, err := filepath.Abs(a.artifactDir)
	if err != nil {
		a.internalError(w, err)
		return
	}
	target, err := filepath.Abs(artifact.Path)
	if err != nil {
		a.internalError(w, err)
		return
	}
	if !strings.HasPrefix(target, root+string(filepath.Separator)) {
		writeError(w, 400, "artifact path rejected")
		return
	}
	file, err := os.Open(target)
	if err != nil {
		writeError(w, 404, "artifact content unavailable")
		return
	}
	defer file.Close()
	if artifact.ContentType != nil && *artifact.ContentType != "" {
		w.Header().Set("Content-Type", *artifact.ContentType)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", artifact.Filename))
	io.Copy(w, file)
}

type createWorkflowRequest struct {
	Name   string              `json:"name"`
	Status string              `json:"status"`
	Spec   domain.WorkflowSpec `json:"spec"`
}

func (a api) createWorkflow(w http.ResponseWriter, r *http.Request) {
	var req createWorkflowRequest
	if !decode(w, r, &req) {
		return
	}
	req.Name = strings.ToLower(strings.TrimSpace(req.Name))
	if len(req.Name) < 2 {
		writeError(w, 400, "name must be at least 2 characters")
		return
	}
	if req.Status == "" {
		req.Status = "published"
	}
	if req.Status != "draft" && req.Status != "published" {
		writeError(w, 400, "status must be draft or published")
		return
	}
	if err := req.Spec.Validate(); err != nil {
		writeError(w, 400, err.Error())
		return
	}
	for _, step := range req.Spec.Steps {
		if !a.registry.Has(step.Kind) {
			writeError(w, 400, fmt.Sprintf("step %q uses unregistered activity %q; available: %s",
				step.ID, step.Kind, strings.Join(a.registry.Names(), ", ")))
			return
		}
	}
	workflow, err := a.store.CreateWorkflow(r.Context(), req.Name, req.Spec, req.Status)
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 201, workflow)
}

func (a api) listWorkflows(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListWorkflows(r.Context())
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

type createRunRequest struct {
	Input json.RawMessage `json:"input"`
	RunAt string          `json:"runAt"`
}

func (a api) createRun(w http.ResponseWriter, r *http.Request) {
	var req createRunRequest
	if !decode(w, r, &req) {
		return
	}
	scheduledFor := time.Now()
	if req.RunAt != "" {
		parsed, err := time.Parse(time.RFC3339, req.RunAt)
		if err != nil {
			writeError(w, 400, "runAt must be an RFC3339 timestamp")
			return
		}
		scheduledFor = parsed
	}
	run, duplicate, err := a.store.CreateRun(r.Context(), r.PathValue("name"), r.Header.Get("Idempotency-Key"), req.Input, scheduledFor)
	if err != nil {
		switch {
		case strings.Contains(err.Error(), "not found"):
			writeError(w, 404, err.Error())
		case store.IsUnique(err):
			writeError(w, 409, "run with this idempotency key already exists")
		default:
			a.internalError(w, err)
			return
		}
		return
	}
	observability.RunsSubmitted.WithLabelValues(run.WorkflowName, run.Status).Inc()
	// Tagging the request span with the run id is what makes the whole run
	// retrievable from Tempo by searching that one attribute.
	trace.SpanFromContext(r.Context()).SetAttributes(
		attribute.String("workflow.run_id", run.ID),
		attribute.String("workflow.name", run.WorkflowName),
		attribute.Int("workflow.version", run.WorkflowVersion))
	code := 201
	if duplicate {
		code = 200
	}
	writeJSON(w, code, map[string]any{"run": run, "idempotentReplay": duplicate})
}

type createScheduleRequest struct {
	Cron  string          `json:"cron"`
	Input json.RawMessage `json:"input"`
}

func (a api) createSchedule(w http.ResponseWriter, r *http.Request) {
	var req createScheduleRequest
	if !decode(w, r, &req) {
		return
	}
	next, err := a.scheduler.next(req.Cron, time.Now().UTC())
	if err != nil {
		writeError(w, 400, "invalid cron: "+err.Error())
		return
	}
	item, err := a.store.CreateSchedule(r.Context(), r.PathValue("name"), req.Cron, req.Input, next)
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			writeError(w, 404, err.Error())
			return
		}
		a.internalError(w, err)
		return
	}
	writeJSON(w, 201, item)
}
func (a api) listSchedules(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListSchedules(r.Context())
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a api) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	if err := a.store.DeleteSchedule(r.Context(), r.PathValue("id")); errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "schedule not found")
		return
	} else if err != nil {
		a.internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a api) listRuns(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := a.store.ListRuns(r.Context(), r.URL.Query().Get("status"), r.URL.Query().Get("workflow"), limit)
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": runs})
}

func (a api) getRun(w http.ResponseWriter, r *http.Request) {
	run, steps, events, err := a.store.GetRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 404, "run not found")
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"run": run, "steps": steps, "events": json.RawMessage(events)})
}

func (a api) getRunLogs(w http.ResponseWriter, r *http.Request) {
	lines, err := a.store.LogLines(r.Context(), r.PathValue("id"))
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": lines})
}

func (a api) cancelRun(w http.ResponseWriter, r *http.Request) {
	cancelErr := a.store.CancelRun(r.Context(), r.PathValue("id"))
	if errors.Is(cancelErr, pgx.ErrNoRows) {
		writeError(w, 409, "run is not cancellable in its current state")
		return
	}
	if cancelErr != nil {
		a.internalError(w, cancelErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a api) retryStep(w http.ResponseWriter, r *http.Request) {
	err := a.store.RetryStep(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 409, "step is not retryable in its current state")
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a api) retryRun(w http.ResponseWriter, r *http.Request) {
	count, err := a.store.RetryRun(r.Context(), r.PathValue("id"))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, 409, "run has no retryable steps")
		return
	}
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"retriedSteps": count})
}

func (a api) listDeadLetters(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	items, err := a.store.ListDeadLetters(r.Context(), limit)
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a api) resolveDeadLetter(w http.ResponseWriter, r *http.Request) {
	if err := a.store.ResolveDeadLetter(r.Context(), r.PathValue("id")); err != nil {
		a.internalError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (a api) listWorkers(w http.ResponseWriter, r *http.Request) {
	items, err := a.store.ListWorkers(r.Context())
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (a api) listActivities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"items": a.registry.Names()})
}
func (a api) stats(w http.ResponseWriter, r *http.Request) {
	stats, err := a.store.Stats(r.Context())
	if err != nil {
		a.internalError(w, err)
		return
	}
	writeJSON(w, 200, stats)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	de := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	de.DisallowUnknownFields()
	if err := de.Decode(v); err != nil {
		writeError(w, 400, "invalid JSON: "+err.Error())
		return false
	}
	return true
}
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
func (a api) internalError(w http.ResponseWriter, err error) {
	a.log.Error("request failed", "error", err)
	writeError(w, 500, "internal server error")
}
func (a api) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		a.log.Info("http request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
			"duration", time.Since(started).String(), "runId", r.Header.Get("X-Workflow-Run-Id"))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (a api) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); a.allowedHosts[origin] {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type,Idempotency-Key")
			w.Header().Set("Access-Control-Allow-Methods", "GET,POST,DELETE,OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}
