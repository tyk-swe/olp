package main

import (
	"os"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	limitadmission "github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage/delivery"
)

type gatewayAssembly struct {
	deps        kernel.Options
	traces      *traces.Store
	probeDeps   kernel.Options
	config      kernel.Config
	probeConfig kernel.Config
}

func (f foundation) gatewayTemplates(accounting *delivery.Delivery) gatewayAssembly {
	c, stores, core, log := f.config, f.stores, f.core, f.log
	deps := kernel.Options{
		GuardrailPlugins: core.pluginHost,
		Runtime:          core.rt, Egress: core.policy, Getenv: os.Getenv, Log: log, Sink: events.LogSink{Log: log},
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
			AdmissionPool:      f.inferencePool,
			Signer:             core.pluginHost,
			Predicates:         core.pluginHost,
		}
		assembly.traces = &traces.Store{Pool: stores.pool, Limiter: stores.limiter, Auth: core.auth, Metrics: traces.NewMetrics()}
		assembly.deps.Cache = respcache.New(core.responseCache)
		assembly.deps.Business = core.business
		if stores.limiter != nil {
			var outagePolicy func() limitadmission.OutagePolicy
			if stores.outage != nil {
				outagePolicy = stores.outage.Policy
			}
			// Control-only processes also execute playground requests.
			assembly.deps.Admission = f.newAdmission(accounting, outagePolicy)
		}
	}
	if stores.limiter != nil && (c.Mode == Worker || c.Mode == All) {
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
		assembly.probeDeps.Admission = f.newAdmission(accounting, nil)
	}
	return assembly
}

func (f foundation) newAdmission(accounting *delivery.Delivery, policy func() limitadmission.OutagePolicy) *quota.Admission {
	stores := f.stores
	admission := quota.NewAdmission(stores.limiter, stores.shared.Fleet, policy, f.log)
	if accounting == nil {
		return admission
	}
	resourceStore := resources.NewRetainedStore(stores.pool)
	admission.PendingCostAccountingReady = stores.shared.Syncer.CheckOwnerAccounting
	admission.PendingCostOwnersReady = stores.shared.Syncer.CheckOwnersAccounting
	admission.PendingTokenAccountingReady = resourceStore.CheckPendingTokenOwner
	admission.PendingTokenOwnersReady = resourceStore.CheckPendingTokenOwners
	admission.CostAccountingReady = accounting.Check
	return admission
}
