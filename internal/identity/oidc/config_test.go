package oidc

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"golang.org/x/oauth2"
)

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
		Enabled:      new(false),
		ClientSecret: new(strings.Repeat("s", 4096)),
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
			DefaultRole: new("superadmin"),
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
			ClientSecret: new(strings.Repeat("s", 4097)),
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testJSONResponse(req *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    req,
	}
}

func testOIDCSigningKey(t testing.TB, kid string) (ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwks, err := json.Marshal(jose.JSONWebKeySet{
		Keys: []jose.JSONWebKey{{
			Key:       pub,
			KeyID:     kid,
			Algorithm: string(jose.EdDSA),
			Use:       "sig",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return priv, jwks
}

func testSignIDToken(t testing.TB, priv ed25519.PrivateKey, kid, issuer, clientID, subject, nonce string, now time.Time) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.EdDSA, Key: jose.JSONWebKey{Key: priv, KeyID: kid, Algorithm: string(jose.EdDSA)}},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"iss":   issuer,
		"aud":   clientID,
		"sub":   subject,
		"nonce": nonce,
		"iat":   now.Unix(),
		"exp":   now.Add(5 * time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jws.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newTestOIDCAPI(transport http.RoundTripper, resolve func(context.Context, string) ([]netip.Addr, error), clock func() time.Time) *API {
	server := access.New(access.Config{
		Origin:     "https://olp.example",
		OIDCClient: &http.Client{Transport: transport},
	})
	return &API{
		access:           server,
		now:              clock,
		resolveAddresses: resolve,
	}
}

func testPublicResolver(counts *sync.Map) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		val, _ := counts.LoadOrStore(host, &atomic.Int32{})
		val.(*atomic.Int32).Add(1)
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
}

func testHostLookups(counts *sync.Map, host string) int32 {
	val, ok := counts.Load(host)
	if !ok {
		return 0
	}
	return val.(*atomic.Int32).Load()
}

func TestDiscoverWarmCacheReusesProviderAndJWKS(t *testing.T) {
	t.Parallel()
	const (
		issuer       = "https://idp.example"
		discoveryURL = issuer + "/.well-known/openid-configuration"
		jwksURL      = issuer + "/jwks"
	)
	priv, jwksBody := testOIDCSigningKey(t, "kid-1")
	doc, err := json.Marshal(map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                issuer + "/authorize",
		"token_endpoint":                        issuer + "/token",
		"jwks_uri":                              jwksURL,
		"token_endpoint_auth_methods_supported": []string{"client_secret_post"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var discoveryCalls, jwksCalls atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case discoveryURL:
			discoveryCalls.Add(1)
			return testJSONResponse(req, http.StatusOK, doc), nil
		case jwksURL:
			jwksCalls.Add(1)
			return testJSONResponse(req, http.StatusOK, jwksBody), nil
		default:
			return nil, errors.New("unexpected URL: " + req.URL.String())
		}
	})
	var dnsCounts sync.Map
	now := time.Now().UTC()
	api := newTestOIDCAPI(transport, testPublicResolver(&dnsCounts), func() time.Time { return now })

	cfg := oidcConfiguration{
		DiscoveryURL: discoveryURL,
		Issuer:       issuer,
		ClientID:     "client-1",
		Scopes:       []string{"openid", "email"},
		ETag:         "etag-v1",
	}

	// First login start (prepareOIDCBegin) and callback (exchangeOIDCIdentity).
	p1, oauth1, err := api.discover(t.Context(), cfg)
	if err != nil {
		t.Fatalf("first discover: %v", err)
	}
	if oauth1.Endpoint.AuthStyle != oauth2.AuthStyleInParams {
		t.Fatalf("auth style = %v, want AuthStyleInParams", oauth1.Endpoint.AuthStyle)
	}
	p2, oauth2Cfg, err := api.discover(t.Context(), cfg)
	if err != nil {
		t.Fatalf("second discover (callback): %v", err)
	}
	if p1 != p2 {
		t.Fatal("expected callback to reuse cached *oidc.Provider")
	}
	// Mutating ClientSecret on oauth2Cfg must not affect future discover calls.
	oauth2Cfg.ClientSecret = "top-secret"
	oauth2Cfg.Scopes[0] = "mutated"

	rawToken1 := testSignIDToken(t, priv, "kid-1", issuer, cfg.ClientID, "user-1", "nonce-1", now)
	verifierCfg := &oidc.Config{
		ClientID:             cfg.ClientID,
		SupportedSigningAlgs: []string{oidc.RS256, oidc.ES256, oidc.EdDSA},
		Now:                  func() time.Time { return now },
	}
	if _, err := p2.Verifier(verifierCfg).Verify(t.Context(), rawToken1); err != nil {
		t.Fatalf("first ID token verify: %v", err)
	}
	if discoveryCalls.Load() != 1 || testHostLookups(&dnsCounts, "idp.example") != 1 || jwksCalls.Load() != 1 {
		t.Fatalf("after first flow: discovery=%d dns=%d jwks=%d; want 1, 1, 1",
			discoveryCalls.Load(), testHostLookups(&dnsCounts, "idp.example"), jwksCalls.Load())
	}

	// Second login start and callback within TTL: zero discovery, zero DNS, zero JWKS GETs.
	now = now.Add(time.Minute)
	p3, oauth3, err := api.discover(t.Context(), cfg)
	if err != nil {
		t.Fatalf("third discover: %v", err)
	}
	if oauth3.ClientSecret != "" {
		t.Fatalf("ClientSecret leaked across discover calls: %q", oauth3.ClientSecret)
	}
	if !slices.Equal(oauth3.Scopes, []string{"openid", "email"}) {
		t.Fatalf("Scopes mutated across discover calls: %v", oauth3.Scopes)
	}
	p4, _, err := api.discover(t.Context(), cfg)
	if err != nil {
		t.Fatalf("fourth discover: %v", err)
	}
	if p3 != p1 || p4 != p1 {
		t.Fatal("expected warm calls to reuse cached *oidc.Provider")
	}
	rawToken2 := testSignIDToken(t, priv, "kid-1", issuer, cfg.ClientID, "user-2", "nonce-2", now)
	if _, err := p4.Verifier(verifierCfg).Verify(t.Context(), rawToken2); err != nil {
		t.Fatalf("second ID token verify: %v", err)
	}
	if discoveryCalls.Load() != 1 || testHostLookups(&dnsCounts, "idp.example") != 1 || jwksCalls.Load() != 1 {
		t.Fatalf("after second flow within TTL: discovery=%d dns=%d jwks=%d; want 1, 1, 1",
			discoveryCalls.Load(), testHostLookups(&dnsCounts, "idp.example"), jwksCalls.Load())
	}
}

func TestValidateOIDCEndpointsDeduplicatesHosts(t *testing.T) {
	t.Parallel()
	var dnsCounts sync.Map
	api := &API{resolveAddresses: testPublicResolver(&dnsCounts)}
	metadata := oidcDiscoveryMetadata{
		ProviderConfig: oidc.ProviderConfig{
			IssuerURL: "https://IDP.example",
			AuthURL:   "https://idp.example/authorize",
			TokenURL:  "https://idp.example:8443/token",
			JWKSURL:   "https://keys.example/jwks",
		},
	}
	if err := api.validateOIDCEndpoints(t.Context(), metadata); err != nil {
		t.Fatalf("validateOIDCEndpoints: %v", err)
	}
	if got := testHostLookups(&dnsCounts, "idp.example"); got != 1 {
		t.Fatalf("idp.example lookups = %d, want 1", got)
	}
	if got := testHostLookups(&dnsCounts, "keys.example"); got != 1 {
		t.Fatalf("keys.example lookups = %d, want 1", got)
	}
}

func TestDiscoverExplicitEndpointsCachesProviderAndJWKS(t *testing.T) {
	t.Parallel()
	const (
		issuer  = "https://explicit.example"
		jwksURL = issuer + "/keys"
	)
	priv, jwksBody := testOIDCSigningKey(t, "kid-explicit")
	var discoveryCalls, jwksCalls atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() == jwksURL {
			jwksCalls.Add(1)
			return testJSONResponse(req, http.StatusOK, jwksBody), nil
		}
		discoveryCalls.Add(1)
		return nil, errors.New("unexpected discovery call: " + req.URL.String())
	})
	var dnsCounts sync.Map
	now := time.Now().UTC()
	api := newTestOIDCAPI(transport, testPublicResolver(&dnsCounts), func() time.Time { return now })

	cfg := oidcConfiguration{
		oidcEndpoints: oidcEndpoints{
			AuthURL:  issuer + "/auth",
			TokenURL: issuer + "/token",
			JWKSURL:  jwksURL,
		},
		Issuer:   issuer,
		ClientID: "client-explicit",
		Scopes:   []string{"openid"},
		ETag:     "etag-explicit",
	}

	p1, _, err := api.discover(t.Context(), cfg)
	if err != nil {
		t.Fatalf("first explicit discover: %v", err)
	}
	p2, _, err := api.discover(t.Context(), cfg)
	if err != nil {
		t.Fatalf("second explicit discover: %v", err)
	}
	if p1 != p2 {
		t.Fatal("expected explicit endpoints to reuse cached *oidc.Provider")
	}
	verifierCfg := &oidc.Config{
		ClientID:             cfg.ClientID,
		SupportedSigningAlgs: []string{oidc.EdDSA},
		Now:                  func() time.Time { return now },
	}
	for _, sub := range []string{"u1", "u2"} {
		tok := testSignIDToken(t, priv, "kid-explicit", issuer, cfg.ClientID, sub, "n", now)
		if _, err := p2.Verifier(verifierCfg).Verify(t.Context(), tok); err != nil {
			t.Fatalf("verify %s: %v", sub, err)
		}
	}
	if discoveryCalls.Load() != 0 || testHostLookups(&dnsCounts, "explicit.example") != 1 || jwksCalls.Load() != 1 {
		t.Fatalf("explicit endpoints: discovery=%d dns=%d jwks=%d; want 0, 1, 1",
			discoveryCalls.Load(), testHostLookups(&dnsCounts, "explicit.example"), jwksCalls.Load())
	}
}

