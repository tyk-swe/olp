package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/agents/a2a"
	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	codesessions "github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/code"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/logs"
	"github.com/tyk-swe/olp/internal/gateway/probes"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/gateway/surface/media"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/grants/personal"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/mcp/accounting"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/mcp/sessions"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/observability"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/delivery"
)

// metadataBuffer is how many request metadata events one producer replica may
// hold while the stream writer catches up. Beyond it events are dropped and
// counted as loss, so a slow or unreachable stream costs completeness rather
// than memory or inference latency.
const metadataBuffer = 8192

type foundation struct {
	config Config
	log    *slog.Logger
	stores datastores
	core   runtimeCore
	media  mediaPlane
	public *http.ServeMux
	// The inference pool is shared with the gateway so middleware and direct
	// handler calls bound one capacity.
	inferencePool  *concurrency.Pool
	managementPool *concurrency.Pool
	health         *observability.Cache
	loss           *completeness.LossCounters
	mediaGaps      *atomic.Uint64
}

type agentPlane struct {
	tasks      *tasks.Store
	peers      *a2a.Peers
	grants     *personal.Store
	operations *agents.TaskOperations
}

type serving struct {
	gateway      *kernel.Services
	inference    *kernel.Inference
	guardrails   guardeval.Evaluator
	prober       *probes.Prober
	accounting   *delivery.Delivery
	overlaps     *keys.OverlapRecorder
	agents       agentPlane
	monitor      *agents.TaskMonitor
	traceMetrics *traces.Metrics
	codeMetrics  prometheus.Collector
}

func newServing(f foundation) (serving, error) {
	mode, stores := f.config.Mode, f.stores
	s := serving{accounting: f.accounting()}
	if mode.Workers() && s.accounting != nil {
		s.prober = f.prober(s.accounting)
	}
	if !mode.Public() {
		return s, nil
	}

	// Control also runs the gateway for playground and guardrail requests.
	s.agents = f.agentPlane()
	deps := f.gatewayOptions(s.accounting, stores.outage)
	deps.Cache = respcache.New(f.core.responseCache)
	var surfaces gateway.SurfaceStores
	if mode.Inference() {
		s.monitor = f.registerAgentTasks(s.agents)
		// Workflows invoke tools, and the tools call back into this gateway
		// for guardrail evaluation once the kernel is assembled.
		workflows, err := f.registerTools(s.agents.grants, &s.guardrails)
		if err != nil {
			return serving{}, err
		}
		deps.Workflows = workflows
		surfaces = f.inferenceStores()
		deps.Stores = surfaces.ResourceStores
		deps.Capture = f.core.capturer
		s.overlaps = keys.NewOverlapRecorder(stores.pool, f.log)
		deps.ObserveOverlap = s.overlaps.Observe
	}

	gw := kernel.New(deps, f.gatewayConfig())
	s.gateway, s.inference = gw.Services, gw.Inference
	s.guardrails = gw.Inference.GuardrailEvaluator()
	if mode.Inference() {
		s.traceMetrics = traces.NewMetrics()
		if s.accounting != nil {
			surfaces.LogStore = &logs.Store{
				Pool:    stores.pool,
				Limiter: stores.limiter,
				Auth:    f.core.auth,
				Log:     f.log,
				Capture: f.core.capturer,
				RuntimeGeneration: func() string {
					if rel := gw.Services.Runtime.Release(); rel != nil && rel.Snapshot() != nil {
						return rel.Snapshot().Generation().ID
					}
					return ""
				},
			}
		}
		gateway.Register(gw, f.public, surfaces, &media.Deps{
			Transport: f.media.transport,
			Jobs:      f.media.service,
			Store:     jobs.NewStore(stores.pool),
		}, &traces.Store{Pool: stores.pool, Limiter: stores.limiter, Auth: f.core.auth, Metrics: s.traceMetrics})
		s.codeMetrics = gateway.RegisterCode(gw.Entry, gw.Services, f.public, &code.Services{
			Runner:        f.core.runners,
			Ledger:        codesessions.New(stores.pool),
			Authorizer:    &accounts.Authorizer{Pool: stores.pool, Credentials: f.core.rt, Plugins: f.core.pluginHost},
			CodexPacer:    f.core.codexPacer,
			TransportPool: f.core.codePool,
		})
	}
	return s, nil
}

