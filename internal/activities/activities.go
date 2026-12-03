package activities

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

type Request struct {
	RunID, StepRunID, Activity, IdempotencyKey string
	Attempt                                    int
	Input                                      json.RawMessage
}
type Activity interface {
	Execute(context.Context, Request) (json.RawMessage, error)
}
type Registry map[string]Activity

// NewRegistry is the single place where workflow step kinds become code, so the
// API can validate a definition against exactly what workers can execute.
func NewRegistry() Registry {
	return Registry{
		"echo":               Echo{},
		"sleep":              Sleep{},
		"fail":               AlwaysFail{},
		"flaky":              Flaky{},
		"document.extract":   DocumentExtract{},
		"document.translate": Translate{},
		"document.summarize": Summarize{},
	}
}

func (r Registry) Names() []string {
	out := make([]string, 0, len(r))
	for name := range r {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (r Registry) Has(name string) bool {
	_, ok := r[name]
	return ok
}

func (r Registry) Execute(ctx context.Context, name string, req Request) (json.RawMessage, error) {
	activity, ok := r[name]
	if !ok {
		return nil, fmt.Errorf("activity %q is not registered", name)
	}
	return activity.Execute(ctx, req)
}

type Echo struct{}

func (Echo) Execute(_ context.Context, req Request) (json.RawMessage, error) {
	var input map[string]any
	if err := json.Unmarshal(req.Input, &input); err != nil {
		return nil, fmt.Errorf("echo input must be an object: %w", err)
	}
	input["idempotencyKey"] = req.IdempotencyKey
	return json.Marshal(input)
}

// Sleep exists so crash-recovery tests can hold a lease open across a kill.
type Sleep struct{}

func (Sleep) Execute(ctx context.Context, req Request) (json.RawMessage, error) {
	var input struct {
		Duration string `json:"duration"`
	}
	if err := json.Unmarshal(req.Input, &input); err != nil {
		return nil, err
	}
	d, err := time.ParseDuration(input.Duration)
	if err != nil || d <= 0 {
		return nil, fmt.Errorf("sleep needs a positive duration")
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(d):
		return json.Marshal(map[string]string{"slept": d.String(), "idempotencyKey": req.IdempotencyKey})
	}
}

// AlwaysFail drives the dead-letter path in tests and in the dashboard.
type AlwaysFail struct{}

func (AlwaysFail) Execute(_ context.Context, req Request) (json.RawMessage, error) {
	return nil, fmt.Errorf("fail activity: forced failure (idempotency key %s)", req.IdempotencyKey)
}

// Flaky fails until it has been attempted failTimes times, which is how the
// retry/backoff path is exercised without a fake clock.
type Flaky struct{}

func (Flaky) Execute(_ context.Context, req Request) (json.RawMessage, error) {
	var input struct {
		FailTimes int `json:"failTimes"`
	}
	if err := json.Unmarshal(req.Input, &input); err != nil {
		return nil, err
	}
	if req.Attempt <= input.FailTimes {
		return nil, fmt.Errorf("flaky activity: attempt %d of %d required failures", req.Attempt, input.FailTimes)
	}
	return json.Marshal(map[string]any{"succeededOnAttempt": req.Attempt, "idempotencyKey": req.IdempotencyKey})
}
