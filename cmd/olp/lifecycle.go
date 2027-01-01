package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/media/jobs"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/observability"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/billing/reconcile"
	"github.com/tyk-swe/olp/internal/usage/delivery"
)

type workerFeed struct {
	reader *coordination.Client
	stream string
}

// The consumer reads its stream with a blocking XREADGROUP, and a client
// answers one connection in order: on the shared client a second spent
// blocking is a second every admission decision and every emitted event waits
// behind. The consumer gets its own.
func openWorkerFeed(startup context.Context, c Config, stores datastores, open func(context.Context) (*coordination.Client, error)) (workerFeed, error) {
	if stores.limiter == nil || !c.Mode.Workers() {
		return workerFeed{}, nil
	}
	reader, err := open(startup)
	if err != nil {
		return workerFeed{}, err
	}
	return workerFeed{reader: reader, stream: usage.StreamName(stores.prefix)}, nil
}

func (w workerFeed) close(context.Context) error {
	w.reader.Close()
	return nil
}

type taskGroup struct {
	name string
	ctx  context.Context
	stop context.CancelFunc
	done []<-chan struct{}
}

func newTaskGroup(parent context.Context, name string) taskGroup {
	ctx, stop := context.WithCancel(parent)
	return taskGroup{name: name, ctx: ctx, stop: stop}
}

func (g *taskGroup) wait(ctx context.Context, log *slog.Logger) bool {
	for _, done := range g.done {
		select {
		case <-done:
			continue
		default:
		}
		select {
		case <-done:
		case <-ctx.Done():
			log.Warn("shutdown budget reached before the plane closed", "plane", g.name)
			return false
		}
	}
	return true
}

type namedCloser struct {
	name  string
	close func(context.Context) error
}

type lifecycle struct {
	root           context.Context
	stop           context.CancelCauseFunc
	requests       context.Context
	cancelRequests context.CancelFunc
	supervise      func(func()) func()

	auxiliary taskGroup
	overlaps  taskGroup
	probes    taskGroup
	delivery  taskGroup
	workers   taskGroup

	logger      *slog.Logger
	budget      time.Duration
	deadline    time.Time
	resources   []namedCloser
	traces      *telemetry.Handle
	closeAssets func() error
}

func newLifecycle(ctx context.Context, stop context.CancelCauseFunc, budget time.Duration, log *slog.Logger, traces *telemetry.Handle) *lifecycle {
	detached := context.WithoutCancel(ctx)
	requests, cancelRequests := context.WithCancel(detached)
	return &lifecycle{
		root: ctx, stop: stop, requests: requests, cancelRequests: cancelRequests,
		supervise: supervisor(log, stop),
		auxiliary: newTaskGroup(detached, "background tasks"),
		overlaps:  newTaskGroup(detached, "API key overlap recorder"),
		probes:    newTaskGroup(detached, "health probes"),
		delivery:  newTaskGroup(detached, "request metadata delivery"),
		workers:   newTaskGroup(detached, "worker plane"),
		logger:    log, budget: budget, traces: traces,
	}
}

func (l *lifecycle) startTask(group *taskGroup, run func(context.Context)) {
	done := make(chan struct{})
	group.done = append(group.done, done)
	task := l.supervise(func() { run(group.ctx) })
	go func() {
		defer close(done)
		task()
	}()
}

func (l *lifecycle) addResource(name string, close func(context.Context) error) {
	l.resources = append(l.resources, namedCloser{name: name, close: close})
}

func (l *lifecycle) closeResources() {
	if len(l.resources) > 0 {
		if l.deadline.IsZero() {
			l.deadline = time.Now().Add(l.budget)
		}
		ctx, cancel := context.WithDeadline(context.Background(), l.deadline)
		defer cancel()
		for _, resource := range slices.Backward(l.resources) {
			closeDependency(ctx, l.logger, resource.name, resource.close)
		}
	}
	if l.closeAssets != nil {
		_ = l.closeAssets()
	}
	l.flushTraces()
}

func (l *lifecycle) flushTraces() {
	if l.deadline.IsZero() {
		l.deadline = time.Now().Add(5 * time.Second)
	}
	ctx, cancel := context.WithDeadline(context.Background(), l.deadline)
	defer cancel()
	if err := l.traces.Shutdown(ctx); err != nil {
		l.logger.Warn("trace export did not flush cleanly", "error", err)
	}
}

type running struct {
	foundation
	*lifecycle
	serving     serving
	feed        workerFeed
	reference   *catalog.Signed
	catalogKeys signing.Keyring
	metadata    *delivery.DeliveryRun
	listeners   []boundListener
}

func (r *running) start(startup context.Context) error {
	if err := r.core.rt.Start(startup, r.grantRefreshed()); err != nil {
		return err
	}
	r.startTasks()
	if err := r.startDelivery(startup); err != nil {
		return err
	}
	r.startWorkers()
	return r.listen(startup)
}

