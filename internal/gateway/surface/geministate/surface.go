// Package geministate serves native Gemini files, resumable uploads and batches.
package geministate

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/managedbatch"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/resources"
)

type surface struct {
	kernel     *kernel.Server
	store      *resources.Store
	spool      *staging.Spool
	lineDigest func(string) ([]byte, bool)
}

type Surface struct {
	state surface
}

func New(k *kernel.Server, store *resources.Store, spool *staging.Spool, digester managedbatch.Digester) *Surface {
	if store == nil || spool == nil {
		return nil
	}
	return &Surface{
		state: surface{
			kernel:     k,
			store:      store,
			spool:      spool,
			lineDigest: managedbatch.LineDigest(digester),
		},
	}
}

var stateRouteWording = kernel.StateRouteWording{
	MissingRoute: "X-OLP-Route is required.",
	StrictRoute:  "Strict routes do not serve Gemini files.",
}

func (s *Surface) Actions() map[string]http.HandlerFunc {
	if s == nil || s.state.store == nil || s.state.spool == nil {
		return nil
	}
	return map[string]http.HandlerFunc{"batchGenerateContent": s.state.createBatch}
}

func (s *Surface) Register(mux *http.ServeMux) {
	if s == nil || s.state.store == nil || s.state.spool == nil {
		return
	}
	state := s.state
	mux.HandleFunc("OPTIONS /gemini/upload/", state.kernel.Preflight)
	mux.HandleFunc("OPTIONS /gemini/download/", state.kernel.Preflight)
	mux.HandleFunc("POST /gemini/upload/v1beta/files", state.startUpload)
	mux.HandleFunc("POST /gemini/upload/{session}", state.continueUpload)
	mux.HandleFunc("GET /gemini/v1beta/files", state.listFiles)
	mux.HandleFunc("GET /gemini/v1beta/files/{name}", state.getFile)
	mux.HandleFunc("DELETE /gemini/v1beta/files/{name}", state.deleteFile)
	mux.HandleFunc("GET /gemini/download/v1beta/files/{action}", state.downloadFile)
	for _, version := range []string{"v1", "v1beta"} {
		prefix := "/gemini/" + version + "/batches"
		mux.HandleFunc("GET "+prefix, state.listBatches)
		mux.HandleFunc("GET "+prefix+"/{name}", state.getBatch)
		mux.HandleFunc("POST "+prefix+"/{action}", state.cancelBatch)
		mux.HandleFunc("DELETE "+prefix+"/{name}", state.deleteBatch)
	}
}
