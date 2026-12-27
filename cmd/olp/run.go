package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/identity/scim"

	"github.com/tyk-swe/olp/internal/access/console"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/surface"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/observability"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/usage/completeness"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	pricebookadmin "github.com/tyk-swe/olp/internal/usage/pricebook/admin"
)

// Version is the build identity recorded on exported traces.
var Version = "dev"

func Run(ctx context.Context, c Config, log *slog.Logger) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if err := registry.Validate(); err != nil {
		return fmt.Errorf("operation catalog: %w", err)
	}
	if err := c.Validate(); err != nil {
		return err
	}
	documents, err := loadSignedDocuments(log)
	if err != nil {
		return err
	}
	egress.SetIdentityPolicy(c.Egress.policy())
	warnEgressExceptions(log, c)
	traces, err := installTracing(c)
	if err != nil {
		return err
	}
	life := newLifecycle(ctx, stop, c.Timeouts.Shutdown, log, traces)
	defer life.closeResources()
	pgConfig, err := database.Configuration(c.Database.URL, c.Database.MaxConnections, c.Timeouts.Request)
	if err != nil {
		return err
	}
	openValkey, err := valkeyOpener(c)
	if err != nil {
		return err
	}
	public, closeAssets, err := publicMux(c)
	if err != nil {
		return err
	}
	life.closeAssets = closeAssets
	startup, cancelStartup := context.WithTimeout(ctx, c.Timeouts.Startup)
	defer cancelStartup()
	stores, err := openDatastores(startup, c, pgConfig, openValkey, life, log)
	if err != nil {
		return err
	}
	core, err := newRuntimeCore(startup, c, stores.pool, stores.readPool, stores.installation, stores.vk, stores.limiter, life, log)
	if err != nil {
		return err
	}
	var mediaGaps atomic.Uint64
	media, err := newMediaPlane(c, stores.pool, core.policy, core.rt, &mediaGaps, life, log)
	if err != nil {
		return err
	}
	base := foundation{
		config: c, log: log, stores: stores, core: core, media: media, public: public,
		inferencePool:  concurrency.NewPool(c.Admission.MaxInFlightInference).Queue(c.Admission.QueueDepth, c.Admission.QueueTimeout),
		managementPool: concurrency.NewPool(c.Admission.MaxInFlightManagement),
		health:         observability.NewCache(), loss: &completeness.LossCounters{}, mediaGaps: &mediaGaps,
	}
	serving, err := newServing(base)
	if err != nil {
		return err
	}
	if serving.mcpDialer != nil {
		life.addResource("MCP upstream dialer", serving.mcpDialer.Close)
	}
	if c.Mode.Management() {
		mgmt, err := newManagement(startup, base, serving, documents)
		if err != nil {
			return err
		}
		life.addResource("management plugin runtime", mgmt.PluginRuntime.Close)
		mgmt.Register(public)
	}
	if c.PricingAutoSeedCatalog && documents.catalog != nil && stores.pool != nil && (c.Mode.Management() || c.Mode == Worker) {
		if _, err := pricebookadmin.BootstrapCatalog(startup, stores.pool, documents.catalog, pricebook.NewNormalizer(vendors.Kind), log); err != nil {
			return fmt.Errorf("pricing catalog bootstrap: %w", err)
		}
	}
	if err := startup.Err(); err != nil {
		return err
	}
	feed, err := openWorkerFeed(startup, c, stores, openValkey)
	if err != nil {
		return err
	}
	if feed.reader != nil {
		life.addResource("worker Valkey reader", feed.close)
	}
	run := &running{
		foundation: base, lifecycle: life, serving: serving, feed: feed,
		reference: documents.catalog, catalogKeys: documents.catalogKeys,
	}
	defer run.shutdown()
	if err := run.start(startup); err != nil {
		return err
	}
	return run.serve()
}

func installTracing(c Config) (*telemetry.Handle, error) {
	return telemetry.Install(telemetry.Config{
		Endpoint:    c.Telemetry.OTLPTracesEndpoint,
		HeadersFile: c.Telemetry.OTLPHeadersFile,
		SampleRatio: c.Telemetry.TraceSampleRatio,
		Retention:   telemetry.Retention{KeepErrors: c.Telemetry.TraceKeepErrors, SlowerThan: c.Telemetry.TraceKeepSlowerThan},
		Propagation: telemetry.Propagation{Upstream: c.Telemetry.TracePropagateUpstream, AcceptInbound: c.Telemetry.TraceAcceptInbound},
		Mode:        string(c.Mode),
		Version:     Version,
	}, os.LookupEnv)
}

func valkeyOpener(c Config) (func(context.Context) (*coordination.Client, error), error) {
	if c.Valkey.URL == "" {
		return nil, nil
	}
	configuration, err := coordination.Configuration(c.Valkey.URL, c.Valkey.CAFile, c.Timeouts.Request)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (*coordination.Client, error) { return coordination.Open(ctx, configuration) }, nil
}

