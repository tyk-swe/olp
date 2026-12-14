package oidc

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
)

func strPtr(v string) *string { return &v }

func boolPtr(v bool) *bool { return &v }

func TestDecodeOIDCVerifiedClaimsRejectsMalformedTypes(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	cfg := oidcConfiguration{ClientID: "cid", EmailClaim: "email", GroupsClaim: "groups"}
	valid := map[string]json.RawMessage{
		"email":          json.RawMessage(`"ada@example.com"`),
		"email_verified": json.RawMessage(`true`),
		"auth_time":      json.RawMessage(`1699999990`),
	}
	if _, err := decodeOIDCVerifiedClaims(valid, "sub-1", "reauthenticate", cfg, now); err != nil {
		t.Fatalf("valid claims rejected: %v", err)
	}
	for name, claims := range map[string]map[string]json.RawMessage{
		"non-string email": {
			"email":          json.RawMessage(`123`),
			"email_verified": json.RawMessage(`true`),
		},
		"non-bool email_verified": {
			"email":          json.RawMessage(`"ada@example.com"`),
			"email_verified": json.RawMessage(`"true"`),
		},
		"non-int auth_time": {
			"email":          json.RawMessage(`"ada@example.com"`),
			"email_verified": json.RawMessage(`true`),
			"auth_time":      json.RawMessage(`"1699999990"`),
		},
	} {
		kind := "login"
		if name == "non-int auth_time" {
			kind = "reauthenticate"
		}
		if _, err := decodeOIDCVerifiedClaims(claims, "sub-1", kind, cfg, now); err == nil {
			t.Errorf("%s: accepted malformed claim type", name)
		}
	}
}

func TestOIDCExplicitEndpointsWithoutDiscovery(t *testing.T) {
	var input oidcConfigInput
	if err := json.Unmarshal([]byte(`{"issuer":"https://offline.invalid","client_id":"client","authorization_endpoint":"https://offline.invalid/auth","token_endpoint":"https://offline.invalid/token","jwks_uri":"https://offline.invalid/keys"}`), &input); err != nil {
		t.Fatal(err)
	}
	config, err := normalizeOIDCConfigInput(input)
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := (&API{}).metadata(t.Context(), config)
	if err != nil || metadata.IssuerURL != input.Issuer || metadata.AuthURL != input.AuthURL || metadata.TokenURL != input.TokenURL || metadata.JWKSURL != input.JWKSURL {
		t.Fatalf("metadata = %+v, %v", metadata, err)
	}
}

