package oidc

import (
	"cmp"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"
)

const (
	oidcProviderCacheTTL      = 5 * time.Minute
	oidcDiscoveryFetchTimeout = 15 * time.Second
)

type cachedOIDCProvider struct {
	etag      string
	provider  *oidc.Provider
	endpoint  oauth2.Endpoint
	expiresAt time.Time
}

// Persist only the verified inputs needed to assess future sign-in eligibility.
// These facts are private to authorization and are excluded from API responses.
type oidcRoleClaims struct {
	ClientID    string   `json:"client_id"`
	Scopes      []string `json:"scopes"`
	EmailClaim  string   `json:"email_claim"`
	GroupsClaim string   `json:"groups_claim"`
	Email       string   `json:"email"`
	Groups      []string `json:"groups"`
}

type oidcEndpoints struct {
	AuthURL  string `json:"authorization_endpoint,omitempty"`
	TokenURL string `json:"token_endpoint,omitempty"`
	JWKSURL  string `json:"jwks_uri,omitempty"`
}

func (e oidcEndpoints) complete() bool {
	return e.AuthURL != "" && e.TokenURL != "" && e.JWKSURL != ""
}

type oidcConfiguration struct {
	oidcEndpoints
	ID              string                 `json:"id"`
	DiscoveryURL    string                 `json:"discovery_url"`
	Issuer          string                 `json:"issuer"`
	ClientID        string                 `json:"client_id"`
	Enabled         bool                   `json:"enabled"`
	Scopes          []string               `json:"scopes"`
	EmailClaim      string                 `json:"email_claim"`
	GroupsClaim     string                 `json:"groups_claim"`
	DefaultRole     *string                `json:"default_role"`
	EmailMappings   []identity.RoleMapping `json:"email_role_mappings"`
	GroupMappings   []identity.RoleMapping `json:"group_role_mappings"`
	HasClientSecret bool                   `json:"has_client_secret"`
	ETag            string                 `json:"etag"`
	UpdatedByEmail  string                 `json:"updated_by_email"`
}

type oidcDiscoveryMetadata struct {
	oidc.ProviderConfig
	AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
}

func loadOIDC(ctx context.Context, q database.Queryer) (oidcConfiguration, error) {
	var data []byte
	var id, etag, updatedByEmail string
	var hasClientSecret bool
	err := q.QueryRow(
		ctx,
		"SELECT c.document,c.id::text,c.etag::text,u.email,EXISTS(SELECT 1 FROM olp.secrets s WHERE s.id=c.id AND s.purpose=$1) FROM olp.oidc_configuration c JOIN olp.users u ON u.id=c.updated_by WHERE singleton",
		secrets.OIDCClientSecret,
	).Scan(&data, &id, &etag, &updatedByEmail, &hasClientSecret)
	if err != nil {
		return oidcConfiguration{}, err
	}
	var c oidcConfiguration
	if err := json.Unmarshal(data, &c); err != nil {
		return oidcConfiguration{}, err
	}
	c.ID = id
	c.ETag = etag
	c.UpdatedByEmail = updatedByEmail
	c.HasClientSecret = hasClientSecret
	return c, nil
}

type API struct {
	access           *access.Server
	sessions         *identity.Sessions
	store            secrets.SecretStore
	auth             *secrets.AuthKey
	checks           identity.SignInChecks
	cachedProvider   atomic.Pointer[cachedOIDCProvider]
	providerFetches  singleflight.Group
	now              func() time.Time
	resolveAddresses func(context.Context, string) ([]netip.Addr, error)
}

func (s *API) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *API) resolveHost(ctx context.Context, host string) ([]netip.Addr, error) {
	if s.resolveAddresses != nil {
		return s.resolveAddresses(ctx, host)
	}
	return egress.IdentityAddresses(ctx, host)
}

func NewAPI(server *access.Server, store secrets.SecretStore, auth *secrets.AuthKey, sessions *identity.Sessions, checks identity.SignInChecks) *API {
	return &API{access: server, store: store, auth: auth, sessions: sessions, checks: checks}
}