func TestDiscoverCoalescesConcurrentColdMisses(t *testing.T) {
	t.Parallel()
	const (
		issuer       = "https://burst.example"
		discoveryURL = issuer + "/.well-known/openid-configuration"
	)
	doc, err := json.Marshal(map[string]any{
		"issuer":                 issuer,
		"authorization_endpoint": issuer + "/authorize",
		"token_endpoint":         issuer + "/token",
		"jwks_uri":               issuer + "/jwks",
	})
	if err != nil {
		t.Fatal(err)
	}

	var discoveryCalls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if discoveryCalls.Add(1) == 1 {
			close(started)
		}
		<-release
		return testJSONResponse(req, http.StatusOK, doc), nil
	})
	var dnsCounts sync.Map
	api := newTestOIDCAPI(transport, testPublicResolver(&dnsCounts), nil)
	cfg := oidcConfiguration{
		DiscoveryURL: discoveryURL,
		Issuer:       issuer,
		ClientID:     "client-burst",
		Scopes:       []string{"openid"},
		ETag:         "etag-burst",
	}

	const workers = 20
	providers := make([]*oidc.Provider, workers)
	oauthConfigs := make([]*oauth2.Config, workers)
	errs := make([]error, workers)

	var wg sync.WaitGroup
	for i := range workers {
		wg.Go(func() {
			providers[i], oauthConfigs[i], errs[i] = api.discover(t.Context(), cfg)
		})
	}
	<-started
	close(release)
	wg.Wait()

	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		if providers[i] != providers[0] {
			t.Fatalf("worker %d got distinct *oidc.Provider", i)
		}
		if i > 0 && oauthConfigs[i] == oauthConfigs[0] {
			t.Fatalf("worker %d shared *oauth2.Config pointer", i)
		}
	}
	if got := discoveryCalls.Load(); got != 1 {
		t.Fatalf("discovery calls = %d, want 1", got)
	}
	if got := testHostLookups(&dnsCounts, "burst.example"); got != 1 {
		t.Fatalf("DNS lookups = %d, want 1", got)
	}
}

