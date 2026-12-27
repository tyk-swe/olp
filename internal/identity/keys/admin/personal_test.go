package admin

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func strPtr(v string) *string { return &v }
func intPtr(v int) *int       { return &v }

func TestEnforcePersonalGuardrailsAppliesDefaultsAndCaps(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	expiry := now.Add(7 * 24 * time.Hour)
	tmpl := "dev-limits"
	groupID := "00000000-0000-4000-8000-000000000042"
	projectID := "00000000-0000-4000-8000-000000000010"

	policy := &authority.SelfServiceKeysPolicy{
		Enabled:               true,
		DailyCostLimit:        strPtr("20"),
		DefaultDailyCostLimit: strPtr("5"),
		MonthlyCostLimit:      strPtr("100"),
		AllowedRoutes:         []string{"chat-fast", "chat-pro"},
		AllowedRouteGroups:    []string{"dev-group"},
		AllowAllRoutes:        false,
		DefaultLimitTemplate:  &tmpl,
		DefaultBudgetGroupID:  &groupID,
		MaxExpiryDays:         intPtr(30),
		MaxActiveKeysPerUser:  intPtr(3),
	}

	input := keyInput{
		Name:      "local-dev",
		ProjectID: &projectID,
		KeyPolicy: authority.KeyPolicy{
			Scopes:    []string{"inference"},
			ExpiresAt: &expiry,
		},
	}

	got, err := enforcePersonalGuardrails(input, policy, now, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.DailyCostLimit == nil || *got.DailyCostLimit != "5" {
		t.Fatalf("DailyCostLimit = %v, want 5 (default)", got.DailyCostLimit)
	}
	if got.MonthlyCostLimit == nil || *got.MonthlyCostLimit != "100" {
		t.Fatalf("MonthlyCostLimit = %v, want 100 (project cap)", got.MonthlyCostLimit)
	}
	if len(got.AllowedRoutes) != 2 || got.AllowedRoutes[0] != "chat-fast" {
		t.Fatalf("AllowedRoutes = %v, want project default allowlist", got.AllowedRoutes)
	}
	if got.LimitTemplate == nil || *got.LimitTemplate != tmpl {
		t.Fatalf("LimitTemplate = %v, want %q", got.LimitTemplate, tmpl)
	}
	if got.BudgetGroupID == nil || *got.BudgetGroupID != groupID {
		t.Fatalf("BudgetGroupID = %v, want %q", got.BudgetGroupID, groupID)
	}
	if got.EnforcementMode != "hard" {
		t.Fatalf("EnforcementMode = %q, want hard", got.EnforcementMode)
	}
}

func TestEnforcePersonalGuardrailsRejectsViolations(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	validExpiry := now.Add(10 * 24 * time.Hour)
	tooFarExpiry := now.Add(45 * 24 * time.Hour)
	projectID := "00000000-0000-4000-8000-000000000010"

	policy := &authority.SelfServiceKeysPolicy{
		Enabled:          true,
		DailyCostLimit:   strPtr("10"),
		MonthlyCostLimit: strPtr("100"),
		AllowedRoutes:    []string{"chat-fast"},
		AllowAllRoutes:   false,
		MaxExpiryDays:    intPtr(30),
	}

	cases := []struct {
		name       string
		policy     *authority.SelfServiceKeysPolicy
		input      keyInput
		applyDefs  bool
		wantStatus int
	}{
		{
			name:       "disabled project returns 403",
			policy:     &authority.SelfServiceKeysPolicy{Enabled: false},
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{AllowedRoutes: []string{"chat-fast"}, ExpiresAt: &validExpiry}},
			applyDefs:  true,
			wantStatus: 403,
		},
		{
			name:       "nil policy returns 403",
			policy:     nil,
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{AllowedRoutes: []string{"chat-fast"}, ExpiresAt: &validExpiry}},
			applyDefs:  true,
			wantStatus: 403,
		},
		{
			name:       "exceeds daily cost cap returns 422",
			policy:     policy,
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{AllowedRoutes: []string{"chat-fast"}, DailyCostLimit: strPtr("25"), ExpiresAt: &validExpiry}},
			applyDefs:  true,
			wantStatus: 422,
		},
		{
			name:       "clearing capped cost limit on update returns 422",
			policy:     policy,
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{Scopes: []string{"inference"}, AllowedRoutes: []string{"chat-fast"}, DailyCostLimit: nil, MonthlyCostLimit: strPtr("50"), ExpiresAt: &validExpiry}},
			applyDefs:  false,
			wantStatus: 422,
		},
		{
			name:       "disallowed route returns 422",
			policy:     policy,
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{AllowedRoutes: []string{"gpt-expensive"}, ExpiresAt: &validExpiry}},
			applyDefs:  true,
			wantStatus: 422,
		},
		{
			name:       "allow_all_routes when forbidden returns 422",
			policy:     policy,
			input:      keyInput{Name: "k", ProjectID: &projectID, AllowAllRoutes: true, KeyPolicy: authority.KeyPolicy{ExpiresAt: &validExpiry}},
			applyDefs:  true,
			wantStatus: 422,
		},
		{
			name:       "omitting required expiry returns 422",
			policy:     policy,
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{AllowedRoutes: []string{"chat-fast"}}},
			applyDefs:  true,
			wantStatus: 422,
		},
		{
			name:       "expiry exceeding max_expiry_days returns 422",
			policy:     policy,
			input:      keyInput{Name: "k", ProjectID: &projectID, KeyPolicy: authority.KeyPolicy{AllowedRoutes: []string{"chat-fast"}, ExpiresAt: &tooFarExpiry}},
			applyDefs:  true,
			wantStatus: 422,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := enforcePersonalGuardrails(tc.input, tc.policy, now, tc.applyDefs)
			if err == nil {
				t.Fatalf("expected error with status %d, got nil", tc.wantStatus)
			}
			var p *problem.Problem
			if !errors.As(err, &p) {
				t.Fatalf("expected problem.Problem, got %T (%v)", err, err)
			}
			if p.Status != tc.wantStatus {
				t.Fatalf("status = %d, want %d (detail=%q)", p.Status, tc.wantStatus, p.Detail)
			}
		})
	}
}

