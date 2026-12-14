package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/tyk-swe/olp/internal/agents"
	"github.com/tyk-swe/olp/internal/agents/a2a"
	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	codesessions "github.com/tyk-swe/olp/internal/code/sessions"
	"github.com/tyk-swe/olp/internal/code/sessions/accounts"
	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/code"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/probes"
	"github.com/tyk-swe/olp/internal/gateway/surface/media"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/grants/personal"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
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
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/delivery"
	"github.com/tyk-swe/olp/internal/usage/ingest"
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
	tasks  *tasks.Store
	peers  *a2a.Peers
	grants *personal.Store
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
}

func newServing(f foundation) (serving, error) {
	c, stores := f.config, f.stores
	accounting := f.accounting()
	assembly := gatewayTemplates(gatewayInputs{config: c, pool: stores.pool, core: f.core, inferencePool: f.inferencePool, limiter: stores.limiter, shared: stores.shared, outage: stores.outage, accounting: accounting, log: f.log})
	plane := f.agentPlane()
	overlaps := f.overlapRecorder()
	surfaces := f.inferenceStores()
	var evaluator guardeval.Evaluator
	inference, err := f.inference(plane, &evaluator)
	if err != nil {
		return serving{}, err
	}
	gw := f.baseGateway(assembly, accounting, overlaps, surfaces.ResourceStores, inference.workflow)
	evaluator = gw.Inference.GuardrailEvaluator()
	var traceMetrics *traces.Metrics
	if c.Mode.Inference() && assembly.traces != nil {
		traceMetrics = assembly.traces.Metrics
	}
	built := serving{gateway: gw.Services, inference: gw.Inference, guardrails: evaluator, prober: f.prober(assembly, accounting), accounting: accounting, overlaps: overlaps, agents: plane, monitor: inference.monitor, traceMetrics: traceMetrics}
	if c.Mode.Inference() {
		gateway.Register(gw, f.public, surfaces, &media.Deps{
			Transport: f.media.transport,
			Jobs:      f.media.service,
			Store:     jobs.NewStore(stores.pool),
		}, assembly.traces)
		if stores.pool != nil {
			gateway.RegisterCode(gw.Entry, gw.Services, f.public, &code.Services{
				Runner:     f.core.runners,
				Ledger:     codesessions.New(stores.pool),
				Authorizer: &accounts.Authorizer{Pool: stores.pool, Credentials: f.core.rt, Plugins: f.core.pluginHost},
			})
		}
	}
	return built, nil
}

func (f foundation) overlapRecorder() *keys.OverlapRecorder {
	if !f.config.Mode.Inference() || f.stores.pool == nil {
		return nil
	}
	return keys.NewOverlapRecorder(f.stores.pool, f.log)
}

func (f foundation) baseGateway(assembly gatewayAssembly, accounting *delivery.Delivery, overlaps *keys.OverlapRecorder, stores kernel.ResourceStores, workflows workflow.Services) kernel.Assembly {
	if !f.config.Mode.Management() && !f.config.Mode.Inference() {
		return kernel.Assembly{}
	}
	deps := assembly.deps
	deps.Workflows = workflows
	if f.config.Mode.Inference() {
		deps.Stores = stores
		deps.Capture = f.core.capturer
		if overlaps != nil {
			deps.ObserveOverlap = overlaps.Observe
		}
	}
	accounted := f.accounted(deps, accounting)
	return kernel.New(accounted, assembly.config)
}

func (f foundation) prober(assembly gatewayAssembly, accounting *delivery.Delivery) *probes.Prober {
	if assembly.probeDeps.Admission == nil {
		return nil
	}
	deps := f.accounted(assembly.probeDeps, accounting)
	probe := kernel.New(deps, assembly.probeConfig).Inference
	return &probes.Prober{Generate: probe.ProbeGeneration, Now: probe.Now, Log: probe.Log, Runtime: deps.Runtime, Admission: deps.Admission}
}

func (f foundation) agentPlane() agentPlane {
	c, stores, core := f.config, f.stores, f.core
	if !c.Mode.Management() && !c.Mode.Inference() {
		return agentPlane{}
	}
	return agentPlane{
		grants: personal.NewStore(stores.pool, stores.installation, core.auth, core.keys, core.policy),
		tasks:  tasks.New(stores.pool, f.taskLimits(), core.auth, f.log),
		peers:  a2a.NewPeers(core.policy, f.secretReader(secrets.AgentCredential)),
	}
}

func (f foundation) secretReader(purpose secrets.SealPurpose) func(context.Context, string) ([]byte, error) {
	if f.core.keys == nil {
		return nil
	}
	return func(ctx context.Context, id string) ([]byte, error) {
		return f.core.keys.Read(ctx, f.stores.pool, f.stores.installation, id, purpose)
	}
}