func publicMux(c Config) (*http.ServeMux, func() error, error) {
	public := http.NewServeMux()
	if !c.Mode.Management() {
		reservePublicPaths(public, c.Mode)
		return public, func() error { return nil }, nil
	}
	assets, closeAssets, err := console.Handler(c.HTTP.ConsoleDir)
	if err != nil {
		return nil, nil, err
	}
	public.Handle("/", assets)
	public.Handle("/health", assets)
	reservePublicPaths(public, c.Mode)
	return public, closeAssets, nil
}

func supervisor(log *slog.Logger, stop context.CancelCauseFunc) func(func()) func() {
	return func(task func()) func() {
		return func() {
			defer panics.Recover(log, "background task", stop)
			task()
		}
	}
}

// reservePublicPaths keeps reserved prefixes from falling through to the SPA,
// in any public mode. When inference is enabled the gateway answers its
// catch-all prefixes itself and registers more specific handlers under the
// others; anything left over is answered in the prefix's own error envelope
// instead of reaching the console.
func reservePublicPaths(public *http.ServeMux, mode Mode) {
	for _, reserved := range surface.Reserved() {
		if mode.Management() && reserved.ManagementCatchAll {
			continue
		}
		handler := http.HandlerFunc(http.NotFound)
		if mode.Inference() {
			if reserved.GatewayCatchAll {
				continue
			}
			if reserved.Surface.Inference {
				handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					fault.WriteNotFound(w, r, reserved.Surface.Name)
				})
			}
		}
		public.Handle(reserved.Path, handler)
	}
}

func loadSecrets(ctx context.Context, c Config, installation string) (*secrets.AuthKey, *secrets.KeyRing, error) {
	raw, err := secretURL(c.Secrets.AuthHMACKey, c.Secrets.AuthHMACKeyFile, "OLP_AUTH_HMAC_KEY")
	if err != nil {
		return nil, nil, err
	}
	master, err := secretURL(c.Secrets.MasterKey, c.Secrets.MasterKeyFile, "OLP_MASTER_KEY")
	if err != nil {
		return nil, nil, err
	}
	if raw == "" || master == "" && (c.Mode.Management() || c.Mode == Worker || c.Egress.ConnectorConfigFile == "") {
		return nil, nil, errors.New("this mode requires OLP_AUTH_HMAC_KEY and OLP_MASTER_KEY or their _FILE variants")
	}
	key, err := secrets.DecodeKey(strings.TrimSpace(raw))
	if err != nil {
		return nil, nil, err
	}
	defer clear(key)
	var keys *secrets.KeyRing
	if master != "" {
		keys, err = secrets.ParseRingWithUnwrapper(ctx, []byte(master), store.New(c.Egress.policy(), os.Getenv))
		if err != nil {
			return nil, nil, err
		}
	}
	return secrets.NewAuthKey(key, installation), keys, nil
}

// warnEgressExceptions announces operator exceptions to the provider egress
// denylist. They are installation-wide trust decisions that let every
// provider reach the listed networks, so each process says so at startup.
func warnEgressExceptions(log *slog.Logger, c Config) {
	if !c.Egress.Strict || len(c.Egress.AllowCIDRs) == 0 && len(c.Egress.AllowHTTPHosts) == 0 {
		return
	}
	cidrs := make([]string, len(c.Egress.AllowCIDRs))
	for i, prefix := range c.Egress.AllowCIDRs {
		cidrs[i] = prefix.String()
	}
	log.Warn("provider egress exceptions widen what providers may reach",
		"allowed_cidrs", cidrs, "plain_http_hosts", c.Egress.AllowHTTPHosts)
}

func (r *running) rejectOverload(w http.ResponseWriter, req *http.Request, surfaceName string) {
	start := time.Now()
	rejectPublic(w, req, surfaceName)
	if r.config.Mode.Inference() && surface.Of(req.URL.Path).Inference {
		handler, _ := r.public.Handler(req)
		var operation string
		if endpoint, ok := handler.(interface{ Operation() string }); ok {
			operation = endpoint.Operation()
		}
		r.core.business.Request(telemetry.BusinessLabels{}, operation, fault.Overloaded.Status, problem.Kind(fault.Overloaded.Code), time.Since(start), telemetry.RequestFromContext(req.Context()).SpanContext())
	}
}

// rejectPublic answers a public request its surface's pool could not admit.
// Inference surfaces share the gateway's error shape so clients see the same
// envelope as every other overload; management requests get the problem
// document the console's handlers produce.
func rejectPublic(w http.ResponseWriter, r *http.Request, surface string) {
	if surface == "management" {
		problem := problem.Fail(http.StatusServiceUnavailable, "request_admission_overloaded", "The service is temporarily overloaded.")
		if strings.HasPrefix(r.URL.Path, "/scim/") {
			scim.WriteSCIMError(w, problem)
		} else {
			httpkit.WriteProblem(w, problem)
		}
		return
	}
	fault.WriteAdmissionOverload(w, r)
}