func TestDecodePersonalKeyPatchRejectsRestrictedFields(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest("PATCH", "/api/v1/personal-api-keys/id", strings.NewReader(`{"scopes":["inference"],"enforcement_mode":"soft"}`))
	req.Header.Set("Content-Type", "application/json")
	if _, err := decodePersonalKeyPatch(req); err == nil {
		t.Fatal("expected restricted patch fields to be rejected")
	}

	okReq := httptest.NewRequest("PATCH", "/api/v1/personal-api-keys/id", strings.NewReader(`{"name":"renamed","daily_cost_limit":"3.50"}`))
	okReq.Header.Set("Content-Type", "application/json")
	patch, err := decodePersonalKeyPatch(okReq)
	if err != nil {
		t.Fatalf("unexpected error for valid personal patch: %v", err)
	}
	if len(patch) != 2 {
		t.Fatalf("patch length = %d, want 2", len(patch))
	}
}

func TestDecodePersonalRotationRejectsBudgetChanges(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"daily_cost_limit":"9999"}`))
	req.Header.Set("Content-Type", "application/json")
	if _, err := decodePersonalRotation(req); err == nil {
		t.Fatal("expected budget override during personal rotation to be rejected")
	}

	okReq := httptest.NewRequest("POST", "/", strings.NewReader(`{"overlap_seconds":300}`))
	okReq.Header.Set("Content-Type", "application/json")
	overlap, err := decodePersonalRotation(okReq)
	if err != nil || overlap != 300 {
		t.Fatalf("overlap = %d, err = %v; want 300, nil", overlap, err)
	}
}

func TestDecodePersonalKeyPatchNullAndDisallowedFields(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		body       string
		wantField  string
		wantDetail string
	}{
		{
			name:       "null policy object",
			body:       `null`,
			wantField:  "policy",
			wantDetail: "Send a policy object.",
		},
		{
			name:       "disallowed field",
			body:       `{"scopes":["inference"]}`,
			wantField:  "scopes",
			wantDetail: "This field cannot be edited on a personal key.",
		},
		{
			name:       "null name",
			body:       `{"name":null}`,
			wantField:  "name",
			wantDetail: "This field cannot be null.",
		},
		{
			name:       "null allowed_routes",
			body:       `{"allowed_routes":null}`,
			wantField:  "allowed_routes",
			wantDetail: "This field cannot be null.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("PATCH", "/api/v1/personal-api-keys/id", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			_, err := decodePersonalKeyPatch(req)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.body)
			}
			p, ok := errors.AsType[*problem.Problem](err)
			if !ok {
				t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
			}
			if p.Field != tc.wantField || p.Detail != tc.wantDetail {
				t.Fatalf("problem = (%q, %q), want (%q, %q)", p.Field, p.Detail, tc.wantField, tc.wantDetail)
			}
		})
	}

	// Clearing nullable cost limit with null is accepted.
	clearReq := httptest.NewRequest("PATCH", "/api/v1/personal-api-keys/id", strings.NewReader(`{"daily_cost_limit":null}`))
	clearReq.Header.Set("Content-Type", "application/json")
	if _, err := decodePersonalKeyPatch(clearReq); err != nil {
		t.Fatalf("decodePersonalKeyPatch rejected null daily_cost_limit: %v", err)
	}
}

func TestDecodePersonalRotationOverlapBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("empty body defaults to zero overlap", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/personal-api-keys/id/rotate", nil)
		overlap, err := decodePersonalRotation(req)
		if err != nil || overlap != 0 {
			t.Fatalf("decodePersonalRotation(empty) = (%d, %v), want (0, nil)", overlap, err)
		}
	})

	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{name: "min boundary 0", body: `{"overlap_seconds":0}`, want: 0},
		{name: "max boundary 86400", body: `{"overlap_seconds":86400}`, want: 86400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/personal-api-keys/id/rotate", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			overlap, err := decodePersonalRotation(req)
			if err != nil || overlap != tc.want {
				t.Fatalf("decodePersonalRotation(%s) = (%d, %v), want (%d, nil)", tc.body, overlap, err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name       string
		body       string
		wantField  string
		wantDetail string
	}{
		{
			name:       "negative overlap",
			body:       `{"overlap_seconds":-1}`,
			wantField:  "overlap_seconds",
			wantDetail: "Use 0–86400 seconds of overlap.",
		},
		{
			name:       "overlap above max",
			body:       `{"overlap_seconds":86401}`,
			wantField:  "overlap_seconds",
			wantDetail: "Use 0–86400 seconds of overlap.",
		},
		{
			name:       "null overlap",
			body:       `{"overlap_seconds":null}`,
			wantField:  "overlap_seconds",
			wantDetail: "Use 0–86400 seconds of overlap.",
		},
		{
			name:       "disallowed field",
			body:       `{"daily_cost_limit":"5"}`,
			wantField:  "daily_cost_limit",
			wantDetail: "Only overlap_seconds may accompany personal key rotation.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/personal-api-keys/id/rotate", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			_, err := decodePersonalRotation(req)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.body)
			}
			p, ok := errors.AsType[*problem.Problem](err)
			if !ok {
				t.Fatalf("expected *problem.Problem, got %T (%v)", err, err)
			}
			if p.Field != tc.wantField || p.Detail != tc.wantDetail {
				t.Fatalf("problem = (%q, %q), want (%q, %q)", p.Field, p.Detail, tc.wantField, tc.wantDetail)
			}
		})
	}
}