func (r *running) startTasks() {
	core, log := r.core, r.log
	if core.runners.Orchestrator.Enabled() {
		r.startTask(&r.auxiliary, core.runners.Orchestrator.ListenForWakes)
	}
	r.startTask(&r.auxiliary, func(ctx context.Context) {
		if err := core.pluginHost.PreparePinned(ctx); err != nil && ctx.Err() == nil {
			log.Warn("plugins could not be prepared", "error", err)
		}
	})
	if r.serving.monitor != nil {
		r.startTask(&r.auxiliary, r.serving.monitor.Run)
	}
	if recorder := r.serving.overlaps; recorder != nil {
		r.startTask(&r.overlaps, recorder.Run)
	}
	sources := r.observed()
	r.startTask(&r.auxiliary, func(ctx context.Context) { r.health.Run(ctx, sources, log) })
}

func (r *running) grantRefreshed() func(string, string) {
	if r.serving.gateway == nil {
		return nil
	}
	return r.serving.gateway.GrantRefreshed
}

// The observability collectors probe only what this process composes: an
// unconfigured dependency is reported as absent, never as failed.
func (r *running) observed() *observability.Sources {
	c, stores, core, log := r.config, r.stores, r.core, r.log
	sources := &observability.Sources{
		Region:        c.Region,
		Store:         stores.pool,
		ServesGateway: c.Mode.Inference(),
		Media:         jobs.NewStore(stores.pool),
		MediaGaps:     r.mediaGaps,
		Loss:          r.loss,
		Export: func(ctx context.Context) []prometheus.Metric {
			captureRates, err := reconcile.CaptureRates(ctx, stores.pool, time.Now())
			if err != nil {
				log.Warn("billing capture rates could not be computed", "error", err)
			}
			return slices.Concat(
				core.exporter.Metrics(ctx),
				core.focusWorker.Metrics(ctx),
				sinks.Metrics(ctx, stores.pool),
				notifications.Metrics(ctx, stores.pool),
				core.capturer.Metrics(),
				core.importer.Metrics(),
				captureRates,
			)
		},
	}
	if stores.vk != nil {
		sources.Limiter = stores.vk
	}
	if core.rt != nil {
		sources.Runtime = runtimeSource{manager: core.rt, policy: core.policy}
	}
	if r.serving.gateway != nil {
		sources.Gateway = r.serving.gateway
	}
	if r.serving.accounting != nil {
		sources.Emitter = r.serving.accounting
	}
	if r.media.spool != nil {
		sources.Spool = r.media.spool
	}
	return sources
}

// The delivery plane outlives the listeners: it is cancelled only once the
// producers have drained, so every emitted event is written and this
// process's epoch is closed against what it actually delivered.
func (r *running) startDelivery(startup context.Context) error {
	gw, outage := r.serving.gateway, r.stores.outage
	if accounting := r.serving.accounting; accounting != nil {
		metadata, err := accounting.Start(startup, r.stores.vk, usage.StreamName(r.stores.prefix))
		if err != nil {
			return err
		}
		r.metadata = metadata
	}
	r.startTask(&r.delivery, r.core.capturer.Run)
	if outage != nil {
		r.startTask(&r.auxiliary, outage.Run)
	}
	if gw != nil {
		// Circuits are shared with the fleet only through Valkey; without it
		// this returns at once and local circuits alone decide.
		r.startTask(&r.auxiliary, gw.RunFleetHealth)
	}
	return nil
}

// The worker plane is cancelled last of all, because the consumer it runs is
// what turns the events the delivery plane just flushed into accounting.
// Media reconciliation and grant refresh need only PostgreSQL and the provider
// egress client, so the plane runs even when no shared state backend is
// configured. Probes produce accounting events, so they stop before delivery
// closes; the consumer and recovery workers remain alive until delivery drains.
func (r *running) startWorkers() {
	c, stores := r.config, r.stores
	if c.Mode.Workers() {
		r.startRecoveryPlane()
	}
	if prober := r.serving.prober; prober != nil {
		r.startTask(&r.probes, func(ctx context.Context) {
			prober.Run(ctx, probeCheckpoint(stores.pool, r.log, c.Region))
		})
	}
}

func (r *running) listen(startup context.Context) error {
	c := r.config
	live := []prometheus.Collector{
		buildInfoMetrics(Version, c.Mode, c.Region),
		runtimeMetrics(r.core.rt),
		concurrency.Metrics(r.inferencePool, r.managementPool),
		r.traces.Metrics(),
		r.core.business,
	}
	if r.serving.traceMetrics != nil {
		live = append(live, r.serving.traceMetrics)
	}
	if r.serving.codeMetrics != nil {
		live = append(live, r.serving.codeMetrics)
	}
	if r.stores.pool != nil {
		live = append(live, database.PoolMetrics("primary", r.stores.pool), database.SessionMetrics(), database.LockMetrics(), access.TransactionMetrics())
	}
	if r.stores.readPool != nil && r.stores.readPool != r.stores.pool {
		live = append(live, database.PoolMetrics("read", r.stores.readPool))
	}
	private, err := observability.NewHandler(r.health, live...)
	if err != nil {
		return err
	}
	configs := slices.Concat([]listenerConfig{{name: "private", address: c.HTTP.ObservabilityListenAddr, handler: private.ServeMux()}}, r.publicListener())
	if r.core.proxy != nil {
		configs = append(configs, listenerConfig{name: "plugin-egress", address: c.PluginRuntime.EgressProxyListenAddr, handler: r.core.proxy.Handler()})
	}
	listeners, err := bindListeners(startup, configs, c.HTTP, r.requests, r.log)
	if err != nil {
		return err
	}
	r.listeners = listeners
	return nil
}

