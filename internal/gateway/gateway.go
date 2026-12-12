package gateway

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/code"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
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
}

func Register(k *kernel.Server, mux *http.ServeMux, stores SurfaceStores, mediaDeps *media.Deps, traceStore *traces.Store) {
	var uploads *staging.Admission
	if stores.Staging != nil {
		uploads = staging.NewAdmission(stores.Staging.CapacityBytes())
	}
	pins := resourcehttp.New(k, stores.Staging, uploads)
	catalog := models.New(models.Dependencies{
		Gate:     k.Gate,
		Begin:    k.Entry.BeginRelease,
		Now:      k.Now,
		Workflow: k.Inference.WorkflowCapability,
	})
	openai.New(k, pins, stores.Resources, stores.Contracts, stores.Lifecycle, stores.Gemini, stores.Staging, stores.Batches, openai.RetainedHooks{
		DigestBody: retained.BodyDigest(pins),
		Dispatch:   retained.Dispatch(k, pins, stores.Resources, stores.Lifecycle, stores.Retained),
	}).Register(mux, catalog, traceStore)
	anthropic.Register(k, pins, mux, catalog, stores.Resources, stores.Staging)
	gemini.Register(k, pins, mux, catalog, stores.Resources, stores.Gemini, stores.Contracts, stores.Staging, stores.Resolver, k.Admission, k.Digester)
	native.Register(k, mux)
	batches.Register(k, pins, mux, stores.Resources)
	guardrails.Register(k, mux)
	retrieval.Register(k, pins, mux, stores.Resources)
	retained.Register(k, pins, mux, stores.Resources, stores.Lifecycle, stores.Retained, k.Admission, retrieval.Handler(k, pins, stores.Resources))
	media.Register(k, pins, mux, mediaDeps, stores.Staging, k.Admission)
	passthrough.Register(k, mux)
	bedrock.Register(k, mux, stores.Resources)
	realtime.Register(k, mux, stores.Resources)
}

func RegisterCode(k *kernel.Server, mux *http.ServeMux, services *code.Services) {
	if services == nil || services.Ledger == nil || services.Authorizer == nil {
		return
	}
	code.New(code.Dependencies{
		Digester:      k.Digester,
		Services:      *services,
		Runtime:       k.Runtime,
		Sink:          k.Sink,
		Admission:     k.Admission,
		Gate:          k.Gate,
		Egress:        k.Egress,
		Auth:          k.Services.Auth(),
		Log:           k.Log,
		Now:           k.Now,
		MaxBodyBytes:  k.Config.MaxBodyBytes,
		HeaderTimeout: kernel.UpstreamHeaderTimeout,
	}).Register(mux)
}
