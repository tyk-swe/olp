package kernel_test

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/openaistate"
	"github.com/tyk-swe/olp/internal/gateway/surface/retained"
	"github.com/tyk-swe/olp/internal/resources"
)

func init() {
	kernel.RegisterGateway = func(k *kernel.Server, deps kernel.Dependencies, mux *http.ServeMux) {
		gateway.Register(k, mux, deps, nil, nil)
	}
	kernel.RegisterBedrock = bedrock.Register
	kernel.StreamStoredResponseTest = openaistate.StreamStoredResponse
	kernel.RetainedDispatchTest = func(k *kernel.Server, store *resources.Store, w http.ResponseWriter, r *http.Request, req kernel.RetainedDispatchRequest) int {
		return retained.Dispatch(k, store)(w, r, req)
	}
}
