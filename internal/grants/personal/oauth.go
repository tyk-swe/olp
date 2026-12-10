package personal

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/routing"
)

const oauthTimeout = 20 * time.Second

var errOAuth = errors.New("personal authorization could not be completed")

type oauthClient struct {
	config oauth2.Config
	client *http.Client
}

func (s *Store) oauthClient(ctx context.Context, bound Binding, redirect, revisionID string) (oauthClient, error) {
	secret, err := s.entraClientSecret(ctx, bound, revisionID)
	if err != nil {
		return oauthClient{}, err
	}
	return newOAuthClient(s.egress, bound, redirect, secret)
}

func newOAuthClient(policy *egress.Policy, bound Binding, redirect, secret string) (oauthClient, error) {
	if policy == nil {
		return oauthClient{}, errOAuth
	}
	for _, endpoint := range []string{bound.OAuth.AuthorizationEndpoint, bound.OAuth.TokenEndpoint, bound.OAuth.DeviceAuthorizationEndpoint} {
		if endpoint == "" {
			continue
		}
		if _, err := policy.ValidateEndpoint(endpoint); err != nil {
			return oauthClient{}, errOAuth
		}
	}
	return oauthClient{config: oauth2.Config{ClientSecret: secret, ClientID: bound.OAuth.ClientID, RedirectURL: redirect, Scopes: bound.OAuth.Scopes, Endpoint: oauth2.Endpoint{AuthURL: bound.OAuth.AuthorizationEndpoint, TokenURL: bound.OAuth.TokenEndpoint, DeviceAuthURL: bound.OAuth.DeviceAuthorizationEndpoint, AuthStyle: oauth2.AuthStyleInParams}}, client: policy.Client(oauthTimeout)}, nil
}

func (o oauthClient) context(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, o.client)
}

func validToken(token *oauth2.Token) error {
	if token == nil || token.Expiry.IsZero() || !token.Expiry.After(time.Now()) {
		return errOAuth
	}
	if token.TokenType != "Bearer" && token.TokenType != "bearer" {
		return errOAuth
	}
	if err := grants.ValidateTokenMaterial(token.AccessToken, token.RefreshToken, int64(time.Until(token.Expiry)/time.Second)); err != nil {
		return errOAuth
	}
	return nil
}

func (s *Store) verificationURL(bound Binding, raw string) error {
	if s.egress == nil {
		return errOAuth
	}
	target, err := s.egress.ValidateEndpoint(raw)
	if err != nil {
		return errOAuth
	}
	declared, parseErr := url.Parse(bound.OAuth.DeviceAuthorizationEndpoint)
	if parseErr != nil || target.Scheme != declared.Scheme || target.Host != declared.Host {
		return errOAuth
	}
	return nil
}

func OAuthProblem(err error) error {
	if errors.Is(err, errOAuth) {
		return problem.Fail(422, "grant_authorization_failed", "Personal authorization failed. Start a new enrollment.")
	}
	return GrantProblem(err)
}

func GrantProblem(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return problem.Fail(404, "not_found", "The personal grant enrollment was not found.")
	}
	if errors.Is(err, ErrRequired) {
		return problem.Fail(409, "grant_binding_changed", "Start a new enrollment for the server's current OAuth configuration.")
	}
	return err
}

func (s *Store) entraClientSecret(ctx context.Context, bound Binding, revisionID string) (string, error) {
	if bound.OAuth.EntraOBO == nil {
		return "", nil
	}
	if bound.AgentID != "" {
		var draft agent.Draft
		var project string
		if err := s.pool.QueryRow(ctx, `SELECT p.project_id::text,v.definition FROM olp.agent_publications p JOIN olp.agent_publication_revisions v ON v.publication_id=p.id AND v.id=COALESCE(NULLIF($2,'')::uuid,p.latest_revision_id) WHERE p.id=$1 AND p.kind='agent'`, bound.AgentID, revisionID).Scan(&project, &draft); err != nil || draft.Agent == nil || draft.Agent.OAuth == nil || draft.Agent.CredentialID == nil {
			return "", ErrRequired
		}
		if agentBinding(bound.AgentID, project, *draft.Agent, bound.Identity).Digest() != bound.Digest() {
			return "", ErrRequired
		}
		var allowed bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.agent_credentials WHERE id=$1 AND project_id=$2 AND entra_client)`, *draft.Agent.CredentialID, project).Scan(&allowed); err != nil || !allowed {
			return "", ErrRequired
		}
		material, err := s.keys.Read(ctx, s.pool, s.installation, *draft.Agent.CredentialID, secrets.AgentCredential)
		if err != nil {
			return "", ErrRequired
		}
		defer clear(material)
		return string(material), nil
	}
	var id string
	var config routing.MCPOAuth
	if err := s.pool.QueryRow(ctx, "SELECT s.entra_client_secret_id::text,v.oauth FROM olp.mcp_servers s JOIN olp.mcp_server_revisions v ON v.id=s.latest_revision_id WHERE s.id=$1 AND s.project_id=$2 AND s.enabled AND s.retired_at IS NULL", bound.ServerID, bound.ProjectID).Scan(&id, &config); err != nil {
		return "", ErrRequired
	}
	if binding(bound.ServerID, bound.ProjectID, bound.Endpoint, config, bound.Identity).Digest() != bound.Digest() {
		return "", ErrRequired
	}
	material, err := s.keys.Read(ctx, s.pool, s.installation, id, secrets.MCPEntraClient)
	if err != nil {
		return "", ErrRequired
	}
	defer clear(material)
	return string(material), nil
}
