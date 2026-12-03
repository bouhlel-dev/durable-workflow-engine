package observability

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

var (
	StepLatency     = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "workflow_step_duration_seconds", Help: "Wall-clock activity execution time per attempt", Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 120, 300}}, []string{"activity"})
	StepQueueWait   = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "workflow_step_queue_wait_seconds", Help: "Time a ready task waited before a worker leased it", Buckets: prometheus.DefBuckets}, []string{"activity"})
	StepAttempts    = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "workflow_step_attempts_total", Help: "Activity attempts started by workers"}, []string{"activity"})
	StepFailures    = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "workflow_step_failures_total", Help: "Failed activity attempts"}, []string{"activity"})
	LeasesReclaimed = prometheus.NewCounter(prometheus.CounterOpts{Name: "workflow_leases_reclaimed_total", Help: "Expired task leases reclaimed from dead workers"})
	RunsSubmitted   = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "workflow_runs_submitted_total", Help: "Runs accepted by the API"}, []string{"workflow", "status"})
)

func init() {
	prometheus.MustRegister(StepLatency, StepQueueWait, StepAttempts, StepFailures, LeasesReclaimed, RunsSubmitted)
}

// RegisterQueueDepth exposes the backlog the workers are meant to drain.
func RegisterQueueDepth(pool *pgxpool.Pool) {
	prometheus.MustRegister(newCollector(pool, "workflow_queue_depth", "Ready tasks waiting for a worker", "",
		`SELECT count(*) FROM task_queue WHERE claimed_by IS NULL AND available_at<=now()`))
}

// RegisterRunGauges projects control-plane state that is only authoritative in
// Postgres, so metrics cannot drift from the durable log across restarts.
func RegisterRunGauges(pool *pgxpool.Pool) {
	prometheus.MustRegister(newCollector(pool, "workflow_runs_total", "Runs by status", "status",
		`SELECT s.status, count(r.id) FROM (VALUES ('scheduled'),('queued'),('running'),('succeeded'),('failed'),('cancelled')) AS s(status)
		 LEFT JOIN workflow_runs r ON r.status=s.status GROUP BY s.status`))
	prometheus.MustRegister(newCollector(pool, "workflow_steps_in_flight", "Steps currently leased or running", "",
		`SELECT count(*) FROM step_runs WHERE status IN ('leased','running')`))
	prometheus.MustRegister(newCollector(pool, "workflow_dead_letters_open", "Unresolved dead letters", "",
		`SELECT count(*) FROM dead_letters WHERE resolved_at IS NULL`))
	prometheus.MustRegister(newCollector(pool, "workflow_workers_active", "Workers that heartbeated within 60 seconds", "",
		`SELECT count(*) FROM worker_heartbeats WHERE last_seen_at>now()-interval '60 seconds'`))
}

type collector struct {
	pool   *pgxpool.Pool
	name   string
	help   string
	label  string
	query  string
	ttl    time.Duration
	mu     sync.Mutex
	seen   time.Time
	series []point
}

type point struct {
	label string
	value float64
}

func newCollector(pool *pgxpool.Pool, name, help, label, query string) *collector {
	return &collector{pool: pool, name: name, help: help, label: label, query: query, ttl: 2 * time.Second}
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.descriptor()
}

func (c *collector) descriptor() *prometheus.Desc {
	var labels []string
	if c.label != "" {
		labels = []string{c.label}
	}
	return prometheus.NewDesc(c.name, c.help, labels, nil)
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.seen) >= c.ttl {
		rows, err := c.pool.Query(context.Background(), c.query)
		if err != nil {
			slog.Default().Warn("metric query failed", "metric", c.name, "error", err)
		} else {
			series := []point{}
			for rows.Next() {
				var p point
				if c.label == "" {
					err = rows.Scan(&p.value)
				} else {
					err = rows.Scan(&p.label, &p.value)
				}
				if err != nil {
					break
				}
				series = append(series, p)
			}
			closeErr := rows.Err()
			rows.Close()
			if err == nil && closeErr == nil {
				c.seen = time.Now()
				c.series = series
			}
		}
	}
	desc := c.descriptor()
	for _, p := range c.series {
		if c.label == "" {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, p.value)
		} else {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, p.value, p.label)
		}
	}
}
