package main

import (
	"context"
	"os"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/probes"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/delivery"
	"github.com/tyk-swe/olp/internal/usage/ingest"
)

// Public requests and health probes each get their own admission state and
// workflow ledger. They report spending through the same producer epoch.
func (f foundation) gatewayOptions(accounting *delivery.Delivery, outage *admission.OutagePolicyWatcher) kernel.Options {
	stores, core := f.stores, f.core
	deps := kernel.Options{
		GuardrailPlugins: core.pluginHost,
		Runtime:          core.rt, Egress: core.policy, Getenv: os.Getenv, Log: f.log,
		Sink: events.LogSink{Log: f.log}, Business: core.business,
		Digester: core.rt, BudgetAuthority: core.rt, TaskAttemptAdmitter: core.rt,
		TaskCapabilityAuthenticator: core.rt, DelegationReauthenticator: core.rt,
	}
	if accounting == nil {
		return deps
	}

	var policy func() admission.OutagePolicy
	if outage != nil {
		policy = outage.Policy
	}
	retained := resources.NewRetainedStore(stores.pool)
	deps.Admission = quota.NewAdmission(stores.limiter, stores.fleet, policy, f.log)
	deps.Admission.PendingCostAccountingReady = stores.syncer.CheckOwnerAccounting
	deps.Admission.PendingCostOwnersReady = stores.syncer.CheckOwnersAccounting
	deps.Admission.PendingTokenAccountingReady = retained.CheckPendingTokenOwner
	deps.Admission.PendingTokenOwnersReady = retained.CheckPendingTokenOwners
	deps.Admission.CostAccountingReady = accounting.Check
	deps.Debits = &workflow.Ledger{
		Session: debits.NewSession(stores.debitStore, stores.syncer),
		SettleWorkflow: func(ctx context.Context, event *usage.Event, attempt int) ([]limits.Snapshot, error) {
			return ingest.PersistWorkflowAttempt(ctx, stores.pool, event, attempt)
		},
	}
	deps.Sink = &events.AccountingSink{Delivery: accounting, Next: deps.Sink}
	return deps
}

func (f foundation) gatewayConfig() kernel.Config {
	c := f.config
	return kernel.Config{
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
		Signer:             f.core.pluginHost,
		Predicates:         f.core.pluginHost,
	}
}

func (f foundation) prober(accounting *delivery.Delivery) *probes.Prober {
	deps := f.gatewayOptions(accounting, nil)
	probe := kernel.New(deps, kernel.Config{
		Region:           f.config.Region,
		MaxInFlight:      1,
		MaxResponseBytes: f.config.Egress.MaxResponseBytes,
		MaxEventBytes:    f.config.Egress.MaxEventBytes,
		Signer:           f.core.pluginHost,
	}).Inference
	return &probes.Prober{Generate: probe.ProbeGeneration, Now: probe.Now, Log: probe.Log, Runtime: deps.Runtime, Admission: deps.Admission}
}
