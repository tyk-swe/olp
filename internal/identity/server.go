package identity

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type Config struct {
	Secrets                     access.SecretStore
	Auth                        *secrets.AuthKey
	Bootstrap                   func() (string, bool)
	SeedSettings                func(context.Context, pgx.Tx, string) error
	ManagementNetworkRestricted bool
	ResponseCacheConfigured     bool
}

type passwordGate struct {
	slots     chan struct{}
	dummyHash string
}

func newPasswordGate() *passwordGate {
	return &passwordGate{
		slots:     make(chan struct{}, 4),
		dummyHash: secrets.HashPassword(secrets.Token()),
	}
}

func (g *passwordGate) run(r *http.Request, work func()) error {
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
		work()
		return r.Context().Err()
	default:
		return problem.Fail(429, "authentication_busy", "Authentication is busy. Try again shortly.")
	}
}

type serviceSecrets struct {
	store access.SecretStore
	auth  *secrets.AuthKey
}

type accountService struct {
	access                      *access.Server
	secrets                     serviceSecrets
	bootstrap                   func() (string, bool)
	seedSettings                func(context.Context, pgx.Tx, string) error
	managementNetworkRestricted bool
	responseCacheConfigured     bool
	passwords                   *passwordGate
	sessions                    *sessionService
	mfa                         *mfaService
}

type sessionService struct {
	access    *access.Server
	secrets   serviceSecrets
	passwords *passwordGate
}

type mfaService struct {
	access   *access.Server
	secrets  serviceSecrets
	sessions *sessionService
}

type oidcService struct {
	access   *access.Server
	secrets  serviceSecrets
	sessions *sessionService
}

type samlService struct {
	access   *access.Server
	secrets  serviceSecrets
	sessions *sessionService
}

type scimService struct {
	access  *access.Server
	secrets serviceSecrets
}

type Server struct {
	accounts *accountService
	sessions *sessionService
	mfa      *mfaService
	oidc     *oidcService
	saml     *samlService
	scim     *scimService
}

func New(server *access.Server, cfg Config) *Server {
	bootstrap := cfg.Bootstrap
	if bootstrap == nil {
		bootstrap = func() (string, bool) { return "", false }
	}
	passwords := newPasswordGate()
	security := serviceSecrets{store: cfg.Secrets, auth: cfg.Auth}
	sessions := &sessionService{access: server, secrets: security, passwords: passwords}
	mfa := &mfaService{access: server, secrets: security, sessions: sessions}
	oidc := &oidcService{access: server, secrets: security, sessions: sessions}
	saml := &samlService{access: server, secrets: security, sessions: sessions}
	scim := &scimService{access: server, secrets: security}
	accounts := &accountService{
		access:                      server,
		secrets:                     security,
		bootstrap:                   bootstrap,
		seedSettings:                cfg.SeedSettings,
		managementNetworkRestricted: cfg.ManagementNetworkRestricted,
		responseCacheConfigured:     cfg.ResponseCacheConfigured,
		passwords:                   passwords,
		sessions:                    sessions,
		mfa:                         mfa,
	}
	return &Server{
		accounts: accounts,
		sessions: sessions,
		mfa:      mfa,
		oidc:     oidc,
		saml:     saml,
		scim:     scim,
	}
}

func (s *Server) Register(mux *http.ServeMux) {
	s.scim.register(mux)
	s.saml.register(mux)
	s.oidc.register(mux)
	s.mfa.register(mux)
	s.sessions.register(mux)
	s.accounts.register(mux)
}