func TestNormalizeOIDCConfigInput(t *testing.T) {
	got, err := normalizeOIDCConfigInput(oidcConfigInput{
		DiscoveryURL: "https://idp.example/.well-known/openid-configuration",
		Issuer:       "https://idp.example",
		ClientID:     "client-1",
	})
	if err != nil {
		t.Fatalf("minimal valid input rejected: %v", err)
	}
	if !got.Enabled || got.EmailClaim != "email" || got.GroupsClaim != "groups" {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if !slices.Equal(got.Scopes, []string{"openid", "email", "profile"}) {
		t.Fatalf("scopes = %v, want [openid email profile]", got.Scopes)
	}
	if got.EmailMappings == nil || got.GroupMappings == nil {
		t.Fatalf("expected non-nil empty mapping slices, got email=%v group=%v", got.EmailMappings, got.GroupMappings)
	}

	disabled, err := normalizeOIDCConfigInput(oidcConfigInput{
		ClientID:     "client-1",
		Enabled:      boolPtr(false),
		ClientSecret: strPtr(strings.Repeat("s", 4096)),
	})
	if err != nil || disabled.Enabled {
		t.Fatalf("explicit disabled + max secret rejected: enabled=%v err=%v", disabled.Enabled, err)
	}

	tooManyScopes := make([]string, 21)
	tooManyScopes[0] = "openid"
	for i := 1; i < len(tooManyScopes); i++ {
		tooManyScopes[i] = "s"
	}

	invalidCases := map[string]oidcConfigInput{
		"missing openid scope": {
			ClientID: "client-1",
			Scopes:   []string{"email", "profile"},
		},
		"too many scopes": {
			ClientID: "client-1",
			Scopes:   tooManyScopes,
		},
		"whitespace in scope": {
			ClientID: "client-1",
			Scopes:   []string{"openid", "email profile"},
		},
		"oversized scope": {
			ClientID: "client-1",
			Scopes:   []string{"openid", strings.Repeat("a", 101)},
		},
		"missing client_id": {
			ClientID: "",
		},
		"invalid default_role": {
			ClientID:    "client-1",
			DefaultRole: strPtr("superadmin"),
		},
		"duplicate email mapping ignoring case": {
			ClientID: "client-1",
			EmailMappings: []identity.RoleMapping{
				{ClaimValue: "Ada@Example.com", Role: "owner"},
				{ClaimValue: "ada@example.com", Role: "viewer"},
			},
		},
		"client secret over 4096 bytes": {
			ClientID:     "client-1",
			ClientSecret: strPtr(strings.Repeat("s", 4097)),
		},
	}
	for name, tc := range invalidCases {
		if _, err := normalizeOIDCConfigInput(tc); err == nil {
			t.Errorf("%s: accepted invalid config input", name)
		}
	}
}

func TestOIDCSignInRoleValidation(t *testing.T) {
	cfg := oidcConfiguration{
		ClientID:        "client-1",
		Scopes:          []string{"openid", "email", "groups"},
		EmailClaim:      "email",
		GroupsClaim:     "groups",
		HasClientSecret: true,
		GroupMappings:   []identity.RoleMapping{{ClaimValue: "admins", Role: "owner"}},
	}
	marshalClaims := func(claims oidcRoleClaims) []byte {
		t.Helper()
		b, err := json.Marshal(claims)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	validClaims := marshalClaims(oidcRoleClaims{
		ClientID:    "client-1",
		Scopes:      []string{"openid", "email"},
		EmailClaim:  "email",
		GroupsClaim: "groups",
		Email:       "ada@example.com",
		Groups:      []string{"admins"},
	})

	if role, err := oidcSignInRole(cfg, false, "viewer", validClaims); err != nil || role != "owner" {
		t.Fatalf("OIDC-managed mapped role = %q, err = %v; want owner", role, err)
	}
	if role, err := oidcSignInRole(cfg, true, "operator", validClaims); err != nil || role != "operator" {
		t.Fatalf("locally-managed role = %q, err = %v; want operator", role, err)
	}

	noSecret := cfg
	noSecret.HasClientSecret = false
	if role, err := oidcSignInRole(noSecret, true, "owner", validClaims); err != nil || role != "" {
		t.Errorf("missing client secret: got %q, %v; want empty", role, err)
	}
	if role, err := oidcSignInRole(cfg, true, "owner", nil); err != nil || role != "" {
		t.Errorf("nil role_claims: got %q, %v; want empty", role, err)
	}
	if _, err := oidcSignInRole(cfg, true, "owner", []byte("{invalid")); err == nil {
		t.Error("malformed JSON accepted")
	}

	invalidatingCases := map[string][]byte{
		"client_id changed": marshalClaims(oidcRoleClaims{
			ClientID: "other-client", Scopes: []string{"openid", "email"}, EmailClaim: "email", GroupsClaim: "groups", Email: "ada@example.com", Groups: []string{"admins"},
		}),
		"email_claim changed": marshalClaims(oidcRoleClaims{
			ClientID: "client-1", Scopes: []string{"openid", "email"}, EmailClaim: "mail", GroupsClaim: "groups", Email: "ada@example.com", Groups: []string{"admins"},
		}),
		"groups_claim changed": marshalClaims(oidcRoleClaims{
			ClientID: "client-1", Scopes: []string{"openid", "email"}, EmailClaim: "email", GroupsClaim: "roles", Email: "ada@example.com", Groups: []string{"admins"},
		}),
		"empty recorded scopes": marshalClaims(oidcRoleClaims{
			ClientID: "client-1", Scopes: nil, EmailClaim: "email", GroupsClaim: "groups", Email: "ada@example.com", Groups: []string{"admins"},
		}),
		"scope removed from config": marshalClaims(oidcRoleClaims{
			ClientID: "client-1", Scopes: []string{"openid", "email", "profile"}, EmailClaim: "email", GroupsClaim: "groups", Email: "ada@example.com", Groups: []string{"admins"},
		}),
	}
	for name, raw := range invalidatingCases {
		if role, err := oidcSignInRole(cfg, false, "owner", raw); err != nil || role != "" {
			t.Errorf("%s: got role=%q err=%v, want empty role", name, role, err)
		}
	}
}

func TestOIDCFailureRedirect(t *testing.T) {
	cases := []struct {
		code   string
		reason string
	}{
		{"oidc_authorization_denied", "cancelled"},
		{"oidc_flow_invalid", "expired"},
		{"oidc_session_changed", "expired"},
		{"oidc_recent_auth_required", "expired"},
		{"oidc_provisioning_denied", "denied"},
		{"account_disabled", "denied"},
		{"oidc_identity_linked", "link"},
		{"oidc_link_required", "link"},
		{"oidc_identity_mismatch", "link"},
		{"oidc_token_invalid", "provider"},
	}
	for _, tc := range cases {
		reply := oidcFailureRedirect(oidcFlow{ID: "flow-1", Kind: "login", ReturnTo: "/projects"}, problem.Fail(403, tc.code, "msg"))
		if reply.Status != http.StatusSeeOther {
			t.Fatalf("%s: status = %d, want 303", tc.code, reply.Status)
		}
		parsed, err := url.Parse(reply.Location)
		if err != nil {
			t.Fatalf("%s: invalid redirect location %q: %v", tc.code, reply.Location, err)
		}
		if parsed.Path != "/login" || parsed.Query().Get("oidc_error") != tc.reason || parsed.Query().Get("return_to") != "/projects" {
			t.Errorf("%s: location = %q, want /login with oidc_error=%s return_to=/projects", tc.code, reply.Location, tc.reason)
		}
		if len(reply.Cookies) != 1 || reply.Cookies[0].Name != "__Host-olp_oidc_login_flow-1" || reply.Cookies[0].MaxAge != -1 {
			t.Errorf("%s: cookies = %+v, want cleared flow cookie", tc.code, reply.Cookies)
		}
	}

	unsafeReturn := oidcFailureRedirect(oidcFlow{Kind: "login", ReturnTo: "//evil.example"}, errors.New("boom"))
	parsed, err := url.Parse(unsafeReturn.Location)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Path != "/login" || parsed.Query().Get("oidc_error") != "provider" || parsed.Query().Has("return_to") {
		t.Errorf("unsafe return_to: location = %q, want /login?oidc_error=provider without return_to", unsafeReturn.Location)
	}
	if len(unsafeReturn.Cookies) != 0 {
		t.Errorf("empty flow ID should emit no cookies, got %d", len(unsafeReturn.Cookies))
	}

	for _, kind := range []string{"link", "reauthenticate"} {
		reply := oidcFailureRedirect(oidcFlow{Kind: kind, ReturnTo: "/projects"}, problem.Fail(403, "oidc_identity_mismatch", "msg"))
		loc, err := url.Parse(reply.Location)
		if err != nil {
			t.Fatal(err)
		}
		if loc.Path != "/settings/profile" || loc.Query().Get("oidc_error") != "link" || loc.Query().Has("return_to") {
			t.Errorf("%s: location = %q, want /settings/profile?oidc_error=link", kind, reply.Location)
		}
	}
}
