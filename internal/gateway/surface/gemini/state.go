package gemini

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/batch"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
)

type stateSurface struct {
	kernel     resourcehttp.SurfaceDependencies
	pinned     *resourcehttp.Service
	store      *resources.Store
	gemini     *resources.GeminiStore
	contracts  *resources.ContractStore
	spool      *staging.Spool
	lineDigest func(string) ([]byte, bool)
}

func newStateSurface(k resourcehttp.SurfaceDependencies, state StateDeps) stateSurface {
	return stateSurface{
		kernel:     k,
		pinned:     state.Pinned,
		store:      state.Resources,
		gemini:     state.Gemini,
		contracts:  state.Contracts,
		spool:      state.Spool,
		lineDigest: batch.LineDigest(state.Digester),
	}
}

func (s stateSurface) configured() bool {
	return s.store != nil && s.spool != nil
}

var stateRouteWording = resourcehttp.StateRouteWording{
	MissingRoute: "X-OLP-Route is required.",
	StrictRoute:  "Strict routes do not serve Gemini files.",
}

func (s stateSurface) register(mux *http.ServeMux) {
	if !s.configured() {
		return
	}
	mux.HandleFunc("OPTIONS /gemini/upload/", s.kernel.Entry.Preflight)
	mux.HandleFunc("OPTIONS /gemini/download/", s.kernel.Entry.Preflight)
	mux.HandleFunc("POST /gemini/upload/v1beta/files", s.startUpload)
	mux.HandleFunc("POST /gemini/upload/{session}", s.continueUpload)
	mux.HandleFunc("GET /gemini/v1beta/files", s.listFiles)
	mux.HandleFunc("GET /gemini/v1beta/files/{name}", s.getFile)
	mux.HandleFunc("DELETE /gemini/v1beta/files/{name}", s.deleteFile)
	mux.HandleFunc("GET /gemini/download/v1beta/files/{action}", s.downloadFile)
	for _, version := range []string{"v1", "v1beta"} {
		prefix := "/gemini/" + version + "/batches"
		mux.HandleFunc("GET "+prefix, s.listBatches)
		mux.HandleFunc("GET "+prefix+"/{name}", s.getBatch)
		mux.HandleFunc("POST "+prefix+"/{action}", s.cancelBatch)
		mux.HandleFunc("DELETE "+prefix+"/{name}", s.deleteBatch)
	}
}