func (s *API) Register(mux *http.ServeMux) {
	s.access.Public(mux, "GET /api/v1/oidc/login", s.beginOIDCLogin)
	s.access.Public(mux, "POST /api/v1/oidc/login", s.beginOIDCLogin)
	s.access.Public(mux, "GET /api/v1/oidc/callback", s.oidcCallback, access.CrossSiteNavigation())
	routes := map[string]access.Handler{
		"GET /api/v1/oidc/configuration":               s.oidcConfiguration,
		"PUT /api/v1/oidc/configuration":               s.putOIDCConfiguration,
		"POST /api/v1/oidc/link":                       s.beginOIDCLink,
		"POST /api/v1/oidc/reauthenticate":             s.beginOIDCReauthentication,
		"GET /api/v1/oidc/identities":                  s.oidcIdentities,
		"DELETE /api/v1/oidc/identities/{identity_id}": s.unlinkOIDCIdentity,
	}
	for pattern, fn := range routes {
		s.access.Route(mux, pattern, fn)
	}
}

func (s *API) oidcConfiguration(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	c, err := loadOIDC(r.Context(), s.access.Pool)
	return httpkit.Detail(c, c.ETag), err
}

func (s *API) fetchOIDCMetadata(ctx context.Context, discoveryURL string) (oidcDiscoveryMetadata, error) {
	if err := egress.CheckIdentityURL(discoveryURL); err != nil {
		return oidcDiscoveryMetadata{}, problem.Invalid("discovery_url", err.Error())
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, discoveryURL, nil)
	if err != nil {
		return oidcDiscoveryMetadata{}, err
	}
	response, err := s.access.IdentityClient().Do(request)
	if err != nil {
		return oidcDiscoveryMetadata{}, problem.Fail(422, "oidc_discovery_failed", "The OIDC discovery endpoint is unavailable or outside the identity egress policy.")
	}
	defer func() { _ = response.Body.Close() }()
	var metadata oidcDiscoveryMetadata
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&metadata) != nil {
		return oidcDiscoveryMetadata{}, problem.Invalid("discovery_url", "Invalid OIDC discovery document.")
	}
	return metadata, nil
}

func (s *API) validateOIDCEndpoints(ctx context.Context, metadata oidcDiscoveryMetadata) error {
	checked := make(map[string]struct{}, 4)
	for _, endpoint := range []string{metadata.IssuerURL, metadata.AuthURL, metadata.TokenURL, metadata.JWKSURL} {
		if egress.CheckIdentityURL(endpoint) != nil {
			return problem.Invalid("discovery_url", "The issuer advertises an unsafe endpoint.")
		}
		parsed, err := url.Parse(endpoint)
		if err != nil {
			return problem.Invalid("discovery_url", "The issuer advertises an unsafe endpoint.")
		}
		host := strings.ToLower(parsed.Hostname())
		if _, ok := checked[host]; ok {
			continue
		}
		if _, err := s.resolveHost(ctx, host); err != nil {
			return problem.Invalid("discovery_url", "The issuer advertises an unsafe endpoint.")
		}
		checked[host] = struct{}{}
	}
	return nil
}

func selectOIDCAuthStyle(authMethods []string) (oauth2.AuthStyle, error) {
	switch {
	case authMethods == nil || slices.Contains(authMethods, "client_secret_basic"):
		// OIDC discovery defaults to client_secret_basic when omitted.
		return oauth2.AuthStyleInHeader, nil
	case slices.Contains(authMethods, "client_secret_post"):
		return oauth2.AuthStyleInParams, nil
	default:
		return 0, problem.Invalid("discovery_url", "The token endpoint must support client_secret_basic or client_secret_post.")
	}
}

func (s *API) metadata(ctx context.Context, c oidcConfiguration) (oidcDiscoveryMetadata, error) {
	if !c.complete() {
		return s.fetchOIDCMetadata(ctx, c.DiscoveryURL)
	}
	return oidcDiscoveryMetadata{ProviderConfig: oidc.ProviderConfig{IssuerURL: c.Issuer, AuthURL: c.AuthURL, TokenURL: c.TokenURL, JWKSURL: c.JWKSURL}}, nil
}

func (s *API) oauthConfig(c oidcConfiguration, endpoint oauth2.Endpoint) *oauth2.Config {
	return &oauth2.Config{
		ClientID:    c.ClientID,
		Endpoint:    endpoint,
		RedirectURL: s.access.Origin + "/api/v1/oidc/callback",
		Scopes:      slices.Clone(c.Scopes),
	}
}

