package anthropic

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Infer    func(wire.Format, kernel.InferenceOptions) http.HandlerFunc
	Limits   func(keyauthority.Authority, *kernel.Pin, *routing.Route) *fault.Error
}

type surface struct {
	kernel Dependencies
	pinned *resourcehttp.Service
	store  *resources.Store
	spool  *staging.Spool
}

func Register(k Dependencies, service *resourcehttp.Service, mux *http.ServeMux, catalog *models.Handler, store *resources.Store, spool *staging.Spool) {
	mux.HandleFunc("POST /anthropic/v1/messages", k.Infer(wire.Anthropic, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /anthropic/v1/messages/count_tokens", k.Infer(wire.AnthropicCount, kernel.InferenceOptions{}))
	mux.HandleFunc("GET /anthropic/v1/models", catalog.Native)
	mux.HandleFunc("GET /anthropic/v1/models/{model...}", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := modelpath.ParseSlug(r.PathValue("model"))
		if !ok {
			k.Entry.UnknownSurface(w, r)
			return
		}
		r.SetPathValue("model", slug)
		catalog.Native(w, r)
	})
	mux.HandleFunc("OPTIONS /anthropic/v1/", k.Entry.Preflight)
	mux.HandleFunc("/anthropic/v1/", k.Entry.UnknownSurface)

	if store == nil || spool == nil {
		return
	}
	s := surface{kernel: k, pinned: service, store: store, spool: spool}
	mux.HandleFunc("POST /anthropic/v1/files", s.uploadFile)
	mux.HandleFunc("GET /anthropic/v1/files", s.listFiles)
	mux.HandleFunc("GET /anthropic/v1/files/{id}", s.getFile)
	mux.HandleFunc("DELETE /anthropic/v1/files/{id}", s.deleteFile)
	mux.HandleFunc("GET /anthropic/v1/files/{id}/content", s.fileContent)
	mux.HandleFunc("POST /anthropic/v1/messages/batches", s.createBatch)
	mux.HandleFunc("GET /anthropic/v1/messages/batches", s.listBatches)
	mux.HandleFunc("GET /anthropic/v1/messages/batches/{id}", s.getBatch)
	mux.HandleFunc("DELETE /anthropic/v1/messages/batches/{id}", s.deleteBatch)
	mux.HandleFunc("POST /anthropic/v1/messages/batches/{id}/cancel", s.cancelBatch)
	mux.HandleFunc("GET /anthropic/v1/messages/batches/{id}/results", s.batchResults)
}

var stateRouteWording = resourcehttp.StateRouteWording{
	MissingRoute: "X-OLP-Route or params.model is required.",
	StrictRoute:  "Strict routes do not serve Anthropic files and batches.",
}

func (s surface) begin(w http.ResponseWriter, r *http.Request, family wire.Format, requireProviderState bool) (*kernel.Run, keyauthority.Authority, bool) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, family, requireProviderState)
	if !admitted {
		return x, authority, false
	}
	if err := validateFilesBeta(r.Header); err != nil {
		s.kernel.Entry.Gate.Release(r.Context())
		s.kernel.Entry.Refuse(x, w, err)
		return x, authority, false
	}
	return x, authority, true
}

type anthropicResource struct {
	family       wire.Format
	kind         string
	missing      string
	unreadable   string
	requiredBeta string
}

func (s surface) resourceCall(w http.ResponseWriter, r *http.Request, descriptor anthropicResource, use pinned.RetainedUse, op func(context.Context, *kernel.Run, *resources.Resource, *kernel.Pin) *fault.Error) {
	lookup := pinned.ResourceLookup{
		Kind: descriptor.kind, ID: r.PathValue("id"),
		Missing: descriptor.missing, Unreadable: descriptor.unreadable,
	}
	s.pinned.ServeResource(w, r, descriptor.family, true, s.begin, func(ctx context.Context, x *kernel.Run, authority keyauthority.Authority) (resourcehttp.ResourceTarget, *fault.Error) {
		var required []string
		if descriptor.requiredBeta != "" {
			required = []string{descriptor.requiredBeta}
		}
		headers, err := betaHeaders(r.Header, required...)
		if err != nil {
			return resourcehttp.ResourceTarget{}, err
		}
		x.Bindings.PinnedHeaders = headers
		return s.pinned.ResolveStateResource(ctx, x, authority, lookup, "anthropic", use)
	}, func(ctx context.Context, x *kernel.Run, _ keyauthority.Authority, target resourcehttp.ResourceTarget) *fault.Error {
		if err := mergeProviderBeta(x, target.Pin); err != nil {
			return err
		}
		return op(ctx, x, target.Resource, target.Pin)
	})
}
