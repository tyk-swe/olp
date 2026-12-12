package retained

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/resources"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Refs     *refs.Service
}

type surface struct {
	kernel         Dependencies
	pinned         *resourcehttp.Service
	store          *resources.Store
	lifecycle      *resources.LifecycleStore
	retained       *resources.RetainedStore
	admission      *quota.Admission
	retrievalQuery http.HandlerFunc
}

func Register(k Dependencies, service *resourcehttp.Service, mux *http.ServeMux, store *resources.Store, lifecycle *resources.LifecycleStore, retained *resources.RetainedStore, admission *quota.Admission, retrievalQuery http.HandlerFunc) {
	if store == nil {
		return
	}
	s := surface{kernel: k, pinned: service, store: store, lifecycle: lifecycle, retained: retained, admission: admission, retrievalQuery: retrievalQuery}
	s.registerRetainedLifecycle(mux)
	s.registerRetainedGeneric(mux)
}