func TestDiscoverCallerCancellationDoesNotAbortPeer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const (
			issuer       = "https://slow-idp.example"
			discoveryURL = issuer + "/.well-known/openid-configuration"
			fetchLatency = 200 * time.Millisecond
			shortTimeout = 20 * time.Millisecond
		)
		doc, err := json.Marshal(map[string]any{
			"issuer":                 issuer,
			"authorization_endpoint": issuer + "/authorize",
			"token_endpoint":         issuer + "/token",
			"jwks_uri":               issuer + "/jwks",
		})
		if err != nil {
			t.Fatal(err)
		}

		var calls atomic.Int32
		started := make(chan struct{})
		transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(fetchLatency):
				return testJSONResponse(req, http.StatusOK, doc), nil
			}
		})
		var dnsCounts sync.Map
		api := newTestOIDCAPI(transport, testPublicResolver(&dnsCounts), nil)
		cfg := oidcConfiguration{
			DiscoveryURL: discoveryURL,
			Issuer:       issuer,
			ClientID:     "client-slow",
			Scopes:       []string{"openid"},
			ETag:         "etag-slow",
		}

		shortCtx, cancelShort := context.WithTimeout(t.Context(), shortTimeout)
		defer cancelShort()

		var (
			shortErr     error
			shortElapsed time.Duration
			peerProvider *oidc.Provider
			peerErr      error
			wg           sync.WaitGroup
		)
		wg.Go(func() {
			start := time.Now()
			_, _, shortErr = api.discover(shortCtx, cfg)
			shortElapsed = time.Since(start)
		})
		wg.Go(func() {
			<-started
			peerProvider, _, peerErr = api.discover(t.Context(), cfg)
		})
		wg.Wait()

		if !errors.Is(shortErr, context.DeadlineExceeded) {
			t.Fatalf("short caller err = %v, want context.DeadlineExceeded", shortErr)
		}
		if shortElapsed >= fetchLatency {
			t.Fatalf("short caller waited %v, want prompt return under %v", shortElapsed, fetchLatency)
		}
		if peerErr != nil || peerProvider == nil {
			t.Fatalf("peer caller failed: provider=%v err=%v", peerProvider, peerErr)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("discovery calls = %d, want 1", got)
		}
	})
}

