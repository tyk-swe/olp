package admin

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestDecodeResetSpend(t *testing.T) {
	t.Parallel()

	t.Run("empty body resets total key spend", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys/1/reset-spend", nil)
		model, err := decodeResetSpend(req)
		if err != nil || model != "" {
			t.Fatalf("got (%q, %v), want (\"\", nil)", model, err)
		}
	})

	t.Run("empty json object resets total key spend", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys/1/reset-spend", strings.NewReader(`{}`))
		model, err := decodeResetSpend(req)
		if err != nil || model != "" {
			t.Fatalf("got (%q, %v), want (\"\", nil)", model, err)
		}
	})

	t.Run("valid model resets specific model", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys/1/reset-spend", strings.NewReader(`{"model":" gpt-4o "}`))
		model, err := decodeResetSpend(req)
		if err != nil || model != "gpt-4o" {
			t.Fatalf("got (%q, %v), want (\"gpt-4o\", nil)", model, err)
		}
	})

	t.Run("invalid model identifier rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/api-keys/1/reset-spend", strings.NewReader(`{"model":"bad model"}`))
		if _, err := decodeResetSpend(req); err == nil {
			t.Fatalf("expected error for invalid model identifier")
		}
	})
}

func TestNormalizeModelLimitsAndCustomBudget(t *testing.T) {
	t.Parallel()

	t.Run("rejects budget_duration without total_cost_limit", func(t *testing.T) {
		dur := "10d"
		req := keyInput{
			Name:           "test-key",
			AllowAllRoutes: true,
			KeyPolicy: authority.KeyPolicy{
				BudgetDuration: &dur,
			},
		}
		if _, err := validateAndNormalizeKey(req, false); err == nil {
			t.Fatalf("expected error when budget_duration is set without total_cost_limit")
		}
	})

	t.Run("accepts total_cost_limit with budget_duration and model_limits", func(t *testing.T) {
		total := "50.00"
		dur := "30d"
		rpm := int64(20)
		req := keyInput{
			Name:           "test-key",
			AllowAllRoutes: true,
			KeyPolicy: authority.KeyPolicy{
				Scopes:         []string{"inference"},
				AllowedRoutes:  []string{},
				TotalCostLimit: &total,
				BudgetDuration: &dur,
				ModelLimits: authority.ModelLimits{
					"gpt-4o": {RequestsPerMinute: &rpm},
				},
			},
		}
		n, err := validateAndNormalizeKey(req, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if n.TotalCostLimit == nil || n.BudgetDuration == nil || *n.BudgetDuration != "30d" {
			t.Fatalf("unexpected normalized budget fields: total=%v dur=%v", n.TotalCostLimit, n.BudgetDuration)
		}
		if len(n.ModelLimits) != 1 || n.ModelLimits["gpt-4o"].RequestsPerMinute == nil || *n.ModelLimits["gpt-4o"].RequestsPerMinute != 20 {
			t.Fatalf("unexpected normalized modelLimits: %+v", n.ModelLimits)
		}
	})

	t.Run("rejects more than 100 model_limits entries", func(t *testing.T) {
		rpm := int64(5)
		ml := make(authority.ModelLimits, 101)
		for i := range 101 {
			ml[fmt.Sprintf("model-%03d", i)] = authority.AdmissionLimits{RequestsPerMinute: &rpm}
		}
		req := keyInput{
			Name:           "test-key",
			AllowAllRoutes: true,
			KeyPolicy: authority.KeyPolicy{
				ModelLimits: ml,
			},
		}
		if _, err := validateAndNormalizeKey(req, false); err == nil {
			t.Fatalf("expected error when model_limits exceeds 100 entries")
		}
	})
}

func TestResetSpendRejectsAmbiguousScope(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"model":" "}`, `{"models":"one"}`, `{"model":"one","model":null}`, `null`} {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		if _, err := decodeResetSpend(req); err == nil {
			t.Errorf("accepted ambiguous reset %s", body)
		}
	}
}
