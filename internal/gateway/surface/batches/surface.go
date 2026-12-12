package batches

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Limits   func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
}

type surface struct {
	kernel Dependencies
	pinned *resourcehttp.Service
	store  *resources.Store
}

func Register(k Dependencies, service *resourcehttp.Service, mux *http.ServeMux, store *resources.Store) {
	if store == nil {
		return
	}
	s := surface{kernel: k, pinned: service, store: store}
	mux.HandleFunc("POST /native/{dialect}/batch-jobs", s.create)
	mux.HandleFunc("GET /native/{dialect}/batch-jobs", s.list)
	mux.HandleFunc("GET /native/{dialect}/batch-jobs/{id}", s.get)
	mux.HandleFunc("POST /native/{dialect}/batch-jobs/{id}/cancel", s.cancel)
}

func (s surface) fail(x *kernel.Run, w http.ResponseWriter, e *fault.Error) {
	s.kernel.Entry.RefuseOn(x, w, e, "openai")
}