func (s *API) resolveProvider(ctx context.Context, c oidcConfiguration) (*cachedOIDCProvider, error) {
	metadata, err := s.metadata(ctx, c)
	if err != nil {
		return nil, err
	}
	if metadata.IssuerURL != c.Issuer {
		return nil, problem.Invalid("issuer", "The issuer must exactly match discovery.")
	}
	if err := s.validateOIDCEndpoints(ctx, metadata); err != nil {
		return nil, err
	}
	authStyle, err := selectOIDCAuthStyle(metadata.AuthMethods)
	if err != nil {
		return nil, err
	}
	// Keep the verifier's refresh context independent of this request's
	// cancellation; every fetch still uses the bounded identity HTTP client.
	provider := metadata.NewProvider(oidc.ClientContext(context.Background(), s.access.IdentityClient()))
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = authStyle
	return &cachedOIDCProvider{
		etag:      c.ETag,
		provider:  provider,
		endpoint:  endpoint,
		expiresAt: s.nowTime().Add(oidcProviderCacheTTL),
	}, nil
}

func (s *API) discover(ctx context.Context, c oidcConfiguration) (*oidc.Provider, *oauth2.Config, error) {
	if c.ETag == "" {
		resolved, err := s.resolveProvider(ctx, c)
		if err != nil {
			return nil, nil, err
		}
		return resolved.provider, s.oauthConfig(c, resolved.endpoint), nil
	}
	now := s.nowTime()
	if cached := s.cachedProvider.Load(); cached != nil && cached.etag == c.ETag && now.Before(cached.expiresAt) {
		return cached.provider, s.oauthConfig(c, cached.endpoint), nil
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ch := s.providerFetches.DoChan(c.ETag, func() (any, error) {
		now := s.nowTime()
		if cached := s.cachedProvider.Load(); cached != nil && cached.etag == c.ETag && now.Before(cached.expiresAt) {
			return cached, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oidcDiscoveryFetchTimeout)
		defer cancel()
		resolved, err := s.resolveProvider(fetchCtx, c)
		if err != nil {
			return nil, err
		}
		s.cachedProvider.Store(resolved)
		return resolved, nil
	})
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, nil, res.Err
		}
		cached, ok := res.Val.(*cachedOIDCProvider)
		if !ok {
			return nil, nil, errors.New("unexpected OIDC provider cache entry")
		}
		return cached.provider, s.oauthConfig(c, cached.endpoint), nil
	}
}

type oidcConfigInput struct {
	oidcEndpoints
	DiscoveryURL  string                 `json:"discovery_url"`
	Issuer        string                 `json:"issuer"`
	ClientID      string                 `json:"client_id"`
	ClientSecret  *string                `json:"client_secret"`
	Enabled       *bool                  `json:"enabled"`
	Scopes        []string               `json:"scopes"`
	EmailClaim    string                 `json:"email_claim"`
	GroupsClaim   string                 `json:"groups_claim"`
	DefaultRole   *string                `json:"default_role"`
	EmailMappings []identity.RoleMapping `json:"email_role_mappings"`
	GroupMappings []identity.RoleMapping `json:"group_role_mappings"`
}

func normalizeOIDCScopes(raw []string) ([]string, error) {
	scopes := raw
	if len(scopes) == 0 {
		scopes = []string{"openid", "email", "profile"}
	}
	if !slices.Contains(scopes, "openid") || len(scopes) > 20 {
		return nil, problem.Invalid("scopes", "Include openid and at most 20 scopes.")
	}
	for _, scope := range scopes {
		if problem.ValidateText("scopes", scope, 100) != nil || strings.ContainsAny(scope, " \t\r\n") {
			return nil, problem.Invalid("scopes", "Use individual valid scope names.")
		}
	}
	return scopes, nil
}

func (c oidcConfiguration) validateURLs() error {
	if err := egress.CheckIdentityURL(c.Issuer); err != nil {
		return problem.Invalid("issuer", err.Error())
	}
	if !c.complete() {
		if err := egress.CheckIdentityURL(c.DiscoveryURL); err != nil {
			return problem.Invalid("discovery_url", err.Error())
		}
		return nil
	}
	for _, endpoint := range []struct{ field, value string }{
		{"authorization_endpoint", c.AuthURL},
		{"token_endpoint", c.TokenURL},
		{"jwks_uri", c.JWKSURL},
	} {
		if err := egress.CheckIdentityURL(endpoint.value); err != nil {
			return problem.Invalid(endpoint.field, err.Error())
		}
	}
	return nil
}

func validateOIDCConfigFields(c oidcConfiguration, clientSecret *string) error {
	if c.Enabled {
		if err := c.validateURLs(); err != nil {
			return err
		}
	}
	textFields := []struct{ field, value string }{
		{"client_id", c.ClientID},
		{"email_claim", c.EmailClaim},
		{"groups_claim", c.GroupsClaim},
	}
	for _, item := range textFields {
		if err := problem.ValidateText(item.field, item.value, 255); err != nil {
			return err
		}
	}
	if c.DefaultRole != nil && !authz.ValidRole(*c.DefaultRole) {
		return problem.Invalid("default_role", "Use a valid role or leave automatic provisioning disabled.")
	}
	if err := identity.ValidateRoleMappings(c.EmailMappings, c.GroupMappings, "role_mappings", "role_mappings", "Use unique claim values and valid roles."); err != nil {
		return err
	}
	if clientSecret != nil && len(*clientSecret) > 4096 {
		return problem.Invalid("client_secret", "Use at most 4096 bytes.")
	}
	return nil
}

