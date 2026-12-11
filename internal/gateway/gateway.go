package gateway

import (
	"net/http"
	"time"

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
)

func Register(k *kernel.Server, mux *http.ServeMux, deps kernel.Dependencies, mediaDeps *media.Deps, traceStore *traces.Store) {
	pins := resourcehttp.New(k, deps.Staging, deps.Uploads)
	catalog := models.New(models.Dependencies{
		Gate:     k.Gate,
		Begin:    k.BeginRelease,
		Now:      k.Now,
		Workflow: k.WorkflowCapability,
	})
	openai.Register(k, pins, mux, deps, catalog, traceStore, openai.RetainedHooks{
		DigestBody: retained.BodyDigest(pins),
		Dispatch:   retained.Dispatch(k, pins, deps.Resources, deps.Lifecycle, deps.Retained),
	})
	anthropic.Register(k, pins, mux, catalog, deps.Resources, deps.Staging)
	gemini.Register(k, pins, mux, catalog, deps.Resources, deps.Gemini, deps.Contracts, deps.Staging, deps.Resolver, deps.Admission, deps.Digester)
	native.Register(k, mux)
	batches.Register(k, pins, mux, deps.Resources)
	guardrails.Register(k, mux)
	retrieval.Register(k, pins, mux, deps.Resources)
	retained.Register(k, pins, mux, deps.Resources, deps.Lifecycle, deps.Retained, deps.Admission, retrieval.Handler(k, pins, deps.Resources))
	media.Register(k, pins, mux, mediaDeps, deps.Staging, deps.Admission)
	passthrough.Register(k, mux)
	bedrock.Register(k, mux, deps.Resources)
	realtime.Register(k, mux, deps.Resources)
}

func RegisterCode(k *kernel.Server, mux *http.ServeMux, deps kernel.Dependencies, services *code.Services) {
	if services == nil || services.Ledger == nil || services.Authorizer == nil {
		return
	}
	code.New(code.Dependencies{
		Digester:      deps.Digester,
		Services:      *services,
		Runtime:       deps.Runtime,
		Sink:          deps.Sink,
		Admission:     deps.Admission,
		Gate:          k.Gate,
		Egress:        deps.Egress,
		Auth:          k.Auth(),
		Log:           deps.Log,
		Now:           time.Now,
		MaxBodyBytes:  k.Config.MaxBodyBytes,
		HeaderTimeout: kernel.UpstreamHeaderTimeout,
	}).Register(mux)
}
