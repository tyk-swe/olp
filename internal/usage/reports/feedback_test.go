package reports

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func feedbackProblem(t *testing.T, err error) *problem.Problem {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("error = %v, want *problem.Problem", err)
	}
	return p
}

func TestUpdateFeedbackInputValidate(t *testing.T) {
	existing := FeedbackEntry{
		ID:       "123e4567-e89b-12d3-a456-426614174000",
		Value:    -1,
		Weight:   0.75,
		Source:   "console",
		Metadata: json.RawMessage(`{"text":"initial","category":"accuracy"}`),
	}

	// Partial update of value only preserves weight, source, and metadata.
	got, err := (UpdateFeedbackInput{Value: new(4.5)}).Validate(existing)
	if err != nil {
		t.Fatalf("partial value update: %v", err)
	}
	if got.Value != 4.5 || got.Weight != 0.75 || got.Source != "console" || string(got.Metadata) != `{"text":"initial","category":"accuracy"}` {
		t.Fatalf("partial value update = %+v", got)
	}

	// Updating metadata compacts JSON and preserves other fields.
	got, err = (UpdateFeedbackInput{Metadata: json.RawMessage(`{ "text": "fixed", "tag": "eval" }`)}).Validate(existing)
	if err != nil {
		t.Fatalf("metadata update: %v", err)
	}
	if got.Value != -1 || got.Weight != 0.75 || got.Source != "console" || string(got.Metadata) != `{"text":"fixed","tag":"eval"}` {
		t.Fatalf("metadata update = %+v", got)
	}

	// Explicit null metadata clears to empty object.
	got, err = (UpdateFeedbackInput{Metadata: json.RawMessage(`null`)}).Validate(existing)
	if err != nil {
		t.Fatalf("null metadata update: %v", err)
	}
	if string(got.Metadata) != `{}` {
		t.Fatalf("null metadata = %s, want {}", got.Metadata)
	}

	// Updating all fields trims source.
	source := "  eval-pipeline  "
	got, err = (UpdateFeedbackInput{
		Value:    new(10.0),
		Weight:   new(0.0),
		Source:   &source,
		Metadata: json.RawMessage(`{}`),
	}).Validate(existing)
	if err != nil {
		t.Fatalf("full update: %v", err)
	}
	if got.Value != 10.0 || got.Weight != 0.0 || got.Source != "eval-pipeline" || string(got.Metadata) != `{}` {
		t.Fatalf("full update = %+v", got)
	}

	// Empty update returns 400 invalid_feedback.
	_, err = (UpdateFeedbackInput{}).Validate(existing)
	if p := feedbackProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_feedback" {
		t.Fatalf("empty update = %d %s, want 400 invalid_feedback", p.Status, p.Code)
	}

	// NaN/Inf value returns 400 invalid_feedback.
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		_, err = (UpdateFeedbackInput{Value: &bad}).Validate(existing)
		if p := feedbackProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_feedback" {
			t.Fatalf("non-finite value %v = %d %s, want 400 invalid_feedback", bad, p.Status, p.Code)
		}
	}

	// Out-of-bounds value, weight, invalid source, and invalid/oversized metadata return 422 invalid_feedback.
	emptySource := "   "
	controlSource := "api\nbad"
	longSource := strings.Repeat("a", FeedbackMaxSourceLength+1)
	oversizedMeta := json.RawMessage(`{"text":"` + strings.Repeat("x", FeedbackMaxMetadataBytes) + `"}`)

	invalidCases := []struct {
		name string
		in   UpdateFeedbackInput
	}{
		{name: "value below min", in: UpdateFeedbackInput{Value: new(-10.1)}},
		{name: "value above max", in: UpdateFeedbackInput{Value: new(10.1)}},
		{name: "weight below min", in: UpdateFeedbackInput{Weight: new(-0.1)}},
		{name: "weight above max", in: UpdateFeedbackInput{Weight: new(1.1)}},
		{name: "weight NaN", in: UpdateFeedbackInput{Weight: new(math.NaN())}},
		{name: "empty source", in: UpdateFeedbackInput{Source: &emptySource}},
		{name: "control char source", in: UpdateFeedbackInput{Source: &controlSource}},
		{name: "source too long", in: UpdateFeedbackInput{Source: &longSource}},
		{name: "array metadata", in: UpdateFeedbackInput{Metadata: json.RawMessage(`[1,2,3]`)}},
		{name: "scalar metadata", in: UpdateFeedbackInput{Metadata: json.RawMessage(`"hello"`)}},
		{name: "oversized metadata", in: UpdateFeedbackInput{Metadata: oversizedMeta}},
	}
	for _, tc := range invalidCases {
		_, err = tc.in.Validate(existing)
		if p := feedbackProblem(t, err); p.Status != http.StatusUnprocessableEntity || p.Code != "invalid_feedback" {
			t.Fatalf("%s = %d %s, want 422 invalid_feedback", tc.name, p.Status, p.Code)
		}
	}
}