func (f foundation) agentPlane() agentPlane {
	stores, core := f.stores, f.core
	limits := tasks.Limits{Debits: stores.debitStore, Syncer: stores.syncer, Limiter: stores.limiter}
	plane := agentPlane{
		grants: personal.NewStore(stores.pool, stores.installation, core.auth, core.keys, core.policy),
		tasks:  tasks.New(stores.pool, limits, core.auth, f.log),
		peers:  a2a.NewPeers(core.policy, f.secretReader(secrets.AgentCredential)),
	}
	plane.operations = agents.NewTaskOperations(plane.tasks, plane.peers, plane.grants)
	return plane
}

func (f foundation) secretReader(purpose secrets.SealPurpose) func(context.Context, string) ([]byte, error) {
	if f.core.keys == nil {
		return nil
	}
	return func(ctx context.Context, id string) ([]byte, error) {
		return f.core.keys.Read(ctx, f.stores.pool, f.stores.installation, id, purpose)
	}
}

func (f foundation) registerAgentTasks(plane agentPlane) *agents.TaskMonitor {
	c, core := f.config, f.core
	executor := agents.New(agents.Options{Tasks: plane.tasks, Peers: plane.peers, Grants: plane.grants, Entra: core.rt})
	a2a.New(a2a.Options{Runtime: core.rt, Executor: executor, Peers: plane.peers, Grants: plane.grants, TrustedProxies: c.HTTP.TrustedProxyCIDRs, PublicOrigin: c.HTTP.PublicOrigin}).Register(f.public)
	return agents.NewMonitor(plane.tasks, plane.operations, core.rt, f.log)
}

func (f foundation) registerTools(grants *personal.Store, evaluator *guardeval.Evaluator) (workflow.Services, error) {
	stores, core := f.stores, f.core
	options := mcp.ExecutorOptions{
		Authority: core.rt, Grants: grants, Auth: core.auth, Log: f.log,
		Connect:     upstream.NewDialer(core.policy, registration.NewExecutables(core.mcpExecutables, stores.pool)),
		Credentials: f.secretReader(secrets.MCPCredential),
		Guardrails: func(ctx context.Context, in mcp.GuardrailEvaluation) (guardrails.Result, error) {
			return evaluator.EvaluateToolGuardrails(ctx, in.Authority, in.Release, in.Engine, in.RequestID, in.Phase, in.Segments, in.Masks)
		},
	}
	var sessionStore *sessions.Store
	if stores.limiter != nil {
		var err error
		sessionStore, err = sessions.New(stores.vk, stores.prefix+"mcp")
		if err != nil {
			return workflow.Services{}, err
		}
		options.Limiter = stores.limiter
		options.Ledger = accounting.NewDurableLedger(stores.pool, stores.debitStore, stores.syncer, core.auth)
	}
	toolServer := mcp.New(mcp.ServerOptions{Runtime: core.rt, Executor: mcp.NewExecutor(options), Auth: core.auth, Grants: grants, Sessions: sessionStore, TrustedProxies: f.config.HTTP.TrustedProxyCIDRs})
	toolServer.Register(f.public)
	if stores.limiter == nil {
		return workflow.Services{}, nil
	}
	return workflow.Services{Runs: runs.NewWorkflowStore(stores.pool, core.auth, core.keys, stores.installation), Tools: toolServer}, nil
}

func (f foundation) inferenceStores() gateway.SurfaceStores {
	pool := f.stores.pool
	return gateway.SurfaceStores{
		ResourceStores: kernel.ResourceStores{
			Resources: resources.New(pool), Contracts: resources.NewContractStore(pool, f.stores.installation, f.core.keys),
			Retained: resources.NewRetainedStore(pool), Resolver: resources.NewResolver(pool), Batches: batches.NewStore(pool),
		},
		Lifecycle: resources.NewLifecycleStore(pool), Gemini: resources.NewGeminiStore(pool), Staging: f.media.spool,
	}
}

// Every process that can spend against shared budgets owns a durable producer
// epoch, including control-only playground calls and worker-only health
// probes. No producer may log and forget a failed ledger write. Without
// shared state, hard limits are refused and metadata stays logged.
func (f foundation) accounting() *delivery.Delivery {
	if f.stores.limiter == nil {
		return nil
	}
	return delivery.NewDelivery(f.stores.pool, completeness.GatewayInstance(f.config.Hostname), f.config.Region, metadataBuffer, f.loss, f.log)
}
