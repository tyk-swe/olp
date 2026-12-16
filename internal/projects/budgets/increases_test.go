package budgets

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestBudgetTargetFields(t *testing.T) {
	t.Parallel()

	const id = "aaaaaaaa-1111-4111-8111-111111111111"
	const (
		resource = 1 << iota
		route
		digest
		label
		value
	)
	for kind, required := range map[string]int{
		"installation":     0,
		"api_key":          resource,
		"budget_group":     resource,
		"project":          resource,
		"organization":     resource,
		"key_route":        resource | route,
		"key_end_user":     resource | digest,
		"project_end_user": resource | digest,
		"attribution":      resource | label | value,
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			for mask := 0; mask < 32; mask++ {
				target := BudgetTarget{Kind: kind}
				if mask&resource != 0 {
					target.ID = strings.ToUpper(id)
				}
				if mask&route != 0 {
					target.Route = "primary"
				}
				if mask&digest != 0 {
					target.EndUserDigest = strings.Repeat("a", 64)
				}
				if mask&label != 0 {
					target.Label = "team"
				}
				if mask&value != 0 {
					target.Value = "blue"
				}
				original := target
				normalized, err := target.normalized()
				if target != original {
					t.Fatalf("normalization changed %+v to %+v", original, target)
				}
				want := original
				want.ID = strings.ToLower(original.ID)
				if (err == nil) != (mask == required) || err == nil && normalized != want {
					t.Errorf("normalizing %+v returned %+v, %v", target, normalized, err)
				}
			}
		})
	}
	for _, bad := range []BudgetTarget{
		{Kind: "unknown", ID: id},
		{Kind: "api_key", ID: "bad"},
		{Kind: "key_route", ID: id, Route: "a b"},
		{Kind: "key_end_user", ID: id, EndUserDigest: "abc"},
		{Kind: "attribution", ID: id, Label: "bad key", Value: "blue"},
	} {
		if _, err := bad.normalized(); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestIncreaseTermsAndCaps(t *testing.T) {
	t.Parallel()

	p := &authority.BudgetPolicy{DailyCostLimit: new("1"), WeeklyCostLimit: new("5"), MonthlyCostLimit: new("20")}
	for window, cap := range map[string]string{"day": "1", "week": "5", "month": "20"} {
		if err := validateIncreaseTerms(window, "0.000000000001", strings.Repeat("界", 256)); err != nil {
			t.Fatal(err)
		}
		if got := capForWindow(p, window); got == nil || *got != cap || capForWindow(nil, window) != nil {
			t.Errorf("wrong cap for %s", window)
		}
	}
	for _, tc := range [][3]string{
		{"year", "1", "ok"},
		{"day", "0", "ok"},
		{"day", "-1", "ok"},
		{"day", "0.0000000000001", "ok"},
		{"day", "1000000000000", "ok"},
		{"day", "1", ""},
		{"day", "1", "a\nb"},
		{"day", "1", "a\x00b"},
		{"day", "1", strings.Repeat("界", 257)},
	} {
		if validateIncreaseTerms(tc[0], tc[1], tc[2]) == nil {
			t.Errorf("accepted %q", tc)
		}
	}
}

func TestIncreaseReviewScope(t *testing.T) {
	t.Parallel()

	p := authz.Principal{
		Kind:          "user",
		User:          authz.User{ID: "me", Role: authz.RoleOperator},
		Projects:      map[string]string{"p": "manager", "read": "viewer"},
		Organizations: map[string]string{"org": "manager"},
	}
	req := increaseRequest{projectID: "p", requestedBy: "me"}
	var refusal *problem.Problem
	if err := authorizeIncreaseRequestReviewer(p, req, true); !errors.As(err, &refusal) || refusal.Status != 403 ||
		refusal.Code != "budget_increase_request_self_approval" {
		t.Errorf("self approval: %v", err)
	}
	if err := authorizeIncreaseRequestReviewer(p, req, false); err != nil {
		t.Fatal(err)
	}
	other := increaseRequest{projectID: "p", requestedBy: "other"}
	if err := authorizeIncreaseRequestReviewer(p, other, true); err != nil {
		t.Fatal(err)
	}
	viewer := p
	viewer.Role = authz.RoleViewer
	if authorizeIncreaseRequestReviewer(viewer, other, false) == nil ||
		authorizeIncreaseRequestReviewer(p, increaseRequest{projectID: "read"}, false) == nil {
		t.Fatal("decline bypassed key or project permissions")
	}
	if budgetIncreaseScope(p, BudgetTarget{Kind: "organization", ID: "org"}, nil, authz.Change) != nil ||
		budgetIncreaseScope(p, BudgetTarget{Kind: "organization", ID: "other"}, new("p"), authz.Change) == nil {
		t.Error("organization inherited project rights")
	}
	if budgetIncreaseScope(p, BudgetTarget{Kind: "api_key"}, new("read"), authz.View) != nil ||
		budgetIncreaseScope(p, BudgetTarget{Kind: "api_key"}, new("read"), authz.Change) == nil {
		t.Error("project access level ignored")
	}
}

func TestBudgetGroupPatch(t *testing.T) {
	t.Parallel()

	state := budgetGroupState{fields: []byte(`{"name":"old","requests_per_minute":10,"max_concurrency":2}`)}
	got, err := state.patched(map[string]json.RawMessage{"name": []byte(`" new "`), "max_concurrency": []byte("null")})
	if err != nil || got.Name != "new" || got.CostBasis != "cost" || got.MaxConcurrency != nil ||
		got.RequestsPerMinute == nil || *got.RequestsPerMinute != 10 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, patch := range []string{`{"name":null}`, `{"max_concurrency":0}`, `{"requests_per_minute":"bad"}`, `{"cost_basis":"bad"}`, `{"requests_per_minute":null,"max_concurrency":null}`} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(patch), &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := state.patched(fields); err == nil {
			t.Errorf("accepted %s", patch)
		}
	}
}
