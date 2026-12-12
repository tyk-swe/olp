package kernel

import (
	"cmp"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/transport"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/operations/tokenization/estimate"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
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
	Now                         func() time.Time
	ObserveOverlap              func(string, keyauthority.SecretOverlap, time.Time)
	Egress                      *egress.Policy
	Getenv                      func(string) string
	Log                         *slog.Logger
	Cache                       *respcache.Service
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

type Server struct {
	*Core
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
}

type Settlement struct {
	Log      *slog.Logger
	Now      func() time.Time
	Refs     *refs.Service
	Runtime  Runtime
	business *telemetry.BusinessMetrics
	cache    *respcache.Service
	health   *health.Coordinator
	recorder *events.Recorder
}

type Planner struct {
	Admission      *quota.Admission
	Config         Config
	Now            func() time.Time
	Runtime        Runtime
	flow           *workflow.Engine
	health         *health.Coordinator
	bindGuardrails func(context.Context, *Call) *fault.Error
	pinAttempts    func(context.Context, *Call) *fault.Error
	evaluator      func(context.Context, *Call, *routing.Features) func(routing.Selector) routing.PredicateResult
}

type Admission struct {
	Admission       *quota.Admission
	Config          Config
	Gate            *ingress.Gate
	Now             func() time.Time
	Runtime         Runtime
	budgetAuthority BudgetAuthority
	counted         func(estimate.Family)
	observeOverlap  func(string, keyauthority.SecretOverlap, time.Time)
	settle          *Settlement
	plan            *Planner
}

type Sessions struct {
	Egress         *egress.Policy
	Now            func() time.Time
	Runtime        Runtime
	auth           *transport.Auth
	delegationAuth DelegationReauthenticator
	flow           *workflow.Engine
	health         *health.Coordinator
	taskAuth       consumer.TaskCapabilityAuthenticator
	settle         *Settlement
	plan           *Planner
	services       *Services
}

type Executor struct {
	Admission    *quota.Admission
	Config       Config
	Log          *slog.Logger
	Now          func() time.Time
	Refs         *refs.Service
	Runtime      Runtime
	flow         *workflow.Engine
	health       *health.Coordinator
	taskAttempts TaskAttemptAdmitter
	settle       *Settlement
	plan         *Planner
	services     *Services
	sessions     *Sessions
}

type Retained struct {
	Admission *quota.Admission
	Egress    *egress.Policy
	Now       func() time.Time
	Pins      *pinned.Service
	Runtime   Runtime
	health    *health.Coordinator
	settle    *Settlement
	executor  *Executor
	plan      *Planner
	services  *Services
}

type Inference struct {
	Admission *quota.Admission
	Config    Config
	Gate      *ingress.Gate
	Log       *slog.Logger
	Now       func() time.Time
	Refs      *refs.Service
	Runtime   Runtime
	capture   *capture.Manager
	flow      *workflow.Engine
	guards    *guardeval.Binder
	shadows   *shadowing
	entry     *Admission
	settle    *Settlement
	executor  *Executor
	plan      *Planner
	retained  *Retained
	services  *Services
	sessions  *Sessions
}

type Core struct {
	Runtime         Runtime
	Admission       *quota.Admission
	Sink            events.Sink
	Digester        Digester
	cache           *respcache.Service
	observeOverlap  func(string, keyauthority.SecretOverlap, time.Time)
	budgetAuthority BudgetAuthority
	taskAttempts    TaskAttemptAdmitter
	taskAuth        consumer.TaskCapabilityAuthenticator
	delegationAuth  DelegationReauthenticator
	debits          *workflow.Ledger
	capture         *capture.Manager
	business        *telemetry.BusinessMetrics
	recorder        *events.Recorder
	Refs            *refs.Service
	Pins            *pinned.Service
	guards          *guardeval.Binder

	Log         *slog.Logger
	Config      Config
	Egress      *egress.Policy
	client      *http.Client
	connections *egress.ConnectionClientCache
	auth        *transport.Auth
	Gate        *ingress.Gate
	health      *health.Coordinator
	shadows     *shadowing
	Now         func() time.Time
	counted     func(estimate.Family)
}

const UpstreamHeaderTimeout = 5 * time.Minute

func New(deps Options, cfg Config) *Server {
	return NewCore(deps, cfg).Server(workflow.Services{})
}

func NewCore(deps Options, cfg Config) *Core {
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
	plugins, _ := config.Predicates.(guardeval.PluginHost)
	return &Core{
		guards:          guardeval.NewBinder(policy, plugins, deps.Guardrails),
		recorder:        events.NewRecorder(sink, deps.Business, stores.completion(), log),
		Pins:            pinned.New(stores.Resources, stores.Contracts, stores.Batches, stores.Resolver, deps.Digester, log, now, config.MaxResponseBytes),
		Refs:            refs.New(stores.Resources, stores.Contracts, stores.Retained, deps.Admission, now, log, config.MaxResponseBytes, config.MaxEventBytes),
		health:          health.New(now, deps.Runtime, deps.Admission.Fleet(), log),
		Log:             log,
		Config:          config,
		Egress:          policy,
		client:          policy.Client(UpstreamHeaderTimeout),
		connections:     egress.NewConnectionClientCache(128),
		auth:            auth,
		Gate:            ingress.NewGate(deps.Runtime, pool, config.TrustedProxies, config.MaxBodyBytes, now),
		shadows:         newShadowing(config.MaxShadowInFlight),
		Now:             now,
		Runtime:         deps.Runtime,
		Admission:       deps.Admission,
		Sink:            sink,
		Digester:        deps.Digester,
		cache:           deps.Cache,
		observeOverlap:  deps.ObserveOverlap,
		budgetAuthority: deps.BudgetAuthority,
		taskAttempts:    deps.TaskAttemptAdmitter,
		taskAuth:        deps.TaskCapabilityAuthenticator,
		delegationAuth:  deps.DelegationReauthenticator,
		debits:          deps.Debits,
		capture:         deps.Capture,
		business:        deps.Business,
	}
}

func (s *Services) RunFleetHealth(ctx context.Context) { s.health.Run(ctx) }

// OpenCircuits counts provider circuits currently open or half-open.
func (s *Services) OpenCircuits() int64 { return s.health.OpenCircuits() }

// Auth returns the configured provider authenticator for standalone surfaces.
func (s *Services) Auth() *transport.Auth { return s.auth }

func (c *Core) Server(workflows workflow.Services) *Server {
	if c == nil {
		return nil
	}
	flow := &workflow.Engine{
		MaxBodyBytes: c.Config.MaxBodyBytes, MaxEventBytes: c.Config.MaxEventBytes, MaxResponseBytes: c.Config.MaxResponseBytes,
		Services: workflows, Ledger: c.debits, Admission: c.Admission,
		Log: c.Log, Now: c.Now,
	}
	services := &Services{Admission: c.Admission, Egress: c.Egress, Log: c.Log, Now: c.Now, Runtime: c.Runtime, auth: c.auth, client: c.client, connections: c.connections, health: c.health, shadows: c.shadows}
	settle := &Settlement{Log: c.Log, Now: c.Now, Refs: c.Refs, Runtime: c.Runtime, business: c.business, cache: c.cache, health: c.health, recorder: c.recorder}
	plan := &Planner{Admission: c.Admission, Config: c.Config, Now: c.Now, Runtime: c.Runtime, flow: flow, health: c.health}
	entry := &Admission{Admission: c.Admission, Config: c.Config, Gate: c.Gate, Now: c.Now, Runtime: c.Runtime, budgetAuthority: c.budgetAuthority, counted: c.counted, observeOverlap: c.observeOverlap, settle: settle, plan: plan}
	sessions := &Sessions{Egress: c.Egress, Now: c.Now, Runtime: c.Runtime, auth: c.auth, delegationAuth: c.delegationAuth, flow: flow, health: c.health, taskAuth: c.taskAuth, settle: settle, plan: plan, services: services}
	executor := &Executor{Admission: c.Admission, Config: c.Config, Log: c.Log, Now: c.Now, Refs: c.Refs, Runtime: c.Runtime, flow: flow, health: c.health, taskAttempts: c.taskAttempts, settle: settle, plan: plan, services: services, sessions: sessions}
	retained := &Retained{Admission: c.Admission, Egress: c.Egress, Now: c.Now, Pins: c.Pins, Runtime: c.Runtime, health: c.health, settle: settle, executor: executor, plan: plan, services: services}
	inference := &Inference{Admission: c.Admission, Config: c.Config, Gate: c.Gate, Log: c.Log, Now: c.Now, Refs: c.Refs, Runtime: c.Runtime, capture: c.capture, flow: flow, guards: c.guards, shadows: c.shadows, entry: entry, settle: settle, executor: executor, plan: plan, retained: retained, services: services, sessions: sessions}
	plan.bindGuardrails = inference.bindGuardrails
	plan.pinAttempts = inference.pinAttempts
	plan.evaluator = inference.evaluator
	return &Server{Core: c, Settle: settle, Entry: entry, Plan: plan, Execute: executor, Inference: inference, Retained: retained, Sessions: sessions, Services: services}
}

func (s *Admission) BeginRelease(w http.ResponseWriter, r *http.Request) *release.Release {
	return s.begin(w, r).release
}

func (s *Inference) WorkflowCapability(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, surface string) *routing.WorkflowCapability {
	return workflow.DescribeReachable(ctx, s.flow.Tools, authority, rel, route, surface, s.flow.Ready(), s.Now())
}

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// request carries per-request identity shared by handlers.
type request struct {
	family                      wire.Format
	operation, surface, ingress string
	permit                      *concurrency.Permit
	delegationAssertion         string
	guardrailMetadata           bool
	cacheDirectives             string
	id                          string
	durableID                   string
	clientIP                    string
	startedAt                   time.Time
	release                     *release.Release
	// trace is the request's observability span; a no-op when tracing is off.
	trace *telemetry.RequestTrace
	// counted, when set, hears each time the request's prompt is counted for a
	// model family. Tests use it to see that a family is counted once.
	counted func(estimate.Family)
}

func (r request) identify(family wire.Format, operation, surface, ingress string) request {
	identity := r
	identity.family = family
	identity.operation = cmp.Or(operation, family.Operation())
	identity.surface = cmp.Or(surface, family.Surface())
	identity.ingress = cmp.Or(ingress, identity.surface)
	return identity
}

// accountingID is the identity durable records are stored under: the request
// id when this gateway minted it, and a fresh one when the caller named it.
func (r *request) accountingID() string {
	return cmp.Or(r.durableID, r.id)
}

type incoming struct {
	request
	body             *ingress.MeasuredBody
	callerCredential *callerCredential
}

func (s *Admission) mintedRequest(clientIP string, release *release.Release) incoming {
	return incoming{request: request{id: ids.New(), clientIP: clientIP, startedAt: s.Now(), release: release}}
}

// begin assigns the request identity, pins the release, and sets the
// headers every inference response carries.
func (s *Admission) begin(w http.ResponseWriter, r *http.Request) incoming {
	durableID := telemetry.RequestID(r.Context())
	id := r.Header.Get("X-Request-Id")
	if !requestIDPattern.MatchString(id) {
		id = durableID
	}
	h := w.Header()
	h.Set("X-Request-Id", id)
	fault.SetSurfaceRequestID(h, r, id)
	h.Set("Cache-Control", "no-store")
	s.cors(w, r)
	release := s.Runtime.Release()
	var measured *ingress.MeasuredBody
	if release != nil && release.Snapshot().HasBodyLimits() && r.Body != nil && r.Body != http.NoBody {
		measured = &ingress.MeasuredBody{ReadCloser: r.Body, Declared: r.ContentLength}
		r.Body = measured
	}
	return incoming{
		request: request{
			id: id, durableID: durableID, clientIP: consumer.ClientIP(r, s.Config.TrustedProxies),
			startedAt: s.Now(), release: release, trace: telemetry.RequestFromContext(r.Context()), counted: s.counted,
			permit: concurrency.PermitFromContext(r.Context()), delegationAssertion: strings.TrimSpace(r.Header.Get("X-OLP-Agent-Identity")),
			cacheDirectives: strings.Join(r.Header.Values("X-OLP-Cache"), ","), guardrailMetadata: r.Header.Get("X-OLP-Guardrails") == "true",
		},
		callerCredential: readCallerCredential(r.Header), body: measured,
	}
}

func (s *Admission) BrowserOriginAllowed(r *http.Request) bool {
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return true
	}
	if len(values) != 1 {
		return false
	}
	return slices.Contains(s.Config.CORSAllowedOrigins, values[0]) || ingress.SameOrigin(r, values[0]) && values[0] == s.GatewayOrigin(r)
}

