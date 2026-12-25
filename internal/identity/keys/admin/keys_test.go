package admin

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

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

func TestKeyValidationAcceptsWildcardAllowedRoutes(t *testing.T) {
	t.Parallel()
	valid := keyInput{Name: "wildcard-key", KeyPolicy: authority.KeyPolicy{
		Scopes:        []string{"inference"},
		AllowedRoutes: []string{"anthropic/*", "team/openai/*"},
	}}
	if _, err := validateAndNormalizeKey(valid, false); err != nil {
		t.Fatalf("valid wildcard allowed_routes rejected: %v", err)
	}
	for _, bad := range []string{"*", "/*", "a/*/b", "a/*/*"} {
		invalid := keyInput{Name: "bad-key", KeyPolicy: authority.KeyPolicy{
			Scopes:        []string{"inference"},
			AllowedRoutes: []string{bad},
		}}
		if _, err := validateAndNormalizeKey(invalid, false); err == nil {
			t.Errorf("invalid wildcard allowed_routes %q was accepted", bad)
		}
	}
}
