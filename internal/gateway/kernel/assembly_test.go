package kernel_test

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
	"github.com/tyk-swe/olp/internal/gateway/surface/retained"
	"github.com/tyk-swe/olp/internal/resources"
)

func init() {
	kernel.RegisterGateway = func(k kernel.Assembly, stores kernel.SurfaceStores, mux *http.ServeMux) {
		gateway.Register(k, mux, gateway.SurfaceStores(stores), nil, nil)
	}
	kernel.RegisterBedrock = func(k kernel.Assembly, mux *http.ServeMux, store *resources.Store) {
		bedrock.Register(bedrock.Dependencies{
			Entry: k.Entry, Plan: k.Plan, Settle: k.Settle,
			Retained: k.Retained, Egress: k.Services.Egress, Infer: k.Inference.InferenceHandler,
		}, mux, store)
	}
	kernel.RetainedDispatchTest = func(k kernel.Assembly, stores kernel.SurfaceStores, w http.ResponseWriter, r *http.Request, req kernel.RetainedDispatchRequest) int {
		return retained.Dispatch(retained.Dependencies{
			Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
			Refs: k.Settle.Refs,
		}, resourcehttp.New(resourcehttp.Dependencies{
			Entry: k.Entry, Settle: k.Settle, Retained: k.Retained,
			Log: k.Services.Log,
		}, stores.Staging, nil), stores.Resources, stores.Lifecycle, stores.Retained)(w, r, resourcehttp.RetainedDispatchRequest(req))
	}
}