// cors permits browser SDK clients only from explicitly configured origins.
func (s *Admission) cors(w http.ResponseWriter, r *http.Request) {
	if !slices.Contains(s.Config.CORSAllowedOrigins, r.Header.Get("Origin")) {
		return
	}
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
	h.Add("Vary", "Origin")
	h.Set("Access-Control-Expose-Headers", fault.ExposedHeaders(r))
}

func (s *Admission) Preflight(w http.ResponseWriter, r *http.Request) {
	s.cors(w, r)
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Authorization, Idempotency-Key, X-Api-Key, X-Goog-Api-Key, X-Goog-Api-Client, X-Goog-Upload-Protocol, X-Goog-Upload-Command, X-Goog-Upload-Header-Content-Length, X-Goog-Upload-Header-Content-Type, X-Goog-Upload-Offset, Anthropic-Version, Anthropic-Beta, Anthropic-Dangerous-Direct-Browser-Access, Content-Type, X-Request-Id, X-OLP-Routing, X-OLP-Cache, OpenAI-Organization, OpenAI-Project, OpenAI-Beta, X-OLP-API-Key, X-OLP-Client-Contract, X-OLP-Route, X-OLP-Attribution, X-OLP-Guardrails, X-OLP-End-User, X-OLP-Provider-Credential, X-OLP-Continuation, X-OLP-Continuation-Handle, X-OLP-Submission-ID, X-OLP-Delegating-Key, X-OLP-Delegation-Consent, X-OLP-Agent-Identity, X-Stainless-Lang, X-Stainless-Package-Version, X-Stainless-OS, X-Stainless-Arch, X-Stainless-Runtime, X-Stainless-Runtime-Version, X-Stainless-Retry-Count, X-Stainless-Timeout, X-Stainless-Helper-Method")
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Admission) Unknown(w http.ResponseWriter, r *http.Request) {
	s.begin(w, r)
	fault.WriteError(w, fault.NotFoundError("not_found", "Unknown endpoint "+r.Method+" "+r.URL.Path+"."))
}

func (s *Admission) UnknownSurface(w http.ResponseWriter, r *http.Request) {
	s.begin(w, r)
	fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown endpoint."), fault.RequestSurface(r))
}

func (s *Admission) GatewayOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else {
		remote, _, err := net.SplitHostPort(r.RemoteAddr)
		addr, parseErr := netip.ParseAddr(remote)
		trusted := false
		if err == nil && parseErr == nil {
			for _, prefix := range s.Config.TrustedProxies {
				if prefix.Contains(addr.Unmap()) {
					trusted = true
					break
				}
			}
		}
		if trusted && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
	}
	return scheme + "://" + r.Host
}

func (s *Services) LimiterCounts() (failOpen, daily, weekly, monthly int64) {
	admission := s.Admission
	if admission == nil {
		return 0, 0, 0, 0
	}
	return admission.FailOpenTotal(), admission.BudgetRejections(limits.DimensionDailyCost), admission.BudgetRejections(limits.DimensionWeeklyCost), admission.BudgetRejections(limits.DimensionMonthlyCost)
}
