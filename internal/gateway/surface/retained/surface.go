package retained

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/resources"
)

type surface struct {
	kernel         *kernel.Server
	pinned         *resourcehttp.Service
	store          *resources.Store
	lifecycle      *resources.LifecycleStore
	retained       *resources.RetainedStore
	admission      *quota.Admission
	retrievalQuery http.HandlerFunc
}

func Register(k *kernel.Server, service *resourcehttp.Service, mux *http.ServeMux, store *resources.Store, lifecycle *resources.LifecycleStore, retained *resources.RetainedStore, admission *quota.Admission, retrievalQuery http.HandlerFunc) {
	if store == nil {
		return
	}
	s := surface{kernel: k, pinned: service, store: store, lifecycle: lifecycle, retained: retained, admission: admission, retrievalQuery: retrievalQuery}
	s.registerRetainedLifecycle(mux)
	s.registerRetainedGeneric(mux)
}
