package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/agents/tasks"
	"github.com/tyk-swe/olp/internal/cache"
	codepacing "github.com/tyk-swe/olp/internal/code/pacing"
	"github.com/tyk-swe/olp/internal/code/runner"
	"github.com/tyk-swe/olp/internal/code/runner/egressproxy"
	"github.com/tyk-swe/olp/internal/code/runner/runtime"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/export/focus"
	"github.com/tyk-swe/olp/internal/export/stream"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/mcp/stdio"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/plugins"
	providerconnection "github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/billing/imports"
)

type runtimeCore struct {
	proxy          *egressproxy.Server
	runners        *runner.Service
	auth           *secrets.AuthKey
	keys           *secrets.KeyRing
	policy         *egress.Policy
	codexPacer     *codepacing.CodexPacer
	codePool       *egress.ScopedTransportPool
	business       *telemetry.BusinessMetrics
	responseCache  *cache.Store
	exporter       *stream.Worker
	focusWorker    *focus.Worker
	capturer       *capture.Manager
	importer       *imports.Worker
	mcpExecutables *stdio.Directory
	pluginHost     *plugins.Host
	rt             *release.Manager
}

func newRuntimeCore(startup context.Context, c Config, pool, readPool *pgxpool.Pool, installation string, vk *coordination.Client, limiter *admission.Limiter, life *lifecycle, log *slog.Logger) (runtimeCore, error) {
	auth, keys, err := loadSecrets(startup, c, installation)
	if err != nil {
		return runtimeCore{}, err
	}
	policy := new(c.Egress.policy())
	core := runtimeCore{
		runners:    runner.New(pool, secrets.SecretStore{Installation: installation, Keys: keys}, vk),
		auth:       auth,
		keys:       keys,
		policy:     policy,
		codexPacer: codepacing.NewCodexPacer(),
		codePool:   egress.NewScopedTransportPool(*policy, 256),
		business:   telemetry.NewBusinessMetrics(c.Telemetry.MetricsSeriesCap, c.Telemetry.MetricsTenantLabels),
	}
	life.addResource("code transport pool", func(context.Context) error { core.codePool.CloseIdleConnections(); return nil })
	life.addResource("provider runners", core.runners.Close)
	driver, err := c.PluginRuntime.driver(installation)
	if err != nil {
		return runtimeCore{}, err
	}
	cfg := c.PluginRuntime
	orchestrator := runtime.NewOrchestrator(driver, pool, core.runners.Bundles, vk, runtime.Config{
		InstallationID: installation, ServerURL: cfg.ControlInternalURL, EgressProxyURL: cfg.EgressProxyURL,
		IdleTimeout: cfg.IdleTimeout, WakeTimeout: cfg.WakeTimeout, MaxContainers: cfg.MaxContainers,
	}, log)
	core.runners.Orchestrator = orchestrator
	if c.Mode.Management() && driver != nil {
		proxy, err := egressproxy.NewServer(egressproxy.Config{Pool: pool, Shared: vk, InstallationID: installation, OnBlocked: orchestrator.NotifyBlocked})
		if err != nil {
			return runtimeCore{}, err
		}
		orchestrator.OnStageInvalidate = proxy.InvalidateStage
		core.proxy = proxy
	}
	if c.Valkey.CacheURL != "" {
		remote, err := cache.NewRemote(c.Valkey.CacheURL, c.Valkey.CacheCAFile)
		if err != nil {
			return runtimeCore{}, err
		}
		life.addResource("response cache", func(context.Context) error { remote.Close(); return nil })
		core.responseCache = &cache.Store{Client: remote, Keys: keys, Auth: auth, Installation: installation}
	}
	sender := destination.NewSender(policy, os.Getenv, installation)
	core.exporter = &stream.Worker{Pool: pool, Keys: keys, Installation: installation, Sender: sender, Log: log}
	core.focusWorker = &focus.Worker{Pool: pool, Keys: keys, Installation: installation, Sender: sender, Version: Version, Log: log, Now: time.Now}
	core.capturer = capture.NewManager(pool, keys, installation, sender, log)
	core.importer = imports.NewWorker(imports.Deps{Pool: pool, Keys: keys, Installation: installation, Egress: *policy, Getenv: os.Getenv, Log: log, Now: time.Now})
	var mounted map[string]release.MountedProvider
	if c.Egress.ConnectorConfigFile != "" {
		mounted, err = providerconnection.LoadMounted(c.Egress.ConnectorConfigFile, policy)
		if err != nil {
			return runtimeCore{}, err
		}
	}
	if c.MCPExecutableDir != "" {
		core.mcpExecutables = stdio.New(c.MCPExecutableDir)
	}
	engine := plugins.Compiled
	if c.Mode == Worker {
		engine = plugins.Interpreted
	}
	hostRuntime, err := plugins.NewRuntime(startup, engine, log)
	if err != nil {
		return runtimeCore{}, err
	}
	life.addResource("plugin runtime", hostRuntime.Close)
	core.pluginHost = plugins.NewHost(hostRuntime, pool)
	core.rt = release.NewManager(release.ManagerConfig{
		Pool: pool, ReadPool: readPool, Installation: installation,
		Auth: auth, Keys: keys, Log: log, Hostname: c.Hostname, Region: c.Region,
		ExternalSecrets: store.New(*policy, os.Getenv), Mounted: mounted,
		PrepareGuardrailPlugin: core.pluginHost.PinGuardrail,
		CountTaskCallback:      tasks.CountCallback,
		SyncSharedQuotas: func(ctx context.Context, previous, next *routing.View, skippedGroupIDs ...string) error {
			return quota.SyncSharedQuotas(ctx, limiter, previous, next, skippedGroupIDs...)
		},
		RequestGrantRefresh: func(ctx context.Context, credentialID string, generation int64) error {
			return grants.RequestRefresh(ctx, pool, credentialID, generation)
		},
	})
	pluginHost := core.pluginHost
	life.addResource("plugin host", func(ctx context.Context) error { pluginHost.Close(ctx); return nil })
	return core, nil
}
