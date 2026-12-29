package notifications

import (
	"encoding/json"
	"testing"
)

func TestFindingProjectID(t *testing.T) {
	t.Parallel()
	ruleProj := "11111111-1111-1111-1111-111111111111"
	evProj := "22222222-2222-2222-2222-222222222222"

	if got := findingProjectID(&ruleProj, routeLatencyEvidence{ProjectID: &evProj}); got == nil || *got != ruleProj {
		t.Fatalf("rule project should take precedence, got %v", got)
	}
	if got := findingProjectID(nil, routeLatencyEvidence{ProjectID: &evProj}); got == nil || *got != evProj {
		t.Fatalf("expected route latency evidence project, got %v", got)
	}
	if got := findingProjectID(nil, budgetExhaustedEvidence{ProjectID: &evProj}); got == nil || *got != evProj {
		t.Fatalf("expected budget exhausted evidence project, got %v", got)
	}
	if got := findingProjectID(nil, retirementEvidence{ProjectID: &evProj}); got == nil || *got != evProj {
		t.Fatalf("expected model retirement evidence project, got %v", got)
	}
	if got := findingProjectID(nil, map[string]any{"other": 1}); got != nil {
		t.Fatalf("expected nil project for unrelated evidence, got %v", got)
	}
}

func TestMarshalEvidence(t *testing.T) {
	t.Parallel()
	raw, err := marshalEvidence(nil)
	if err != nil || string(raw) != "{}" {
		t.Fatalf("marshalEvidence(nil) = %q, %v; want {}, nil", raw, err)
	}
	raw, err = marshalEvidence(map[string]any{"value": 42})
	if err != nil || string(raw) != `{"value":42}` {
		t.Fatalf("marshalEvidence(map) = %q, %v", raw, err)
	}
}

func TestDefaultRuleSpecs(t *testing.T) {
	t.Parallel()
	if len(defaultInstallationRules) != 3 {
		t.Fatalf("defaultInstallationRules = %d, want 3", len(defaultInstallationRules))
	}
	seen := make(map[Event]bool, len(defaultInstallationRules))
	for _, spec := range defaultInstallationRules {
		seen[spec.event] = true
		if spec.name == "" {
			t.Fatalf("default installation rule %s has empty name", spec.event)
		}
		eventSpec, ok := LookupRuleEvent(spec.event)
		if !ok {
			t.Fatalf("default installation rule %s not registered", spec.event)
		}
		if _, err := eventSpec.Normalize(json.RawMessage(`{}`)); err != nil {
			t.Fatalf("default installation rule %s invalid config: %v", spec.event, err)
		}
	}
	for _, want := range []Event{EventProviderErrorRate, EventRouteLatency, EventModelRetirement} {
		if !seen[want] {
			t.Fatalf("missing default installation rule for %s", want)
		}
	}
	spikeSpec, ok := LookupRuleEvent(EventSpendSpike)
	if !ok {
		t.Fatal("EventSpendSpike not registered")
	}
	if _, err := spikeSpec.Normalize(json.RawMessage(`{}`)); err != nil {
		t.Fatalf("default project spend spike rule invalid config: %v", err)
	}
}
