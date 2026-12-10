package main

import (
	"log/slog"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	limitadmission "github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/concurrency"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/resources/batches"
	"github.com/tyk-swe/olp/internal/usage/delivery"
)

type gatewayInputs struct {
	config        Config
	pool          *pgxpool.Pool
	core          runtimeCore
	inferencePool *concurrency.Pool
	limiter       *limitadmission.Limiter
	shared        *sharedLimits
	outage        *limitadmission.OutagePolicyWatcher
	accounting    *delivery.Delivery
	log           *slog.Logger
}

type gatewayAssembly struct {
	deps        kernel.Dependencies
	traces      *traces.Store
	probeDeps   kernel.Dependencies
	config      kernel.Config
	probeConfig kernel.Config
}

func gatewayTemplates(in gatewayInputs) gatewayAssembly {
	c, core, log := in.config, in.core, in.log
	deps := kernel.Dependencies{
		Runtime: core.rt, Egress: core.policy, Getenv: os.Getenv, Log: log, Sink: events.LogSink{Log: log},
		Digester: core.rt, BudgetAuthority: core.rt, TaskAttemptAdmitter: core.rt,
		TaskCapabilityAuthenticator: core.rt, DelegationReauthenticator: core.rt,
	}
	assembly := gatewayAssembly{deps: deps, probeDeps: deps}
	if c.Mode.Management() || c.Mode.Inference() {
		assembly.config = kernel.Config{
			Region:             c.Region,
			MaxInFlight:        c.Admission.MaxInFlightInference,
			MaxShadowInFlight:  c.Admission.MaxInFlightShadow,
			CORSAllowedOrigins: c.HTTP.GatewayCORSAllowedOrigins,
			InlineMedia:        protocols.InlineMediaLimits{Items: c.Media.MaxInlineItems, ItemBytes: c.Media.MaxInlineItemBytes, TotalBytes: c.Media.MaxInlineTotalBytes},
			MaxBodyBytes:       c.HTTP.MaxJSONBodyBytes,
			MaxMediaBodyBytes:  c.Media.MaxBodyBytes,
			MaxResponseBytes:   c.Egress.MaxResponseBytes,
			MaxEventBytes:      c.Egress.MaxEventBytes,
			TrustedProxies:     c.HTTP.TrustedProxyCIDRs,
			AdmissionPool:      in.inferencePool,
			Signer:             core.pluginHost,
			Predicates:         core.pluginHost,
		}
		assembly.traces = &traces.Store{Pool: in.pool, Limiter: in.limiter, Auth: core.auth, Metrics: traces.NewMetrics()}
		assembly.deps.Batches = batches.NewStore(in.pool)
		assembly.deps.Cache = respcache.New(core.responseCache)
		assembly.deps.Business = core.business
		if in.limiter != nil {
			var outagePolicy func() limitadmission.OutagePolicy
			if in.outage != nil {
				outagePolicy = in.outage.Policy
			}
			// Control-only processes also execute playground requests.
			assembly.deps.Admission = newAdmission(in, outagePolicy)
		}
	}
	if in.limiter != nil && (c.Mode == Worker || c.Mode == All) {
		// The worker plane's health probes run through a gateway of their
		// own: planned, gated, priced and emitted like any request.
		assembly.probeConfig = kernel.Config{
			Region:           c.Region,
			MaxInFlight:      1,
			MaxResponseBytes: c.Egress.MaxResponseBytes,
			MaxEventBytes:    c.Egress.MaxEventBytes,
			Signer:           core.pluginHost,
		}
		assembly.probeDeps.Business = core.business
		assembly.probeDeps.Admission = newAdmission(in, nil)
	}
	return assembly
}

func newAdmission(in gatewayInputs, policy func() limitadmission.OutagePolicy) *quota.Admission {
	admission := quota.NewAdmission(in.limiter, in.shared.Fleet, policy, in.log)
	if in.accounting == nil {
		return admission
	}
	resourceStore := resources.NewRetainedStore(in.pool)
	admission.PendingCostAccountingReady = in.shared.Syncer.CheckOwnerAccounting
	admission.PendingCostOwnersReady = in.shared.Syncer.CheckOwnersAccounting
	admission.PendingTokenAccountingReady = resourceStore.CheckPendingTokenOwner
	admission.PendingTokenOwnersReady = resourceStore.CheckPendingTokenOwners
	admission.CostAccountingReady = in.accounting.Check
	return admission
}
