package identity

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type Config struct {
	MFA                         LocalMFA
	OwnerCheck                  OwnerCheck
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
		dummyHash: secrets.DummyPasswordHash(),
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
	store secrets.SecretStore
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
	sessions                    *Sessions
	mfa                         LocalMFA
	ownerCheck                  OwnerCheck
}

type Sessions struct {
	access    *access.Server
	secrets   serviceSecrets
	passwords *passwordGate
}

type LocalMFA interface {
	LocalSession(*http.Request, pgx.Tx, string) (httpkit.Reply, error)
	ReauthenticationChallenge(*http.Request, pgx.Tx, authz.Principal, string, string) (httpkit.Reply, error)
}

type Server struct {
	accounts *accountService
	sessions *Sessions
}

func NewSessions(server *access.Server, store secrets.SecretStore, auth *secrets.AuthKey) *Sessions {
	return &Sessions{access: server, secrets: serviceSecrets{store: store, auth: auth}, passwords: newPasswordGate()}
}

func New(sessions *Sessions, cfg Config) *Server {
	bootstrap := cfg.Bootstrap
	if bootstrap == nil {
		bootstrap = func() (string, bool) { return "", false }
	}
	accounts := &accountService{
		access:                      sessions.access,
		secrets:                     sessions.secrets,
		bootstrap:                   bootstrap,
		seedSettings:                cfg.SeedSettings,
		managementNetworkRestricted: cfg.ManagementNetworkRestricted,
		responseCacheConfigured:     cfg.ResponseCacheConfigured,
		passwords:                   sessions.passwords,
		sessions:                    sessions,
		ownerCheck:                  cfg.OwnerCheck,
		mfa:                         cfg.MFA,
	}
	return &Server{
		accounts: accounts,
		sessions: sessions,
	}
}

func (s *Server) Register(mux *http.ServeMux) {
	s.sessions.register(mux)
	s.accounts.register(mux)
}
