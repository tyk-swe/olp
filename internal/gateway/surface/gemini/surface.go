package gemini

import (
	"log/slog"
	"net/http"
	"net/url"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Plan     *kernel.Planner
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Sessions *kernel.Sessions
	Egress   *egress.Policy
	Log      *slog.Logger
	Infer    func(wire.Format, kernel.InferenceOptions) http.HandlerFunc
	Limits   func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
}

type StateDeps struct {
	Pinned    *resourcehttp.Service
	Resources *resources.Store
	Gemini    *resources.GeminiStore
	Contracts *resources.ContractStore
	Spool     *staging.Spool
	Resolver  *resources.Resolver
	Admission snapshotInstaller
	Digester  batch.Digester
}

type liveSurface struct{ kernel Dependencies }

func Register(k Dependencies, mux *http.ServeMux, catalog *models.Handler, state StateDeps) {
	states := newStateSurface(k, state)
	mux.HandleFunc("POST /gemini/v1beta/decisions", k.Infer(wire.GeminiDecisions, kernel.InferenceOptions{Ingress: "gemini"}))
	interactions := interactionsSurface{kernel: k, store: state.Contracts, resolver: state.Resolver, admission: state.Admission}
	for _, prefix := range []string{"/gemini/v1", "/gemini/v1beta"} {
		interactions.register(mux, prefix+"/interactions")
		mux.HandleFunc("GET "+prefix+"/models", catalog.Native)
		mux.HandleFunc("GET "+prefix+"/models/{model...}", func(w http.ResponseWriter, r *http.Request) {
			slug, ok := modelpath.ParseSlug(r.PathValue("model"))
			if !ok {
				k.Entry.UnknownSurface(w, r)
				return
			}
			r.SetPathValue("model", slug)
			catalog.Native(w, r)
		})
		mux.HandleFunc("OPTIONS "+prefix+"/", k.Entry.Preflight)
		mux.HandleFunc(prefix+"/", k.Entry.UnknownSurface)
		mux.HandleFunc("POST "+prefix+"/models/{action...}", func(w http.ResponseWriter, r *http.Request) {
			model, action, ok := modelpath.ParseGeminiAction(r.PathValue("action"))
			if !ok {
				k.Entry.BeginRelease(w, r)
				fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown Gemini operation."), "gemini")
				return
			}
			var family wire.Format
			opts := kernel.InferenceOptions{Ingress: "gemini"}
			switch action {
			case "generateContent":
				family = wire.Gemini
			case "streamGenerateContent":
				jsonArray, err := parseStreamAlt(r.URL.RawQuery)
				if err != nil {
					k.Entry.BeginRelease(w, r)
					fault.WriteSurfaceError(w, err, "gemini")
					return
				}
				family = wire.GeminiStream
				opts.JSONArray = jsonArray
			case "countTokens":
				family = wire.GeminiCount
			case "embedContent":
				family = wire.GeminiEmbeddings
			case "batchEmbedContents":
				family = wire.GeminiEmbeddingsBatch
			case "batchGenerateContent":
				if states.configured() {
					r.SetPathValue("model", model)
					states.createBatch(w, r)
					return
				}
				k.Entry.BeginRelease(w, r)
				fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown Gemini operation."), "gemini")
				return
			default:
				k.Entry.BeginRelease(w, r)
				fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown Gemini operation."), "gemini")
				return
			}
			r.SetPathValue("model", model)
			k.Infer(family, opts)(w, r)
		})
	}

	states.register(mux)

	live := liveSurface{kernel: k}
	livePath := connectors.GeminiLiveMethod
	mux.HandleFunc("GET /gemini/ws/"+livePath, live.live)
	mux.HandleFunc("GET /ws/"+livePath, live.live)
	mux.HandleFunc("OPTIONS /gemini/ws/", k.Entry.Preflight)
}

func parseStreamAlt(rawQuery string) (bool, *fault.Error) {
	if rawQuery == "" {
		return true, nil
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		param := "query"
		return false, fault.InvalidRequest("invalid_request", "The query must be unambiguous URL-encoded parameters.", &param)
	}
	values, present := query["alt"]
	if !present {
		return true, nil
	}
	param := "alt"
	if len(values) != 1 {
		return false, fault.InvalidRequest("invalid_request", "Provide at most one alt query parameter ('json' or 'sse').", &param)
	}
	switch values[0] {
	case "json":
		return true, nil
	case "sse":
		return false, nil
	default:
		return false, fault.InvalidRequest("invalid_request", "Unsupported alt query parameter; use 'json' or 'sse'.", &param)
	}
}
