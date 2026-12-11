package kernel_test

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/gateway/surface/retained"
)

func init() {
	kernel.RegisterGateway = func(k *kernel.Server, stores kernel.SurfaceStores, mux *http.ServeMux) {
		gateway.Register(k, mux, gateway.SurfaceStores(stores), nil, nil)
	}
	kernel.RegisterBedrock = bedrock.Register
	kernel.RetainedDispatchTest = func(k *kernel.Server, stores kernel.SurfaceStores, w http.ResponseWriter, r *http.Request, req kernel.RetainedDispatchRequest) int {
		return retained.Dispatch(k, resourcehttp.New(k, stores.Staging, nil), stores.Resources, stores.Lifecycle, stores.Retained)(w, r, resourcehttp.RetainedDispatchRequest(req))
	}
}
