package kernel

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

// Config bounds the inference surface.
type Config struct {
	Region             string
	MaxInFlight        int
	MaxBodyBytes       int64
	MaxMediaBodyBytes  int64
	MaxResponseBytes   int64
	MaxEventBytes      int64
	TrustedProxies     []netip.Prefix
	CORSAllowedOrigins []string
	InlineMedia        protocols.InlineMediaLimits
	// AdmissionPool, when set, is the process-local inference admission pool
	// the server falls back to for direct handler calls; process composition
	// shares it with the public admission middleware so both bound the same
	// capacity and the metrics endpoint reads one truth.
	AdmissionPool *concurrency.Pool
	// Signer runs the signing hooks of plugin profiles. Without one, a
	// provider whose profile declares signing authorizes no request.
	// Predicates runs the route_predicate hooks of confined plugins that
	// route selectors name. Without it plugin predicates never match.
	Predicates RoutePredicates
	Signer     transport.Signer
	// MaxShadowInFlight bounds the mirrored requests in flight on this
	// gateway; mirrors beyond it are dropped. Zero means the default.
	MaxShadowInFlight int
	// MaxAsyncGuardrailInFlight bounds background output_async guardrail
	// evaluations in flight on this gateway; excess evaluations are dropped.
	// Zero means the default.
	MaxAsyncGuardrailInFlight int
}

// Runtime is the pinned authority, release and credential source.
// *release.Manager implements it; fixtures and tests supply static releases.
type Runtime interface {
	Release() *release.Release
	// RoutingInputs returns current price and performance measurements, or
	// nil when no measurements are available.
	RoutingInputs() *signals.Inputs
	Authenticate(secret string) (*keyauthority.Authority, error)
	// CheckRouteFidelity confirms a strict admission against current publication.
	CheckRouteFidelity(context.Context, routing.Route) error
	// GrantGeneration is the generation of the token currently served.
	GrantGeneration(credentialID string) int64
	// CredentialRefused reports that the upstream refused a credential
	// version's secret, so that a grant beneath the version is refreshed
	// early.
	CredentialRefused(credentialID string, generation int64)
	release.Credentials
}

type Digester interface {
	Digest(secrets.DigestPurpose, string) []byte
}

type BudgetAuthority interface {
	BudgetAuthority(*string) (keyauthority.Authority, error)
}

type TaskAttemptAdmitter interface {
	AdmitTaskCapabilityAttempt(context.Context, keyauthority.Authority, string, string, string, *string, string) error
}

type ResourceStores struct {
	Resources *resources.Store
	Contracts *resources.ContractStore
	Retained  *resources.RetainedStore
	Batches   *batches.Store
	Resolver  *resources.Resolver
}

func (stores ResourceStores) completion() events.CompletionStore {
	if stores.Contracts.Encrypted() {
		return stores.Contracts
	}
	if stores.Retained != nil {
		return stores.Retained
	}
	return nil
}

type Options struct {
	Workflows                   workflow.Services
	Now                         func() time.Time
	ObserveOverlap              func(string, keyauthority.SecretOverlap, time.Time)
	Egress                      *egress.Policy
	Getenv                      func(string) string
	Log                         *slog.Logger
	Cache                       *respcache.Service
	GuardrailPlugins            guardeval.PluginHost
	Guardrails                  func(guardrails.Caller) guardrails.Evaluator
	Runtime                     Runtime
	Digester                    Digester
	BudgetAuthority             BudgetAuthority
	TaskAttemptAdmitter         TaskAttemptAdmitter
	TaskCapabilityAuthenticator consumer.TaskCapabilityAuthenticator
	DelegationReauthenticator   DelegationReauthenticator
	Sink                        events.Sink
	Admission                   *quota.Admission
	Debits                      *workflow.Ledger
	Stores                      ResourceStores
	Capture                     *capture.Manager
	Business                    *telemetry.BusinessMetrics
}

func (o Options) clock() func() time.Time {
	if o.Now != nil {
		return o.Now
	}
	return time.Now
}

type Assembly struct {
	Services  *Services
	Settle    *Settlement
	Plan      *Planner
	Entry     *Admission
	Sessions  *Sessions
	Execute   *Executor
	Retained  *Retained
	Inference *Inference
}

