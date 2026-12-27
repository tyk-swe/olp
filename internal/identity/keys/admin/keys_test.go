package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
)

func TestKeyValidationNormalizesCostLimits(t *testing.T) {
	keyAmount, routeAmount, userAmount := " 1.25 ", " 2.50 ", " 3.75 "
	source := "header"
	input := keyInput{Name: "key", KeyPolicy: authority.KeyPolicy{
		Scopes: []string{"inference"}, AllowedRoutes: []string{}, DailyCostLimit: &keyAmount,
		RouteLimits:   authority.RouteLimits{"route": {MonthlyCostLimit: &routeAmount}},
		EndUserSource: &source,
		EndUserPolicy: &authority.EndUserPolicy{Defaults: authority.AdmissionLimits{WeeklyCostLimit: &userAmount}},
	}}
	normalized, err := validateAndNormalizeKey(input, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, got, want string
	}{
		{"key", *normalized.DailyCostLimit, "1.25"},
		{"route", *normalized.RouteLimits["route"].MonthlyCostLimit, "2.50"},
		{"end user", *normalized.EndUserPolicy.Defaults.WeeklyCostLimit, "3.75"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s cost limit = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

func TestKeyRejectsInvalidEndUserLimits(t *testing.T) {
	invalid := "invalid"
	source := "header"
	digest := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name   string
		policy authority.EndUserPolicy
	}{
		{name: "defaults", policy: authority.EndUserPolicy{Defaults: authority.AdmissionLimits{DailyCostLimit: &invalid}}},
		{name: "override digest", policy: authority.EndUserPolicy{Overrides: map[string]authority.AdmissionLimits{"invalid": {}}}},
		{name: "override limit", policy: authority.EndUserPolicy{Overrides: map[string]authority.AdmissionLimits{digest: {WeeklyCostLimit: &invalid}}}},
		{name: "blocked digest", policy: authority.EndUserPolicy{Blocked: []string{"invalid"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := keyInput{Name: "key", KeyPolicy: authority.KeyPolicy{
				Scopes: []string{"inference"}, AllowedRoutes: []string{},
				EndUserSource: &source, EndUserPolicy: &tc.policy,
			}}
			if _, err := validateAndNormalizeKey(input, false); err == nil {
				t.Fatal("invalid end-user policy was accepted")
			}
		})
	}
}

func TestRotationChangesBudgetBasis(t *testing.T) {
	request := httptest.NewRequest("POST", "/", strings.NewReader(`{"cost_basis":"charge"}`))
	request.Header.Set("Content-Type", "application/json")
	input, _, err := decodeRotation(request)
	if err != nil {
		t.Fatal(err)
	}
	key := storedKey{name: "budgeted key", policy: []byte(`{"scopes":["inference"],"allowed_routes":[],"daily_cost_limit":"5"}`)}
	raw, err := key.rebudgeted(input)
	if err != nil {
		t.Fatal(err)
	}
	var saved authority.KeyPolicy
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.CostBasis != "charge" || saved.DailyCostLimit == nil || *saved.DailyCostLimit != "5" {
		t.Fatalf("rotated key budget = %s", raw)
	}
}

func TestRouteGrantChangesRequireExplicitAll(t *testing.T) {
	t.Parallel()
	key := storedKey{document: []byte(`{"name":"restricted","scopes":["inference"],"allowed_routes":["chat"]}`)}
	patch := map[string]json.RawMessage{"allowed_routes": json.RawMessage("[]")}
	if _, _, err := key.patched(patch); err == nil {
		t.Fatal("clearing the final route granted unrestricted access")
	}
	patch["allow_all_routes"] = json.RawMessage("true")
	if _, _, err := key.patched(patch); err != nil {
		t.Fatal(err)
	}
	delete(patch, "allowed_routes")
	if _, _, err := key.patched(patch); err == nil {
		t.Fatal("accepted unrestricted access alongside named routes")
	}
	key.document = []byte(`{"name":"legacy","scopes":["inference"],"allowed_routes":[]}`)
	if _, _, err := key.patched(map[string]json.RawMessage{"name": json.RawMessage(`"renamed"`)}); err != nil {
		t.Fatal(err)
	}
}

func TestKeyValidationAcceptsAndRejectsWildcardRoutes(t *testing.T) {
	t.Parallel()

	valid := keyInput{Name: "wildcard-key", KeyPolicy: authority.KeyPolicy{
		Scopes:        []string{"inference"},
		AllowedRoutes: []string{"anthropic/*", "team/bedrock/*"},
	}}
	got, err := validateAndNormalizeKey(valid, false)
	if err != nil {
		t.Fatalf("valid wildcard allowed_routes rejected: %v", err)
	}
	if len(got.AllowedRoutes) != 2 || got.AllowedRoutes[0] != "anthropic/*" || got.AllowedRoutes[1] != "team/bedrock/*" {
		t.Fatalf("normalized AllowedRoutes = %v", got.AllowedRoutes)
	}

	for _, bad := range []string{"*", "/*", "anthropic/*/*", "anthropic/*/chat", "anthropic/claude*", "../anthropic/*"} {
		in := keyInput{Name: "bad-wildcard", KeyPolicy: authority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{bad},
		}}
		if _, err := validateAndNormalizeKey(in, false); err == nil {
			t.Errorf("invalid wildcard route %q was accepted in allowed_routes", bad)
		}
	}
}

func TestKeyValidationAndPatchBudgetFallbacks(t *testing.T) {
	t.Parallel()

	valid := keyInput{Name: "budget-fallback-key", KeyPolicy: authority.KeyPolicy{
		Scopes:          []string{"inference"},
		AllowedRoutes:   []string{},
		BudgetFallbacks: authority.BudgetFallbacks{"gpt-4o": {"gpt-4o-mini", "openai/gpt-4o-nano"}},
	}}
	got, err := validateAndNormalizeKey(valid, false)
	if err != nil {
		t.Fatalf("valid budget_fallbacks rejected: %v", err)
	}
	if len(got.BudgetFallbacks["gpt-4o"]) != 2 || got.BudgetFallbacks["gpt-4o"][0] != "gpt-4o-mini" {
		t.Fatalf("normalized BudgetFallbacks = %+v", got.BudgetFallbacks)
	}

	req := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"budget_fallbacks":{"gpt-4o":["gpt-4o-mini"]}}`))
	req.Header.Set("Content-Type", "application/json")
	patch, err := decodeKeyPatch(req)
	if err != nil {
		t.Fatalf("decodeKeyPatch rejected budget_fallbacks: %v", err)
	}
	key := storedKey{document: []byte(`{"name":"key","scopes":["inference"],"allowed_routes":[]}`)}
	patched, _, err := key.patched(patch)
	if err != nil {
		t.Fatalf("patched rejected budget_fallbacks: %v", err)
	}
	if len(patched.BudgetFallbacks["gpt-4o"]) != 1 || patched.BudgetFallbacks["gpt-4o"][0] != "gpt-4o-mini" {
		t.Fatalf("patched BudgetFallbacks = %+v", patched.BudgetFallbacks)
	}

	// Clearing with null is accepted.
	clearReq := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"budget_fallbacks":null}`))
	clearReq.Header.Set("Content-Type", "application/json")
	clearPatch, err := decodeKeyPatch(clearReq)
	if err != nil {
		t.Fatalf("decodeKeyPatch rejected null budget_fallbacks: %v", err)
	}
	cleared, _, err := key.patched(clearPatch)
	if err != nil || len(cleared.BudgetFallbacks) != 0 {
		t.Fatalf("clearing budget_fallbacks = (%+v, %v)", cleared.BudgetFallbacks, err)
	}
}

