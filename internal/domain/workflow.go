package domain

import (
	"fmt"
	"time"
)

// WorkflowSpec is deliberately JSON-native: it is the contract shared by the
// code-first definition API and the visual DAG editor.
type WorkflowSpec struct {
	Description      string `json:"description,omitempty"`
	ConcurrencyLimit int    `json:"concurrencyLimit,omitempty"`
	Steps            []Step `json:"steps"`
}

type Step struct {
	ID        string      `json:"id"`
	Kind      string      `json:"kind"` // registered activity name
	DependsOn []string    `json:"dependsOn,omitempty"`
	Input     interface{} `json:"input,omitempty"`
	Retry     RetryPolicy `json:"retry,omitempty"`
	Timeout   string      `json:"timeout,omitempty"`
}

type RetryPolicy struct {
	MaxAttempts    int    `json:"maxAttempts,omitempty"`
	InitialBackoff string `json:"initialBackoff,omitempty"`
	MaxBackoff     string `json:"maxBackoff,omitempty"`
}

func (s WorkflowSpec) Validate() error {
	if len(s.Steps) == 0 {
		return fmt.Errorf("workflow must contain at least one step")
	}
	if s.ConcurrencyLimit < 0 {
		return fmt.Errorf("concurrencyLimit cannot be negative")
	}
	steps := make(map[string]Step, len(s.Steps))
	for _, step := range s.Steps {
		if step.ID == "" || step.Kind == "" {
			return fmt.Errorf("every step needs id and kind")
		}
		if _, exists := steps[step.ID]; exists {
			return fmt.Errorf("duplicate step id %q", step.ID)
		}
		if step.Retry.MaxAttempts < 0 {
			return fmt.Errorf("step %q: maxAttempts cannot be negative", step.ID)
		}
		for _, value := range []string{step.Timeout, step.Retry.InitialBackoff, step.Retry.MaxBackoff} {
			if value != "" {
				if _, err := time.ParseDuration(value); err != nil {
					return fmt.Errorf("step %q: invalid duration %q", step.ID, value)
				}
			}
		}
		steps[step.ID] = step
	}
	for _, step := range s.Steps {
		for _, dep := range step.DependsOn {
			if dep == step.ID {
				return fmt.Errorf("step %q cannot depend on itself", step.ID)
			}
			if _, ok := steps[dep]; !ok {
				return fmt.Errorf("step %q depends on unknown step %q", step.ID, dep)
			}
		}
	}
	visiting, visited := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		if visiting[id] {
			return fmt.Errorf("workflow contains a dependency cycle at %q", id)
		}
		if visited[id] {
			return nil
		}
		visiting[id] = true
		for _, dep := range steps[id].DependsOn {
			if err := visit(dep); err != nil {
				return err
			}
		}
		visiting[id] = false
		visited[id] = true
		return nil
	}
	for id := range steps {
		if err := visit(id); err != nil {
			return err
		}
	}
	return nil
}