type Services struct {
	Business    *telemetry.BusinessMetrics
	Digester    Digester
	Sink        events.Sink
	Admission   *quota.Admission
	Egress      *egress.Policy
	Log         *slog.Logger
	Now         func() time.Time
	Runtime     Runtime
	auth        *transport.Auth
	client      *http.Client
	connections *egress.ConnectionClientCache
	health      *health.Coordinator
	shadows     *shadowing
	asyncGuards *asyncGuardrails
	cacheWrites *respcache.Service
}

// DrainCacheWrites stops best-effort cache intake and waits for active writes.
func (s *Services) DrainCacheWrites(ctx context.Context) error {
	return s.cacheWrites.Drain(ctx)
}

const UpstreamHeaderTimeout = 5 * time.Minute

func New(deps Options, cfg Config) Assembly {
	policy, log := deps.Egress, deps.Log
	config := normalizedConfig(cfg)
	pool := inferencePool(config)

	auth := transport.NewSigningAuth(policy, deps.Getenv, config.Signer)
	// The tokenizers parse their rank tables on first use, which would land on
	// the first request that needs one. A table that cannot be read leaves its
	// family on the heuristic, which says so in every estimate it makes.
	if err := estimate.Preload(); err != nil {
		log.Warn("tokenizer unavailable; its models are estimated by the four-characters-per-token rule", "error", err.Error())
	}
	sink := configuredSink(deps.Sink, log)
	stores, now := deps.Stores, deps.clock()
	tracker := health.New(now, deps.Runtime, deps.Admission.Fleet(), log)
	tracker.SetPolicyResolver(func(providerID string) routing.HealthPolicy {
		if deps.Runtime == nil {
			return routing.DefaultHealthPolicy()
		}
		current := deps.Runtime.Release()
		if current == nil || current.Snapshot() == nil {
			return routing.DefaultHealthPolicy()
		}
		return current.Snapshot().EffectiveHealthPolicy(providerID)
	})
	gate := ingress.NewGate(deps.Runtime, pool, config.TrustedProxies, config.MaxBodyBytes, now)
	references := refs.New(stores.Resources, stores.Contracts, stores.Retained, deps.Admission, now, log, config.MaxResponseBytes, config.MaxEventBytes)
	flow := &workflow.Engine{
		MaxBodyBytes: config.MaxBodyBytes, MaxEventBytes: config.MaxEventBytes, MaxResponseBytes: config.MaxResponseBytes,
		Services: deps.Workflows, Ledger: deps.Debits, Admission: deps.Admission, Log: log, Now: now,
	}
	shadows := newShadowing(config.MaxShadowInFlight)
	asyncGuards := newAsyncGuardrails(config.MaxAsyncGuardrailInFlight)
	responseCache := deps.Cache.WithBackgroundWrites(log, deps.Business)
	services := &Services{
		cacheWrites: responseCache,
		Digester:    deps.Digester, Sink: sink, Business: deps.Business,
		Admission: deps.Admission, Egress: policy, Log: log, Now: now, Runtime: deps.Runtime,
		auth: auth, client: policy.Client(UpstreamHeaderTimeout), connections: egress.NewConnectionClientCache(128),
		health: tracker, shadows: shadows, asyncGuards: asyncGuards,
	}
	settle := &Settlement{
		Log: log, Now: now, Refs: references, Runtime: deps.Runtime, business: deps.Business, cache: responseCache,
		recorder: events.NewRecorder(sink, deps.Business, stores.completion(), log), health: tracker,
	}
	plan := &Planner{
		Admission: deps.Admission, Config: config, Now: now, Runtime: deps.Runtime,
		health: tracker, flow: flow,
	}
	entry := &Admission{
		Quota: deps.Admission, Config: config, Gate: gate, Now: now, Runtime: deps.Runtime,
		budgetAuthority: deps.BudgetAuthority, observeOverlap: deps.ObserveOverlap,
		plan: plan, settle: settle,
	}
	sessions := &Sessions{
		Egress: policy, Now: now, Runtime: deps.Runtime, delegationAuth: deps.DelegationReauthenticator,
		taskAuth: deps.TaskCapabilityAuthenticator,
		plan:     plan, settle: settle, services: services, health: tracker, flow: flow,
	}
	executor := &Executor{
		Admission: deps.Admission, Config: config, Log: log, Now: now, Refs: references, Runtime: deps.Runtime,
		taskAttempts: deps.TaskAttemptAdmitter,
		plan:         plan, settle: settle, services: services, sessions: sessions, health: tracker, flow: flow,
	}
	retained := &Retained{
		Admission: deps.Admission, Egress: policy, Now: now, Runtime: deps.Runtime,
		Pins: pinned.New(stores.Resources, stores.Contracts, stores.Batches, stores.Resolver, deps.Digester, log, now, config.MaxResponseBytes),
		plan: plan, settle: settle, services: services, executor: executor, health: tracker,
	}
	inference := &Inference{
		Admission: deps.Admission, Config: config, Gate: gate, Log: log, Now: now, Refs: references, Runtime: deps.Runtime,
		capture: deps.Capture, guards: guardeval.NewBinder(policy, deps.GuardrailPlugins, deps.Guardrails),
		entry: entry, plan: plan, settle: settle, services: services, sessions: sessions, executor: executor,
		retained: retained, flow: flow, shadows: shadows, asyncGuards: asyncGuards,
	}
	// Planning can itself require inference for classifiers and model guardrails.
	plan.inference = inference
	return Assembly{
		Entry: entry, Plan: plan, Execute: executor, Settle: settle, Retained: retained,
		Sessions: sessions, Inference: inference, Services: services,
	}
}

