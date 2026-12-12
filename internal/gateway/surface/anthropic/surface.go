package anthropic

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
)

type surface struct {
	kernel *kernel.Server
	pinned *resourcehttp.Service
	store  *resources.Store
	spool  *staging.Spool
}

func Register(k *kernel.Server, service *resourcehttp.Service, mux *http.ServeMux, catalog *models.Handler, store *resources.Store, spool *staging.Spool) {
	mux.HandleFunc("POST /anthropic/v1/messages", k.Inference.InferenceHandler(wire.Anthropic, kernel.InferenceOptions{}))
	mux.HandleFunc("POST /anthropic/v1/messages/count_tokens", k.Inference.InferenceHandler(wire.AnthropicCount, kernel.InferenceOptions{}))
	mux.HandleFunc("GET /anthropic/v1/models", catalog.Native)
	mux.HandleFunc("GET /anthropic/v1/models/{model}", catalog.Native)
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

func (s surface) begin(w http.ResponseWriter, r *http.Request, family wire.Format, requireProviderState bool) (*kernel.Call, keyauthority.Authority, bool) {
	x, authority, admitted := s.kernel.Entry.StateBegin(w, r, family, requireProviderState)
	if !admitted {
		return x, authority, false
	}
	if err := validateFilesBeta(r.Header); err != nil {
		s.kernel.Gate.Release(r.Context())
		s.kernel.Entry.Refuse(x, w, err)
		return x, authority, false
	}
	return x, authority, true
}
