package admin

import (
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func TestSinkValidation(t *testing.T) {
	api := &API{egress: &egress.Policy{}}
	target := "http://logs.invalid/events?tenant=one"
	if err := api.checkTarget(destination.Kind{}, target, destination.Filter{}); err != nil {
		t.Fatal(err)
	}
	streams := []string{"requests", "attempts", "guardrail_decisions", "audit", "runs", "trace_spans"}
	if _, err := sinks.NormalizeSpec(sinks.Spec{Name: "all", Type: "https", Destination: target, Streams: streams}, api.egress); err != nil {
		t.Fatal(err)
	}

	for _, raw := range []string{`{"typo":null}`, `{"typo":1}`} {
		if _, err := destination.ParseSpec("https", "json", json.RawMessage(raw)); err == nil {
			t.Errorf("accepted unknown setting %s", raw)
		}
	}
	if _, err := destination.ParseSpec("https", "cloudevents", json.RawMessage(`{"source":null}`)); err != nil {
		t.Fatalf("known null setting: %v", err)
	}
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"outcome":"<nil>"}`, false}, {`{"outcome":"bogus"}`, false},
		{`{"outcome":"success"}`, true}, {`{"outcome":"failure"}`, true}, {`{"outcome":null}`, true}, {`{}`, true},
	} {
		_, err := (&API{}).filter(t.Context(), nil, json.RawMessage(tc.raw), nil)
		if (err == nil) != tc.valid {
			t.Errorf("filter %s: %v", tc.raw, err)
		}
	}
}
