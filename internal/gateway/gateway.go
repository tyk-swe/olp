package gateway

import (
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/codeforward"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/surface/anthropic"
	"github.com/tyk-swe/olp/internal/gateway/surface/anthropicstate"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/cloudbatches"
	"github.com/tyk-swe/olp/internal/gateway/surface/gemini"
	"github.com/tyk-swe/olp/internal/gateway/surface/geminiinteractions"
	"github.com/tyk-swe/olp/internal/gateway/surface/geminilive"
	"github.com/tyk-swe/olp/internal/gateway/surface/geministate"
	"github.com/tyk-swe/olp/internal/gateway/surface/guardrails"
	"github.com/tyk-swe/olp/internal/gateway/surface/media"
	"github.com/tyk-swe/olp/internal/gateway/surface/native"
	"github.com/tyk-swe/olp/internal/gateway/surface/nativeduplex"
	"github.com/tyk-swe/olp/internal/gateway/surface/openai"
	"github.com/tyk-swe/olp/internal/gateway/surface/openaistate"
	"github.com/tyk-swe/olp/internal/gateway/surface/passthrough"
	"github.com/tyk-swe/olp/internal/gateway/surface/realtime"
	"github.com/tyk-swe/olp/internal/gateway/surface/retained"
	"github.com/tyk-swe/olp/internal/gateway/surface/retrieval"
	"github.com/tyk-swe/olp/internal/gateway/traceingest"
)

func Register(k *kernel.Server, mux *http.ServeMux, deps kernel.Dependencies, mediaDeps *media.Deps, traces *traceingest.Store) {
	catalog := models.New(models.Dependencies{
		Gate:     k.Gate,
		Begin:    k.BeginRelease,
		Now:      k.Now,
		Workflow: k.WorkflowCapability,
	})
	geminiState := geministate.New(k, deps.Resources, deps.Staging, deps.Digester)
	openai.Register(k, mux, deps, catalog, traces)
	anthropic.Register(k, mux, catalog)
	gemini.Register(k, mux, catalog, geminiState.Actions())
	native.Register(k, mux)
	anthropicstate.Register(k, mux, deps.Resources, deps.Staging)
	cloudbatches.Register(k, mux, deps.Resources)
	geminiinteractions.Register(k, mux, deps.Resources, deps.Resolver, deps.Admission)
	geminiState.Register(mux)
	guardrails.Register(k, mux)
	geminilive.Register(k, mux)
	retrieval.Register(k, mux, deps.Resources)
	retained.Register(k, mux, deps.Resources, deps.Admission, retrieval.Handler(k, deps.Resources))
	media.Register(k, mux, mediaDeps, deps.Staging, deps.Admission)
	nativeduplex.Register(k, mux)
	openaistate.Register(k, mux, deps.Resources, deps.Staging, deps.Batches, deps.Digester, openaistate.RetainedHooks{
		DigestBody: retained.BodyDigest(k),
		Dispatch:   retained.Dispatch(k, deps.Resources),
	})
	passthrough.Register(k, mux)
	bedrock.Register(k, mux, deps.Resources)
	realtime.Register(k, mux, deps.Resources)
}

func RegisterCode(k *kernel.Server, mux *http.ServeMux, deps kernel.Dependencies, services *codeforward.Services) {
	if services == nil || services.Ledger == nil || services.Authorizer == nil {
		return
	}
	codeforward.New(codeforward.Dependencies{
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