func normalizeOIDCConfigInput(input oidcConfigInput) (oidcConfiguration, error) {
	scopes, err := normalizeOIDCScopes(input.Scopes)
	if err != nil {
		return oidcConfiguration{}, err
	}
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	c := oidcConfiguration{
		oidcEndpoints: input.oidcEndpoints,
		DiscoveryURL:  input.DiscoveryURL,
		Issuer:        input.Issuer,
		ClientID:      input.ClientID,
		Enabled:       enabled,
		Scopes:        scopes,
		EmailClaim:    cmp.Or(input.EmailClaim, "email"),
		GroupsClaim:   cmp.Or(input.GroupsClaim, "groups"),
		DefaultRole:   input.DefaultRole,
		EmailMappings: identity.NonNilRoleMappings(input.EmailMappings),
		GroupMappings: identity.NonNilRoleMappings(input.GroupMappings),
	}
	if err := validateOIDCConfigFields(c, input.ClientSecret); err != nil {
		return oidcConfiguration{}, err
	}
	return c, nil
}

func (s *API) saveOIDCClientSecret(ctx context.Context, tx pgx.Tx, configID string, hadSecret bool, secret string) (bool, error) {
	var previous []byte
	var err error
	if hadSecret {
		previous, err = s.store.Keys.Read(ctx, tx, s.store.Installation, configID, secrets.OIDCClientSecret)
		if err != nil {
			return false, err
		}
	}
	if !hmac.Equal(previous, []byte(secret)) {
		// Verified identities prove sign-in only with the old credential.
		// Clear that evidence in the same transaction so owner protection
		// requires an independent path until OIDC succeeds again.
		if _, err = tx.Exec(ctx, "UPDATE olp.oidc_identities SET role_claims=NULL WHERE role_claims IS NOT NULL"); err != nil {
			return false, err
		}
	}
	hasSecret := secret != ""
	if hasSecret {
		return true, s.store.Keys.Store(ctx, tx, s.store.Installation, configID, secrets.OIDCClientSecret, []byte(secret), nil)
	}
	_, err = secrets.DeleteByID(ctx, tx, configID)
	return false, err
}

func (s *API) putOIDCConfiguration(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input oidcConfigInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	c, err := normalizeOIDCConfigInput(input)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(s.access, r, access.Change("oidc_configuration", "").Directory().Owners().Authority(), func(tx pgx.Tx, _ authz.Principal) (oidcConfiguration, error) {
		old, err := loadOIDC(r.Context(), tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return oidcConfiguration{}, err
		}
		return old, nil
	}, func(tx pgx.Tx, p authz.Principal, old oidcConfiguration) (httpkit.Reply, access.Event, error) {
		next := c
		if old.ID != "" {
			if err := httpkit.Match(r, old.ETag); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			next.ID = old.ID
			next.HasClientSecret = old.HasClientSecret
		} else {
			next.ID = ids.New()
		}
		next.ETag = ids.New()
		next.UpdatedByEmail = p.Email
		if input.ClientSecret != nil {
			hasSecret, err := s.saveOIDCClientSecret(r.Context(), tx, next.ID, old.HasClientSecret, *input.ClientSecret)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			next.HasClientSecret = hasSecret
		}
		data, err := json.Marshal(next)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = tx.Exec(r.Context(), "INSERT INTO olp.oidc_configuration(singleton,id,document,etag,updated_by) VALUES(true,$1,$2,$3,$4) ON CONFLICT(singleton) DO UPDATE SET document=excluded.document,etag=excluded.etag,updated_by=excluded.updated_by", next.ID, data, next.ETag, p.UserID()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = s.checks.EnsureUsableOwner(r.Context(), tx, s.access.LocalLoginDisabled()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = secrets.DeletePurpose(r.Context(), tx, secrets.OIDCFlow); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Detail(next, next.ETag)
		if old.ID == "" {
			reply.Status = http.StatusCreated
		}
		return reply, access.Event{Action: "oidc.configuration.update", Resource: "oidc_configuration", ID: next.ID}, nil
	})
}
