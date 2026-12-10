package identity

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func jsonPost(target, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func strPtr(v string) *string { return &v }

func TestParseFederatedBeginInputEnforcesBoundsAndPurpose(t *testing.T) {
	tooLong := "/" + strings.Repeat("a", maxFederatedReturnLen)
	if _, err := ParseFederatedBeginInput(jsonPost("/api/v1/oidc/login", `{"return_to":"`+tooLong+`"}`), "login", true); err == nil {
		t.Fatal("accepted oversized return_to")
	}
	if _, err := ParseFederatedBeginInput(jsonPost("/api/v1/oidc/login", `{"purpose":"mfa"}`), "login", true); err == nil {
		t.Fatal("accepted unexpected purpose on login flow")
	}
	got, err := ParseFederatedBeginInput(jsonPost("/api/v1/saml/link", `{}`), "link", false)
	if err != nil || got.ReturnTo != "/settings/profile" {
		t.Fatalf("link input = %+v, err = %v", got, err)
	}
}

func TestValidateAndResolveRoleMappings(t *testing.T) {
	if err := ValidateRoleMappings(
		[]RoleMapping{{ClaimValue: "ada@example.com", Role: "owner"}},
		[]RoleMapping{{ClaimValue: "Admins", Role: "operator"}, {ClaimValue: "admins", Role: "viewer"}},
		"email_role_mappings",
		"group_role_mappings",
		"invalid",
	); err != nil {
		t.Fatalf("distinct-case groups and valid email rejected: %v", err)
	}

	var problem *problem.Problem
	err := ValidateRoleMappings(
		[]RoleMapping{
			{ClaimValue: "Ada@Example.com", Role: "owner"},
			{ClaimValue: "ada@example.com", Role: "viewer"},
		},
		nil,
		"email_role_mappings",
		"group_role_mappings",
		"invalid",
	)
	if !errors.As(err, &problem) || problem.Field != "email_role_mappings" {
		t.Fatalf("case-insensitive email dup: got err=%v, want field=email_role_mappings", err)
	}

	err = ValidateRoleMappings(
		nil,
		[]RoleMapping{
			{ClaimValue: "devs", Role: "developer"},
			{ClaimValue: "devs", Role: "operator"},
		},
		"email_role_mappings",
		"group_role_mappings",
		"invalid",
	)
	if !errors.As(err, &problem) || problem.Field != "group_role_mappings" {
		t.Fatalf("exact group dup: got err=%v, want field=group_role_mappings", err)
	}

	overLimit := make([]RoleMapping, 501)
	for i := range overLimit {
		overLimit[i] = RoleMapping{ClaimValue: strings.Repeat("a", 1+i%20) + string(rune('a'+i/20)), Role: "viewer"}
	}
	if err := ValidateRoleMappings(nil, overLimit, "email_role_mappings", "group_role_mappings", "invalid"); err == nil {
		t.Fatal("accepted more than 500 group mappings")
	}

	if err := ValidateRoleMappings([]RoleMapping{{ClaimValue: "ada@example.com", Role: "unknown"}}, nil, "email_role_mappings", "group_role_mappings", "invalid"); err == nil {
		t.Fatal("accepted invalid role")
	}

	policy := RoleMappingPolicy{
		DefaultRole: strPtr("viewer"),
		EmailMappings: []RoleMapping{
			{ClaimValue: "Ada@Example.com", Role: "developer"},
		},
		GroupMappings: []RoleMapping{
			{ClaimValue: "staff", Role: "viewer"},
			{ClaimValue: "owners", Role: "owner"},
			{ClaimValue: "ops", Role: "operator"},
		},
	}

	if got := ResolveMappedRole(policy, "ada@example.com", []string{"owners", "ops"}); got != "developer" {
		t.Errorf("email precedence: got %q, want developer", got)
	}
	if got := ResolveMappedRole(policy, "bob@example.com", []string{"staff", "ops", "owners"}); got != "owner" {
		t.Errorf("highest group rank: got %q, want owner", got)
	}
	if got := ResolveMappedRole(policy, "bob@example.com", []string{"staff", "ops"}); got != "operator" {
		t.Errorf("operator over viewer: got %q, want operator", got)
	}
	if got := ResolveMappedRole(policy, "bob@example.com", []string{"unmapped"}); got != "viewer" {
		t.Errorf("default role fallback: got %q, want viewer", got)
	}
	policy.DefaultRole = nil
	if got := ResolveMappedRole(policy, "bob@example.com", []string{"unmapped"}); got != "" {
		t.Errorf("no default fallback: got %q, want empty", got)
	}
}
