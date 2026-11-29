package codeforward

import (
	"context"
	"log/slog"
	"time"

	"github.com/tyk-swe/olp/internal/codemode/codecloak"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/usage/routinginputs"
)

const defaultTransportPoolCapacity = 256

type Runtime interface {
	Release() *release.Release
	RoutingInputs() *routinginputs.Inputs
	release.Credentials
	CredentialRefused(credentialID string, generation int64)
}

type Services struct {
	Ledger       Ledger
	Authorizer   Authorizer
	Research     ResearchLedger
	ResearchAuth ResearchAuthorizer
}

type Dependencies struct {
	Services
	Runtime       Runtime
	Sink          events.Sink
	Admission     *quota.Admission
	Gate          *ingress.Gate
	Egress        *egress.Policy
	Auth          *connectors.Auth
	Log           *slog.Logger
	Now           func() time.Time
	MaxBodyBytes  int64
	HeaderTimeout time.Duration
}

type Forwarder struct {
	ledger        Ledger
	status        StatusReader
	admitter      Admitter
	observer      Observer
	paidLedger    PaidLedger
	authorizer    Authorizer
	research      ResearchLedger
	researchAuth  ResearchAuthorizer
	runtime       Runtime
	sink          events.Sink
	admission     *quota.Admission
	gate          *ingress.Gate
	egress        *egress.Policy
	pool          *egress.ScopedTransportPool
	cloak         *codecloak.Engine
	auth          *connectors.Auth
	log           *slog.Logger
	now           func() time.Time
	retrySleep    func(context.Context, time.Duration) error
	maxBody       int64
	headerTimeout time.Duration
}

func resolveServices(services Services) Services {
	research := services.Research
	if research == nil {
		research, _ = services.Ledger.(ResearchLedger)
	}
	researchAuth := services.ResearchAuth
	if researchAuth == nil {
		researchAuth, _ = services.Authorizer.(ResearchAuthorizer)
	}
	return Services{
		Ledger:       services.Ledger,
		Authorizer:   services.Authorizer,
		Research:     research,
		ResearchAuth: researchAuth,
	}
}

func New(deps Dependencies) *Forwarder {
	services := resolveServices(deps.Services)
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	cloak := codecloak.NewEngine()
	cloak.Now = now
	var pool *egress.ScopedTransportPool
	if deps.Egress != nil {
		pool = egress.NewScopedTransportPool(*deps.Egress, defaultTransportPoolCapacity)
	}
	return &Forwarder{
		ledger: services.Ledger, status: services.Ledger, admitter: services.Ledger, observer: services.Ledger, paidLedger: services.Ledger,
		authorizer: services.Authorizer, research: services.Research, researchAuth: services.ResearchAuth,
		runtime: deps.Runtime, sink: deps.Sink, admission: deps.Admission, gate: deps.Gate, egress: deps.Egress,
		pool: pool, cloak: cloak, auth: deps.Auth, log: deps.Log, now: now, retrySleep: sleepWithContext,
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
	return codecloak.NewEngine()
}

func (f *Forwarder) statusReader() StatusReader {
	if f.status != nil {
		return f.status
	}
	return f.ledger
}

func (f *Forwarder) ledgerAdmitter() Admitter {
	if f.admitter != nil {
		return f.admitter
	}
	return f.ledger
}

func (f *Forwarder) ledgerObserver() Observer {
	if f.observer != nil {
		return f.observer
	}
	return f.ledger
}

func (f *Forwarder) ledgerPaid() PaidLedger {
	if f.paidLedger != nil {
		return f.paidLedger
	}
	return f.ledger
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
