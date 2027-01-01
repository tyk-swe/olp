package gateway

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/tyk-swe/olp/internal/gateway/code"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/logs"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/surface/anthropic"
	"github.com/tyk-swe/olp/internal/gateway/surface/batches"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/gemini"
	"github.com/tyk-swe/olp/internal/gateway/surface/guardrails"
	"github.com/tyk-swe/olp/internal/gateway/surface/media"
	"github.com/tyk-swe/olp/internal/gateway/surface/native"
	"github.com/tyk-swe/olp/internal/gateway/surface/openai"
	"github.com/tyk-swe/olp/internal/gateway/surface/passthrough"
	"github.com/tyk-swe/olp/internal/gateway/surface/realtime"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/gateway/surface/retained"
	"github.com/tyk-swe/olp/internal/gateway/surface/retrieval"
	"github.com/tyk-swe/olp/internal/gateway/traces"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
)

type SurfaceStores struct {
	kernel.ResourceStores
	Lifecycle *resources.LifecycleStore
	Gemini    *resources.GeminiStore
	Staging   *staging.Spool
	LogStore  *logs.Store
}

func Register(k kernel.Assembly, mux *http.ServeMux, stores SurfaceStores, mediaDeps *media.Deps, traceStore *traces.Store) {
	var uploads *staging.Admission
	if stores.Staging != nil {
		uploads = staging.NewAdmission(stores.Staging.CapacityBytes())
	}
	pins := resourcehttp.New(resourcehttp.Dependencies{
		Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
		Log: k.Services.Log,
	}, stores.Staging, uploads)
	catalog := models.New(models.Dependencies{
		Gate:     k.Entry.Gate,
		Begin:    k.Entry.BeginRelease,
		Now:      k.Entry.Now,
		Workflow: k.Inference.WorkflowCapability,
	})
	retainedDeps := retained.Dependencies{
		Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
		Refs: k.Settle.Refs,
	}
	retrievalDeps := retrieval.Dependencies{
		Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
	}
	openai.New(openai.Dependencies{
		Entry: k.Entry, CheckRouteFidelity: k.Plan.CheckRouteFidelity,
		Settle: k.Settle, Limits: k.Services.UnboundedPinLimits, Retained: k.Retained,
		Infer: k.Inference.InferenceHandler, AuthorizeContinuation: k.Inference.AuthorizeContinuation,
		WriteContinuationPayload: k.Inference.WriteContinuationPayload,
		Egress:                   k.Services.Egress, Refs: k.Settle.Refs,
		Digester: k.Services.Digester, Runtime: k.Entry.Runtime, LogStore: stores.LogStore, Log: k.Services.Log,
	}, openai.Stores{
		Pinned: pins, Resources: stores.Resources, Contracts: stores.Contracts,
		Lifecycle: stores.Lifecycle, Gemini: stores.Gemini, Spool: stores.Staging, Batches: stores.Batches,
	}, openai.RetainedHooks{
		DigestBody: retained.BodyDigest(pins),
		Dispatch:   retained.Dispatch(retainedDeps, pins, stores.Resources, stores.Lifecycle, stores.Retained),
	}).Register(mux, catalog, traceStore)
	anthropic.Register(anthropic.Dependencies{
		Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
		Infer: k.Inference.InferenceHandler, Limits: k.Services.UnboundedPinLimits,
	}, pins, mux, catalog, stores.Resources, stores.Staging)
	surfaceDeps := resourcehttp.SurfaceDependencies{
		Entry: k.Entry, Plan: k.Plan, Settle: k.Settle,
		Retained: k.Retained, Sessions: k.Sessions, Egress: k.Services.Egress,
		Log: k.Services.Log, Infer: k.Inference.InferenceHandler, Limits: k.Services.UnboundedPinLimits,
	}
	gemini.Register(surfaceDeps, mux, catalog, gemini.StateDeps{
		Pinned: pins, Resources: stores.Resources, Gemini: stores.Gemini, Contracts: stores.Contracts,
		Spool: stores.Staging, Resolver: stores.Resolver, Admission: k.Entry.Quota, Digester: k.Services.Digester,
	})
	native.Register(surfaceDeps, mux)
	batches.Register(batches.Dependencies{
		Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
		Limits: k.Services.UnboundedPinLimits,
	}, pins, mux, stores.Resources)
	guardrails.Register(guardrails.Dependencies{
		Settle: k.Settle, NewRequest: k.Inference.NewGuardrailCall, StartSession: k.Inference.StartGuardrailSession, Gate: k.Entry.Gate,
	}, mux)
	retrieval.Register(retrievalDeps, pins, mux, stores.Resources)
	retained.Register(retainedDeps, pins, mux, stores.Resources, stores.Lifecycle, stores.Retained, k.Entry.Quota, retrieval.Handler(retrievalDeps, pins, stores.Resources))
	media.Register(media.Dependencies{
		Entry: k.Entry, Plan: k.Plan, Execute: k.Execute,
		Settle: k.Settle, ResolveSlotSecrets: k.Services.ResolveSlotSecrets, Log: k.Services.Log,
	}, pins, mux, mediaDeps, stores.Staging, k.Entry.Quota)
	passthrough.Register(passthrough.Dependencies{
		Entry: k.Entry, Execute: k.Execute, Settle: k.Settle,
		Retained: k.Retained, Egress: k.Services.Egress,
	}, mux)
	bedrock.Register(bedrock.Dependencies{
		Entry: k.Entry, Plan: k.Plan, Settle: k.Settle,
		Retained: k.Retained, Egress: k.Services.Egress, Infer: k.Inference.InferenceHandler,
	}, mux, stores.Resources)
	realtime.Register(realtime.Dependencies{
		Entry: k.Entry, Plan: k.Plan, Settle: k.Settle,
		Retained: k.Retained, Sessions: k.Sessions, Egress: k.Services.Egress,
		Log: k.Services.Log, Limits: k.Services.UnboundedPinLimits, PinEligibility: k.Services.PinEligibility,
	}, mux, stores.Resources)
}

func RegisterCode(entry *kernel.Admission, runtime *kernel.Services, mux *http.ServeMux, services *code.Services) prometheus.Collector {
	if services == nil || services.Ledger == nil || services.Authorizer == nil {
		return nil
	}
	forwarder := code.New(code.Dependencies{
		Digester:      runtime.Digester,
		Business:      runtime.Business,
		Services:      *services,
		Runtime:       entry.Runtime,
		Sink:          runtime.Sink,
		Admission:     entry.Quota,
		Gate:          entry.Gate,
		Egress:        runtime.Egress,
		Auth:          runtime.Auth(),
		Log:           runtime.Log,
		Now:           entry.Now,
		MaxBodyBytes:  entry.Config.MaxBodyBytes,
		HeaderTimeout: kernel.UpstreamHeaderTimeout,
	})
	forwarder.Register(mux)
	return forwarder.Metrics()
}
