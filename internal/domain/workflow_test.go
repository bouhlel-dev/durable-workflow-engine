package domain

import "testing"

func TestValidateRejectsCycle(t *testing.T) {
	s := WorkflowSpec{Steps: []Step{{ID: "a", Kind: "test", DependsOn: []string{"b"}}, {ID: "b", Kind: "test", DependsOn: []string{"a"}}}}
	if err := s.Validate(); err == nil {
		t.Fatal("expected cycle error")
	}
}

func TestValidateAcceptsDAG(t *testing.T) {
	s := WorkflowSpec{Steps: []Step{{ID: "extract", Kind: "extract"}, {ID: "translate", Kind: "translate", DependsOn: []string{"extract"}}}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}
