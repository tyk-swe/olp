package kernel_test

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
	"github.com/tyk-swe/olp/internal/gateway/surface/openai"
	"github.com/tyk-swe/olp/internal/gateway/surface/retained"
)

func init() {
	kernel.RegisterGateway = func(k *kernel.Server, deps kernel.Dependencies, mux *http.ServeMux) {
		gateway.Register(k, mux, deps, nil, nil)
	}
	kernel.RegisterBedrock = bedrock.Register
	kernel.StreamStoredResponseTest = openai.StreamStoredResponse
	kernel.RetainedDispatchTest = func(k *kernel.Server, deps kernel.Dependencies, w http.ResponseWriter, r *http.Request, req kernel.RetainedDispatchRequest) int {
		return retained.Dispatch(k, deps.Resources, deps.Lifecycle, deps.Retained)(w, r, req)
	}
}
