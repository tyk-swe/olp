package admin

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

func TestRequestFiltersParseFeedbackParams(t *testing.T) {
	api := &API{}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/requests?has_feedback=true&feedback_min=-2.5&feedback_max=8", nil)
	filters, err := api.requestFilters(req, authz.Principal{AllProjects: true})
	if err != nil {
		t.Fatalf("requestFilters: %v", err)
	}
	if filters.HasFeedback == nil || !*filters.HasFeedback {
		t.Fatalf("has_feedback = %v, want true", filters.HasFeedback)
	}
	if filters.FeedbackMin == nil || *filters.FeedbackMin != -2.5 {
		t.Fatalf("feedback_min = %v, want -2.5", filters.FeedbackMin)
	}
	if filters.FeedbackMax == nil || *filters.FeedbackMax != 8 {
		t.Fatalf("feedback_max = %v, want 8", filters.FeedbackMax)
	}

	for _, bad := range []string{
		"has_feedback=maybe",
		"feedback_min=-11",
		"feedback_max=11",
		"feedback_min=5&feedback_max=2",
		"has_feedback=false&feedback_min=1",
	} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/requests?"+bad, nil)
		_, err := api.requestFilters(r, authz.Principal{AllProjects: true})
		if p := usageProblem(t, err); p.Status != 400 || p.Code != "invalid_filter" {
			t.Fatalf("query %q gave %d %s, want 400 invalid_filter", bad, p.Status, p.Code)
		}
	}
}

func TestFeedbackFieldsValidateAndDecode(t *testing.T) {
	val := 7.5
	weight := 0.8
	source := "  eval-suite  "
	valid, err := (feedbackFields{
		Value:    &val,
		Weight:   &weight,
		Source:   &source,
		Metadata: json.RawMessage(`{ "run": 1 }`),
	}).validate()
	if err != nil {
		t.Fatalf("validate valid feedback: %v", err)
	}
	if valid.Value != 7.5 || valid.Weight != 0.8 || valid.Source != "eval-suite" || string(valid.Metadata) != `{"run":1}` {
		t.Fatalf("validated = %+v", valid)
	}

	// Embedded feedbackFields in createFeedbackBody decodes top-level JSON fields.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/feedback",
		strings.NewReader(`{"request_id":"123e4567-e89b-12d3-a456-426614174000","value":1,"source":"api"}`))
	var body createFeedbackBody
	if err := httpkit.Decode(req, &body); err != nil {
		t.Fatalf("decode createFeedbackBody: %v", err)
	}
	if body.RequestID == nil || *body.RequestID != "123e4567-e89b-12d3-a456-426614174000" {
		t.Fatalf("request_id = %v", body.RequestID)
	}
	decoded, err := body.validate()
	if err != nil {
		t.Fatalf("validate decoded body: %v", err)
	}
	if decoded.Value != 1 || decoded.Weight != reports.FeedbackDefaultWeight || decoded.Source != "api" || string(decoded.Metadata) != `{}` {
		t.Fatalf("decoded validated = %+v", decoded)
	}

	// Missing value returns 400 invalid_feedback.
	_, err = (feedbackFields{}).validate()
	if p := usageProblem(t, err); p.Status != http.StatusBadRequest || p.Code != "invalid_feedback" {
		t.Fatalf("missing value gave %d %s, want 400 invalid_feedback", p.Status, p.Code)
	}

	// Out-of-range value returns 422 invalid_feedback.
	outOfRange := 11.0
	_, err = (feedbackFields{Value: &outOfRange}).validate()
	if p := usageProblem(t, err); p.Status != http.StatusUnprocessableEntity || p.Code != "invalid_feedback" {
		t.Fatalf("out-of-range value gave %d %s, want 422 invalid_feedback", p.Status, p.Code)
	}
}

func TestMapRequestNotFound(t *testing.T) {
	if err := mapRequestNotFound(nil, "The request does not exist."); err != nil {
		t.Fatalf("nil error mapped to %v, want nil", err)
	}

	for _, err := range []error{pgx.ErrNoRows, fmt.Errorf("lookup failed: %w", pgx.ErrNoRows)} {
		mapped := mapRequestNotFound(err, "The request does not exist.")
		p := usageProblem(t, mapped)
		if p.Status != http.StatusNotFound || p.Code != "not_found" || p.Detail != "The request does not exist." {
			t.Fatalf("mapped %v -> %d %s %q", err, p.Status, p.Code, p.Detail)
		}
	}

	other := errors.New("connection reset")
	if got := mapRequestNotFound(other, "The request does not exist."); !errors.Is(got, other) {
		t.Fatalf("non-no-rows error = %v, want %v", got, other)
	}
}