func (s *Services) RunFleetHealth(ctx context.Context) { s.health.Run(ctx) }

// OpenCircuits counts provider circuits currently open or half-open.
func (s *Services) OpenCircuits() int64 { return s.health.OpenCircuits() }

// Auth returns the configured provider authenticator for standalone surfaces.
func (s *Services) Auth() *transport.Auth { return s.auth }

func (s *Services) LimiterCounts() (failOpen, daily, weekly, monthly int64) {
	admission := s.Admission
	if admission == nil {
		return 0, 0, 0, 0
	}
	return admission.FailOpenTotal(), admission.BudgetRejections(limits.DimensionDailyCost), admission.BudgetRejections(limits.DimensionWeeklyCost), admission.BudgetRejections(limits.DimensionMonthlyCost)
}

func (s *Services) BudgetThrottleCounts() (daily, weekly, monthly, total int64) {
	admission := s.Admission
	if admission == nil {
		return 0, 0, 0, 0
	}
	return admission.BudgetThrottles(limits.DimensionDailyCost), admission.BudgetThrottles(limits.DimensionWeeklyCost), admission.BudgetThrottles(limits.DimensionMonthlyCost), admission.BudgetThrottles(limits.DimensionTotalCost)
}

func (s *Inference) InlineMediaLimits() protocols.InlineMediaLimits {
	if s == nil {
		return normalizedInlineMedia(protocols.InlineMediaLimits{})
	}
	return s.Config.InlineMedia
}

func normalizedConfig(cfg Config) Config {
	return Config{
		Region: cfg.Region, MaxInFlight: cfg.MaxInFlight, MaxBodyBytes: cfg.MaxBodyBytes,
		MaxMediaBodyBytes: positiveOrDefault(cfg.MaxMediaBodyBytes, 64<<20), MaxResponseBytes: cfg.MaxResponseBytes, MaxEventBytes: cfg.MaxEventBytes,
		TrustedProxies: slices.Clone(cfg.TrustedProxies), CORSAllowedOrigins: slices.Clone(cfg.CORSAllowedOrigins),
		InlineMedia: normalizedInlineMedia(cfg.InlineMedia), AdmissionPool: cfg.AdmissionPool, Predicates: cfg.Predicates, Signer: cfg.Signer,
		MaxShadowInFlight: cfg.MaxShadowInFlight, MaxAsyncGuardrailInFlight: cfg.MaxAsyncGuardrailInFlight,
	}
}

func positiveOrDefault(value, fallback int64) int64 {
	if value > 0 {
		return value
	}
	return fallback
}

func normalizedInlineMedia(value protocols.InlineMediaLimits) protocols.InlineMediaLimits {
	if value.Items != 0 {
		return value
	}
	return protocols.InlineMediaLimits{Items: 32, ItemBytes: 10 << 20, TotalBytes: 20 << 20}
}

func inferencePool(cfg Config) *concurrency.Pool {
	if cfg.AdmissionPool != nil {
		return cfg.AdmissionPool
	}
	return concurrency.NewPool(max(cfg.MaxInFlight, 1))
}

func configuredSink(sink events.Sink, log *slog.Logger) events.Sink {
	if sink != nil {
		return sink
	}
	return events.LogSink{Log: log}
}
