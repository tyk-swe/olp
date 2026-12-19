package notifications

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/tyk-swe/olp/internal/usage/reports"
)

type signalTestRow []any

func (r signalTestRow) Scan(destinations ...any) error {
	if len(r) != len(destinations) {
		return fmt.Errorf("got %d destinations for %d columns", len(destinations), len(r))
	}
	for i, destination := range destinations {
		target := reflect.ValueOf(destination).Elem()
		if r[i] == nil {
			target.SetZero()
			continue
		}
		value := reflect.ValueOf(r[i])
		if !value.Type().AssignableTo(target.Type()) {
			return fmt.Errorf("column %d type %s cannot scan into %s", i, value.Type(), target.Type())
		}
		target.Set(value)
	}
	return nil
}

func resolved[C any](t *testing.T, resolve func(json.RawMessage) (C, error)) C {
	t.Helper()
	configuration, err := resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return configuration
}

func TestProjectScopedLatencyKeepsRuleProject(t *testing.T) {
	project := "01990000-0000-7000-8000-000000000004"
	rule := signalRule{event: EventRouteLatency, project: &project}
	signal, err := latencySignal(rule, resolved(t, resolveLatency), reports.RouteLatencyObservation{Route: "route", Samples: 20})
	evidence, ok := signal.evidence.(routeLatencyEvidence)
	if err != nil || !ok || evidence.ProjectID != &project {
		t.Fatalf("global route measurement lost its project-scoped rule boundary, error %v", err)
	}
}

func TestSignalMeasurementRejectsInvalidValues(t *testing.T) {
	t.Parallel()
	configuration := resolved(t, resolveLatency)
	for _, value := range []string{"", "-1", "fast", "1e400"} {
		if _, err := configuration.measure(int64(configuration.MinimumSamples), &value); err == nil {
			t.Errorf("measurement %q was accepted", value)
		}
	}
}