// Network-permitted public requests enter their surface's pool before routing:
// a full pool rejects without queueing, and tracing spans open only for
// admitted requests.
func (r *running) publicListener() []listenerConfig {
	c := r.config
	if !c.Mode.Public() {
		return nil
	}
	pools := &concurrency.Public{
		Inference:        r.inferencePool,
		Management:       r.managementPool,
		InferenceEnabled: c.Mode.Inference(),
		Reject:           r.rejectOverload,
	}
	handler := Perimeter(c.HTTP.PublicOrigin, managementNetwork(c.HTTP.ManagementAllowedCIDRs, c.HTTP.TrustedProxyCIDRs, pools.Wrap(r.traces.Middleware(r.stores.installation)(r.public))))
	return []listenerConfig{{name: "public", address: c.HTTP.ListenAddr, handler: handler}}
}

func (r *running) serve() error {
	served := serveListeners(r.root, r.listeners, r.config.Mode, r.log)
	if crash, ok := errors.AsType[*panics.Error](context.Cause(r.root)); ok {
		return crash
	}
	if errors.Is(served, http.ErrServerClosed) {
		return nil
	}
	return served
}

func (r *running) shutdown() {
	r.stop(nil)
	r.deadline = time.Now().Add(r.budget)
	ctx, cancel := context.WithDeadline(context.Background(), r.deadline)
	defer cancel()

	r.drainProducers(ctx)
	r.drainDelivery(ctx)
	r.stopBackground(ctx)
	r.log.Info("process stopped", "mode", r.config.Mode)
}

func (r *running) drainProducers(ctx context.Context) {
	accounting := r.serving.accounting
	r.auxiliary.stop()
	r.overlaps.stop()
	r.core.runners.Drain()
	drainListeners(ctx, r.listeners, accounting)
	r.cancelRequests()
	if recorder := r.serving.overlaps; recorder != nil && r.overlaps.wait(ctx, r.log) {
		recorder.Flush(ctx)
	}
	r.drainShadows(ctx)
	r.probes.stop()
	if !r.probes.wait(ctx, r.log) && accounting != nil {
		accounting.MarkUnclean()
	}
	if err := r.core.rt.StopContext(ctx); err != nil {
		r.log.Warn("shutdown budget reached before runtime stopped", "error", err)
	}
}

func (r *running) drainDelivery(ctx context.Context) {
	if r.metadata != nil {
		if err := r.metadata.Drain(ctx); err != nil {
			r.log.Warn("shutdown budget reached before request metadata drained", "error", err)
		}
	}
	r.delivery.stop()
	r.delivery.wait(ctx, r.log)
}

func (r *running) stopBackground(ctx context.Context) {
	r.workers.stop()
	if !r.workers.wait(ctx, r.log) && r.feed.reader != nil {
		closeDependency(ctx, r.log, "forced worker Valkey reader", r.feed.close)
	}
	r.auxiliary.wait(ctx, r.log)
}

func (r *running) drainShadows(shutdown context.Context) {
	if r.serving.gateway == nil {
		return
	}
	if err := r.serving.gateway.DrainCacheWrites(shutdown); err != nil {
		r.log.Warn("shutdown budget reached before cache writes drained", "error", err)
	}
	if err := r.serving.gateway.DrainShadows(shutdown); err != nil {
		r.log.Warn("shutdown budget reached before shadows drained", "error", err)
		if r.serving.accounting != nil {
			r.serving.accounting.MarkUnclean()
		}
	}
	if err := r.serving.gateway.DrainAsyncGuardrails(shutdown); err != nil {
		r.log.Warn("shutdown budget reached before async guardrails drained", "error", err)
		if r.serving.accounting != nil {
			r.serving.accounting.MarkUnclean()
		}
	}
}

// closeDependency starts closure even when the shared drain deadline expired.
// Context-aware dependencies use that deadline to force termination; a pool
// close can still wait for an acquired connection whose owner failed to join.
// Such closure remains owned in the background, but must not extend Run's
// termination budget or be reported as proof that the task finished.
func closeDependency(ctx context.Context, log *slog.Logger, name string, close func(context.Context) error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- close(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			log.Warn("dependency did not close cleanly", "dependency", name, "error", err)
		}
	case <-ctx.Done():
		log.Warn("shutdown budget reached before dependency closed", "dependency", name)
	}
}