type fakeRouteQueryer struct {
	mismatched bool
	routes     []string
}

type fakeBoolRow struct{ val bool }

func (r fakeBoolRow) Scan(dest ...any) error {
	*(dest[0].(*bool)) = r.val
	return nil
}

type fakeSlugRows struct {
	pgx.Rows
	slugs []string
	idx   int
}

func (r *fakeSlugRows) Close()     {}
func (r *fakeSlugRows) Err() error { return nil }
func (r *fakeSlugRows) Next() bool {
	if r.idx >= len(r.slugs) {
		return false
	}
	r.idx++
	return true
}
func (r *fakeSlugRows) Scan(dest ...any) error {
	*(dest[0].(*string)) = r.slugs[r.idx-1]
	return nil
}

func (f fakeRouteQueryer) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return fakeBoolRow{val: f.mismatched}
}

func (f fakeRouteQueryer) Query(_ context.Context, _ string, _ ...any) (pgx.Rows, error) {
	return &fakeSlugRows{slugs: f.routes}, nil
}

func TestCheckBudgetFallbackRoutes(t *testing.T) {
	t.Parallel()
	proj := "0192cf87-d4ab-7f2e-a8b1-c2d3e4f50607"

	// Valid exact and wildcard-bound concrete route slugs pass.
	q := fakeRouteQueryer{routes: []string{"gpt-4o-mini", "openai/*"}}
	if err := checkBudgetFallbackRoutes(t.Context(), q, authority.BudgetFallbacks{
		"gpt-4o": {"gpt-4o-mini", "openai/gpt-4o-nano"},
	}, &proj); err != nil {
		t.Fatalf("valid fallback routes rejected: %v", err)
	}

	// Unknown route fails with validation error on budget_fallbacks.
	if err := checkBudgetFallbackRoutes(t.Context(), q, authority.BudgetFallbacks{
		"gpt-4o": {"does-not-exist"},
	}, &proj); err == nil {
		t.Fatal("unknown fallback route was accepted")
	} else if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Field != "budget_fallbacks" {
		t.Fatalf("unexpected error for unknown route: %v", err)
	}

	// Cross-project route fails with validation error on budget_fallbacks.
	mismatchQ := fakeRouteQueryer{mismatched: true}
	if err := checkBudgetFallbackRoutes(t.Context(), mismatchQ, authority.BudgetFallbacks{
		"gpt-4o": {"other-project-route"},
	}, &proj); err == nil {
		t.Fatal("cross-project fallback route was accepted")
	} else if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Field != "budget_fallbacks" {
		t.Fatalf("unexpected error for cross-project route: %v", err)
	}
}
