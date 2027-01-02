package code

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	codemode "github.com/tyk-swe/olp/internal/code"
	codecloak "github.com/tyk-swe/olp/internal/code/cloak"
	codepacing "github.com/tyk-swe/olp/internal/code/pacing"
	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/gateway/code/internal/requestpolicy"
	"github.com/tyk-swe/olp/internal/gateway/code/research"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

const defaultTransportPoolCapacity = 256

type Runtime interface {
	Release() *release.Release
	RoutingInputs() *signals.Inputs
	release.Credentials
	CredentialRefused(credentialID string, generation int64)
}

type Services struct {
	Runner        Runner
	Ledger        Ledger
	Authorizer    Authorizer
	Research      research.Ledger
	ResearchAuth  research.Authorizer
	CodexPacer    *codepacing.CodexPacer
	TransportPool *egress.ScopedTransportPool
}

type Dependencies struct {
	Digester reasoning.Digester
	Business *telemetry.BusinessMetrics
	Services
	Runtime       Runtime
	Sink          events.Sink
	Admission     *quota.Admission
	Gate          *ingress.Gate
	Egress        *egress.Policy
	Auth          *transport.Auth
	Log           *slog.Logger
	Now           func() time.Time
	MaxBodyBytes  int64
	HeaderTimeout time.Duration
}

type Forwarder struct {
	runner          Runner
	digester        reasoning.Digester
	business        *telemetry.BusinessMetrics
	ledger          Ledger
	authorizer      Authorizer
	researchHandler *research.Handler
	runtime         Runtime
	sink            events.Sink
	admission       *quota.Admission
	gate            *ingress.Gate
	egress          *egress.Policy
	pool            *egress.ScopedTransportPool
	cloak           *codecloak.Engine
	betaMetrics     *betaGuardMetrics
	pacer           *codepacing.CodexPacer
	refresh         refreshCoordinator
	auth            *transport.Auth
	log             *slog.Logger
	now             func() time.Time
	retrySleep      func(context.Context, time.Duration) error
	maxBody         int64
	headerTimeout   time.Duration
}

func resolveServices(services Services) Services {
	researchLedger := services.Research
	if researchLedger == nil {
		researchLedger, _ = services.Ledger.(research.Ledger)
	}
	researchAuth := services.ResearchAuth
	if researchAuth == nil {
		researchAuth, _ = services.Authorizer.(research.Authorizer)
	}
	return Services{
		Runner:        services.Runner,
		Ledger:        services.Ledger,
		Authorizer:    services.Authorizer,
		Research:      researchLedger,
		ResearchAuth:  researchAuth,
		CodexPacer:    services.CodexPacer,
		TransportPool: services.TransportPool,
	}
}

func New(deps Dependencies) *Forwarder {
	services := resolveServices(deps.Services)
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	cloak := codecloak.NewEngine(now)
	pool := services.TransportPool
	if pool == nil && deps.Egress != nil {
		pool = egress.NewScopedTransportPool(*deps.Egress, defaultTransportPoolCapacity)
	}
	pacer := services.CodexPacer
	if pacer == nil {
		pacer = codepacing.NewCodexPacer()
	}
	return &Forwarder{
		runner:   services.Runner,
		digester: deps.Digester, business: deps.Business,
		ledger:     services.Ledger,
		authorizer: services.Authorizer,
		researchHandler: research.New(research.Dependencies{
			Ledger: services.Research, Authorizer: services.ResearchAuth,
			Runtime: deps.Runtime, Admission: deps.Admission, Gate: deps.Gate, Egress: deps.Egress,
			Log: deps.Log, Now: now, MaxBodyBytes: deps.MaxBodyBytes, HeaderTimeout: deps.HeaderTimeout,
		}),
		runtime: deps.Runtime, sink: deps.Sink, admission: deps.Admission, gate: deps.Gate, egress: deps.Egress,
		pool: pool, cloak: cloak, betaMetrics: newBetaGuardMetrics(), pacer: pacer, auth: deps.Auth, log: deps.Log, now: now, retrySleep: sleepWithContext,
		maxBody: deps.MaxBodyBytes, headerTimeout: deps.HeaderTimeout,
	}
}

func (f *Forwarder) clock() time.Time {
	if f != nil && f.now != nil {
		return f.now()
	}
	return time.Now()
}

func (f *Forwarder) cloakEngine() *codecloak.Engine {
	if f != nil && f.cloak != nil {
		return f.cloak
	}
	return codecloak.NewEngine(nil)
}

func (f *Forwarder) sleep(ctx context.Context, d time.Duration) error {
	if f != nil && f.retrySleep != nil {
		return f.retrySleep(ctx, d)
	}
	return sleepWithContext(ctx, d)
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (f *Forwarder) codeRefuse(w http.ResponseWriter, r *http.Request, route codemode.Route, keyID, digest string, err error) {
	refusal := requestpolicy.Refusal(err)
	f.recordCodeRefusal(r.Context(), route, keyID, digest, refusal.Code)
	requestpolicy.WriteError(w, r, refusal)
}

func (f *Forwarder) recordCodeRefusal(ctx context.Context, route codemode.Route, keyID, digest, code string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_ = f.ledger.RecordRefusal(ctx, route, keyID, digest, code)
}