func TestDiscoverETagInvalidationAndTTLExpiry(t *testing.T) {
	t.Parallel()
	const (
		issuerA = "https://idp-a.example"
		issuerB = "https://idp-b.example"
	)
	docFor := func(iss string) []byte {
		b, err := json.Marshal(map[string]any{
			"issuer":                 iss,
			"authorization_endpoint": iss + "/authorize",
			"token_endpoint":         iss + "/token",
			"jwks_uri":               iss + "/jwks",
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	docs := map[string][]byte{
		issuerA + "/.well-known/openid-configuration": docFor(issuerA),
		issuerB + "/.well-known/openid-configuration": docFor(issuerB),
	}
	var calls atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		body, ok := docs[req.URL.String()]
		if !ok {
			return nil, errors.New("unknown URL")
		}
		return testJSONResponse(req, http.StatusOK, body), nil
	})
	var dnsCounts sync.Map
	now := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	api := newTestOIDCAPI(transport, testPublicResolver(&dnsCounts), func() time.Time { return now })

	cfgA := oidcConfiguration{
		DiscoveryURL: issuerA + "/.well-known/openid-configuration",
		Issuer:       issuerA,
		ClientID:     "client-a",
		Scopes:       []string{"openid"},
		ETag:         "etag-a",
	}
	p1, _, err := api.discover(t.Context(), cfgA)
	if err != nil {
		t.Fatalf("discover A: %v", err)
	}

	// Changing ETag immediately bypasses previous entry.
	cfgB := oidcConfiguration{
		DiscoveryURL: issuerB + "/.well-known/openid-configuration",
		Issuer:       issuerB,
		ClientID:     "client-b",
		Scopes:       []string{"openid"},
		ETag:         "etag-b",
	}
	p2, oauthB, err := api.discover(t.Context(), cfgB)
	if err != nil {
		t.Fatalf("discover B: %v", err)
	}
	if p2 == p1 || oauthB.Endpoint.AuthURL != issuerB+"/authorize" {
		t.Fatalf("expected fresh provider for new ETag, got authURL=%q", oauthB.Endpoint.AuthURL)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after ETag change = %d, want 2", calls.Load())
	}

	// Advancing past TTL triggers re-fetch and re-validation.
	now = now.Add(oidcProviderCacheTTL)
	p3, _, err := api.discover(t.Context(), cfgB)
	if err != nil {
		t.Fatalf("discover B after TTL: %v", err)
	}
	if p3 == p2 {
		t.Fatal("expected fresh *oidc.Provider after TTL expiry")
	}
	if calls.Load() != 3 || testHostLookups(&dnsCounts, "idp-b.example") != 2 {
		t.Fatalf("after TTL expiry: calls=%d dns=%d; want 3, 2", calls.Load(), testHostLookups(&dnsCounts, "idp-b.example"))
	}
}

func TestDiscoverDoesNotCacheTransientOrUnsafeFailures(t *testing.T) {
	t.Cleanup(func() { egress.SetIdentityPolicy(egress.Policy{}) })
	egress.SetIdentityPolicy(egress.Policy{Strict: true})

	const (
		issuer       = "https://idp-safe.example"
		discoveryURL = issuer + "/.well-known/openid-configuration"
	)
	unsafeDoc, err := json.Marshal(map[string]any{
		"issuer":                 issuer,
		"authorization_endpoint": "https://127.0.0.1/authorize",
		"token_endpoint":         issuer + "/token",
		"jwks_uri":               issuer + "/jwks",
	})
	if err != nil {
		t.Fatal(err)
	}
	safeDoc, err := json.Marshal(map[string]any{
		"issuer":                 issuer,
		"authorization_endpoint": issuer + "/authorize",
		"token_endpoint":         issuer + "/token",
		"jwks_uri":               issuer + "/jwks",
	})
	if err != nil {
		t.Fatal(err)
	}

	var step atomic.Int32
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch step.Add(1) {
		case 1:
			return testJSONResponse(req, http.StatusServiceUnavailable, nil), nil
		case 2:
			return testJSONResponse(req, http.StatusOK, unsafeDoc), nil
		default:
			return testJSONResponse(req, http.StatusOK, safeDoc), nil
		}
	})
	var failResolve atomic.Bool
	var dnsCounts sync.Map
	publicResolve := testPublicResolver(&dnsCounts)
	api := newTestOIDCAPI(transport, func(ctx context.Context, host string) ([]netip.Addr, error) {
		if failResolve.Load() {
			return nil, errors.New("OIDC address is outside the allowed egress policy")
		}
		return publicResolve(ctx, host)
	}, nil)
	cfg := oidcConfiguration{
		DiscoveryURL: discoveryURL,
		Issuer:       issuer,
		ClientID:     "client-1",
		Scopes:       []string{"openid"},
		ETag:         "etag-err",
	}

	// Step 1: transient discovery HTTP 503 is not cached.
	if _, _, err := api.discover(t.Context(), cfg); err == nil {
		t.Fatal("expected error on 503 discovery response")
	}

	// Step 2: unsafe literal private IP endpoint returns problem.Invalid("discovery_url", ...) and is not cached.
	_, _, err = api.discover(t.Context(), cfg)
	var prob *problem.Problem
	if !errors.As(err, &prob) || prob.Code != "validation_failed" || prob.Field != "discovery_url" {
		t.Fatalf("unsafe endpoint err = %v, want problem.Invalid(discovery_url)", err)
	}

	// Step 3: hostname resolving to a blocked/private IP returns problem.Invalid("discovery_url", ...) and is not cached.
	failResolve.Store(true)
	_, _, err = api.discover(t.Context(), cfg)
	prob = nil
	if !errors.As(err, &prob) || prob.Code != "validation_failed" || prob.Field != "discovery_url" {
		t.Fatalf("unsafe resolved IP err = %v, want problem.Invalid(discovery_url)", err)
	}

	// Step 4: next request recovers when upstream and DNS return valid public endpoints.
	failResolve.Store(false)
	if _, _, err := api.discover(t.Context(), cfg); err != nil {
		t.Fatalf("expected recovery after failed attempts, got %v", err)
	}
	if step.Load() != 4 {
		t.Fatalf("discovery attempts = %d, want 4", step.Load())
	}
}

func BenchmarkDiscoverWarmCache(b *testing.B) {
	const (
		issuer       = "https://bench.example"
		discoveryURL = issuer + "/.well-known/openid-configuration"
	)
	doc, err := json.Marshal(map[string]any{
		"issuer":                 issuer,
		"authorization_endpoint": issuer + "/authorize",
		"token_endpoint":         issuer + "/token",
		"jwks_uri":               issuer + "/jwks",
	})
	if err != nil {
		b.Fatal(err)
	}
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return testJSONResponse(req, http.StatusOK, doc), nil
	})
	var dnsCounts sync.Map
	api := newTestOIDCAPI(transport, testPublicResolver(&dnsCounts), nil)
	cfg := oidcConfiguration{
		DiscoveryURL: discoveryURL,
		Issuer:       issuer,
		ClientID:     "client-bench",
		Scopes:       []string{"openid", "email", "profile"},
		ETag:         "etag-bench",
	}
	if _, _, err := api.discover(b.Context(), cfg); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		ctx := b.Context()
		for pb.Next() {
			if _, _, err := api.discover(ctx, cfg); err != nil {
				b.Error(err)
			}
		}
	})
}
