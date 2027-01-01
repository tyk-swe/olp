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
	saved, err := key.rebudgetedPolicy(input)
	if err != nil {
		t.Fatal(err)
	}
	if saved.CostBasis != "charge" || saved.DailyCostLimit == nil || *saved.DailyCostLimit != "5" {
		t.Fatalf("rotated key budget = %+v", saved)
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

func TestDecodeKeyPatchNullAndUnknownRejection(t *testing.T) {
	t.Parallel()

	cases := []struct {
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
			name:       "unknown field",
			body:       `{"not_a_field":"x"}`,
			wantField:  "not_a_field",
			wantDetail: "Unknown policy field.",
		},
		{
			name:       "null name",
			body:       `{"name":null}`,
			wantField:  "name",
			wantDetail: "This field cannot be null.",
		},
		{
			name:       "null scopes",
			body:       `{"scopes":null}`,
			wantField:  "scopes",
			wantDetail: "This field cannot be null.",
		},
		{
			name:       "null allowed_routes",
			body:       `{"allowed_routes":null}`,
			wantField:  "allowed_routes",
			wantDetail: "This field cannot be null.",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("PATCH", "/api/v1/api-keys/id", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			_, err := decodeKeyPatch(req)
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

func TestDecodeRotationOverlapBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("empty body defaults to zero overlap", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/api/v1/api-keys/id/rotate", nil)
		input, overlap, err := decodeRotation(req)
		if err != nil || input != nil || overlap != 0 {
			t.Fatalf("decodeRotation(empty) = (%v, %d, %v), want (nil, 0, nil)", input, overlap, err)
		}
	})

	for _, want := range []int{0, 86400} {
		t.Run("valid boundary", func(t *testing.T) {
			body, _ := json.Marshal(map[string]int{"overlap_seconds": want})
			req := httptest.NewRequest("POST", "/api/v1/api-keys/id/rotate", strings.NewReader(string(body)))
			req.Header.Set("Content-Type", "application/json")
			_, overlap, err := decodeRotation(req)
			if err != nil || overlap != want {
				t.Fatalf("decodeRotation(%s) = (%d, %v), want (%d, nil)", body, overlap, err, want)
			}
		})
	}

	invalidCases := []struct {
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
			name:       "non-integer overlap",
			body:       `{"overlap_seconds":"300"}`,
			wantField:  "overlap_seconds",
			wantDetail: "Use 0–86400 seconds of overlap.",
		},
		{
			name:       "disallowed field",
			body:       `{"name":"renamed"}`,
			wantField:  "name",
			wantDetail: "Only cost budgets and overlap_seconds may accompany rotation.",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/v1/api-keys/id/rotate", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			_, _, err := decodeRotation(req)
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

func TestKeyValidationAutoRotate(t *testing.T) {
	t.Parallel()
	days30 := 30
	overlap60 := 60
	overlap86400 := 86400
	overlap59 := 59
	overlap86401 := 86401

	// Existing rotation_interval_days defaults auto_rotate to false.
	got, err := validateAndNormalizeKey(keyInput{Name: "manual-key", KeyPolicy: authority.KeyPolicy{
		Scopes: []string{"inference"}, AllowedRoutes: []string{}, RotationIntervalDays: &days30,
	}}, false)
	if err != nil {
		t.Fatalf("manual rotation_interval_days rejected: %v", err)
	}
	if got.AutoRotate || got.AutoRotateOverlapSeconds != nil {
		t.Fatalf("expected auto_rotate=false and overlap=nil, got (%v, %v)", got.AutoRotate, got.AutoRotateOverlapSeconds)
	}

	// auto_rotate without rotation_interval_days is rejected.
	if _, err := validateAndNormalizeKey(keyInput{Name: "missing-interval", KeyPolicy: authority.KeyPolicy{
		Scopes: []string{"inference"}, AllowedRoutes: []string{}, AutoRotate: true,
	}}, false); err == nil {
		t.Fatal("accepted auto_rotate=true without rotation_interval_days")
	}

	// auto_rotate defaults overlap to 86400 when omitted.
	got, err = validateAndNormalizeKey(keyInput{Name: "auto-default", KeyPolicy: authority.KeyPolicy{
		Scopes: []string{"inference"}, AllowedRoutes: []string{}, RotationIntervalDays: &days30, AutoRotate: true,
	}}, false)
	if err != nil {
		t.Fatalf("valid auto_rotate rejected: %v", err)
	}
	if !got.AutoRotate || got.AutoRotateOverlapSeconds == nil || *got.AutoRotateOverlapSeconds != 86400 {
		t.Fatalf("expected auto_rotate=true and default overlap=86400, got (%v, %v)", got.AutoRotate, got.AutoRotateOverlapSeconds)
	}

	// Bounds: 60 and 86400 accepted; 59 and 86401 rejected.
	for _, validOverlap := range []*int{&overlap60, &overlap86400} {
		got, err = validateAndNormalizeKey(keyInput{Name: "auto-bounds", KeyPolicy: authority.KeyPolicy{
			Scopes: []string{"inference"}, AllowedRoutes: []string{}, RotationIntervalDays: &days30, AutoRotate: true, AutoRotateOverlapSeconds: validOverlap,
		}}, false)
		if err != nil || got.AutoRotateOverlapSeconds == nil || *got.AutoRotateOverlapSeconds != *validOverlap {
			t.Fatalf("valid overlap %d failed: got (%v, %v)", *validOverlap, got.AutoRotateOverlapSeconds, err)
		}
	}
	for _, badOverlap := range []*int{&overlap59, &overlap86401} {
		if _, err := validateAndNormalizeKey(keyInput{Name: "auto-bad", KeyPolicy: authority.KeyPolicy{
			Scopes: []string{"inference"}, AllowedRoutes: []string{}, RotationIntervalDays: &days30, AutoRotate: true, AutoRotateOverlapSeconds: badOverlap,
		}}, false); err == nil {
			t.Fatalf("accepted out-of-bounds auto_rotate_overlap_seconds=%d", *badOverlap)
		}
	}

	// Patching auto_rotate and clearing rotation_interval_days while auto_rotate=true.
	req := httptest.NewRequest("PATCH", "/", strings.NewReader(`{"rotation_interval_days":14,"auto_rotate":true,"auto_rotate_overlap_seconds":3600}`))
	req.Header.Set("Content-Type", "application/json")
	patch, err := decodeKeyPatch(req)
	if err != nil {
		t.Fatalf("decodeKeyPatch rejected auto_rotate fields: %v", err)
	}
	key := storedKey{document: []byte(`{"name":"key","scopes":["inference"],"allowed_routes":[]}`)}
	patched, _, err := key.patched(patch)
	if err != nil {
		t.Fatalf("patched rejected auto_rotate: %v", err)
	}
	if !patched.AutoRotate || patched.AutoRotateOverlapSeconds == nil || *patched.AutoRotateOverlapSeconds != 3600 {
		t.Fatalf("patched auto_rotate = (%v, %v)", patched.AutoRotate, patched.AutoRotateOverlapSeconds)
	}

	keyWithAuto := storedKey{document: []byte(`{"name":"key","scopes":["inference"],"allowed_routes":[],"rotation_interval_days":14,"auto_rotate":true,"auto_rotate_overlap_seconds":3600}`)}
	if _, _, err := keyWithAuto.patched(map[string]json.RawMessage{"rotation_interval_days": json.RawMessage("null")}); err == nil {
		t.Fatal("allowed clearing rotation_interval_days while auto_rotate=true")
	}
}