func (f foundation) taskLimits() tasks.Limits {
	if f.stores.shared == nil {
		return tasks.Limits{Debits: f.stores.debitStore}
	}
	return tasks.Limits{Debits: f.stores.debitStore, Syncer: f.stores.shared.Syncer, Limiter: f.stores.limiter}
}

type inferencePlane struct {
	workflow workflow.Services
	monitor  *agents.TaskMonitor
}

func (f foundation) inference(plane agentPlane, evaluator *guardeval.Evaluator) (inferencePlane, error) {
	c, stores, core := f.config, f.stores, f.core
	if !c.Mode.Inference() {
		return inferencePlane{}, nil
	}
	executor := agents.New(agents.Options{Tasks: plane.tasks, Peers: plane.peers, Grants: plane.grants, Entra: core.rt})
	a2a.New(a2a.Options{Runtime: core.rt, Executor: executor, Peers: plane.peers, Grants: plane.grants, TrustedProxies: c.HTTP.TrustedProxyCIDRs, PublicOrigin: c.HTTP.PublicOrigin}).Register(f.public)
	monitor := agents.NewMonitor(plane.tasks, agents.NewTaskOperations(plane.tasks, plane.peers, plane.grants), core.rt, f.log)
	sessionStore, err := f.toolSessions()
	if err != nil {
		return inferencePlane{}, err
	}
	toolExecutor := mcp.NewExecutor(mcp.ExecutorOptions{
		Authority: core.rt, Grants: plane.grants, Connect: upstream.NewDialer(core.policy, registration.NewExecutables(core.mcpExecutables, stores.pool)),
		Ledger: f.toolLedger(), Auth: core.auth, Limiter: f.toolLimiter(), Log: f.log,
		Credentials: f.secretReader(secrets.MCPCredential),
		Guardrails: func(ctx context.Context, in mcp.GuardrailEvaluation) (guardrails.Result, error) {
			return evaluator.EvaluateToolGuardrails(ctx, in.Authority, in.Release, in.Engine, in.RequestID, in.Phase, in.Segments, in.Masks)
		},
	})
	toolServer := mcp.New(mcp.ServerOptions{Runtime: core.rt, Executor: toolExecutor, Auth: core.auth, Grants: plane.grants, Sessions: sessionStore, TrustedProxies: c.HTTP.TrustedProxyCIDRs})
	toolServer.Register(f.public)
	if stores.limiter == nil {
		return inferencePlane{monitor: monitor}, nil
	}
	return inferencePlane{
		workflow: workflow.Services{Runs: runs.NewWorkflowStore(stores.pool, core.auth, core.keys, stores.installation), Tools: toolServer},
		monitor:  monitor,
	}, nil
}

func (f foundation) inferenceStores() gateway.SurfaceStores {
	if !f.config.Mode.Inference() {
		return gateway.SurfaceStores{}
	}
	pool := f.stores.pool
	if pool == nil {
		return gateway.SurfaceStores{Staging: f.media.spool}
	}
	return gateway.SurfaceStores{
		ResourceStores: kernel.ResourceStores{
			Resources: resources.New(pool), Contracts: resources.NewContractStore(pool, f.stores.installation, f.core.keys),
			Retained: resources.NewRetainedStore(pool), Resolver: resources.NewResolver(pool), Batches: batches.NewStore(pool),
		},
		Lifecycle: resources.NewLifecycleStore(pool), Gemini: resources.NewGeminiStore(pool), Staging: f.media.spool,
	}
}

func (f foundation) toolLedger() accounting.Ledger {
	if f.stores.limiter == nil {
		return nil
	}
	return accounting.NewDurableLedger(f.stores.pool, f.stores.debitStore, f.stores.shared.Syncer, f.core.auth)
}

func (f foundation) toolLimiter() mcp.RateLimiter {
	if f.stores.limiter == nil {
		return nil
	}
	return f.stores.limiter
}

func (f foundation) toolSessions() (*sessions.Store, error) {
	if f.stores.vk == nil {
		return nil, nil
	}
	return sessions.New(f.stores.vk, f.stores.prefix+"mcp")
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

func (f foundation) accounted(templates kernel.Options, accounting *delivery.Delivery) kernel.Options {
	if accounting == nil || templates.Admission == nil {
		return templates
	}
	pool, syncer := f.stores.pool, f.stores.shared.Syncer
	deps := templates
	deps.Debits = &workflow.Ledger{
		Session: debits.NewSession(f.stores.debitStore, syncer),
		SettleWorkflow: func(ctx context.Context, event *usage.Event, attempt int) ([]limits.Snapshot, error) {
			return ingest.PersistWorkflowAttempt(ctx, pool, event, attempt)
		},
	}
	deps.Sink = &events.AccountingSink{Delivery: accounting, Next: templates.Sink}
	return deps
}
