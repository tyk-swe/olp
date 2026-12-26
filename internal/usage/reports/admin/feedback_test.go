package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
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
