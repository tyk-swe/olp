package kernel_test

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/resources"
)

func init() {
	kernel.RegisterGateway = func(k kernel.Assembly, stores kernel.SurfaceStores, mux *http.ServeMux) {
		gateway.Register(k, mux, gateway.SurfaceStores{
			ResourceStores: stores.ResourceStores,
			Lifecycle:      stores.Lifecycle,
			Gemini:         stores.Gemini,
			Staging:        stores.Staging,
		}, nil, nil)
	}
	kernel.RegisterBedrock = func(k kernel.Assembly, mux *http.ServeMux, store *resources.Store) {
		bedrock.Register(bedrock.Dependencies{
			Entry: k.Entry, Plan: k.Plan, Settle: k.Settle,
			Retained: k.Retained, Egress: k.Services.Egress, Infer: k.Inference.InferenceHandler,
		}, mux, store)
	}
}
