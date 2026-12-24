package limits

import (
	"testing"
)

func TestWorkflowBoundsValidateAllLimits(t *testing.T) {
	for _, test := range []struct {
		name   string
		bounds WorkflowBounds
		valid  bool
	}{
		{name: "unspecified bounds use defaults", valid: true},
		{name: "minimum limits and zero spend", bounds: WorkflowBounds{MaxIterations: new(int64(1)), MaxToolCalls: new(int64(0)), MaxDurationSeconds: new(int64(1)), MaxConcurrentRuns: new(int64(1)), MaxRunCost: new("0.00")}, valid: true},
		{name: "maximum limits and fractional spend", bounds: WorkflowBounds{MaxIterations: new(int64(32)), MaxToolCalls: new(int64(128)), MaxDurationSeconds: new(int64(600)), MaxConcurrentRuns: new(int64(2147483647)), MaxRunCost: new("12.50")}, valid: true},
		{name: "no model iterations", bounds: WorkflowBounds{MaxIterations: new(int64(0))}},
		{name: "too many iterations", bounds: WorkflowBounds{MaxIterations: new(int64(33))}},
		{name: "negative tool calls", bounds: WorkflowBounds{MaxToolCalls: new(int64(-1))}},
		{name: "too many tool calls", bounds: WorkflowBounds{MaxToolCalls: new(int64(129))}},
		{name: "zero duration", bounds: WorkflowBounds{MaxDurationSeconds: new(int64(0))}},
		{name: "excess duration", bounds: WorkflowBounds{MaxDurationSeconds: new(int64(601))}},
		{name: "zero concurrent runs", bounds: WorkflowBounds{MaxConcurrentRuns: new(int64(0))}},
		{name: "excess concurrent runs", bounds: WorkflowBounds{MaxConcurrentRuns: new(int64(2147483648))}},
		{name: "negative cost", bounds: WorkflowBounds{MaxRunCost: new("-1")}},
		{name: "malformed cost", bounds: WorkflowBounds{MaxRunCost: new("0.not-a-number")}},
		{name: "cost too precise", bounds: WorkflowBounds{MaxRunCost: new("0.0000000000000")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.bounds.Valid(); got != test.valid {
				t.Fatalf("validity = %v, want %v", got, test.valid)
			}
		})
	}
}
