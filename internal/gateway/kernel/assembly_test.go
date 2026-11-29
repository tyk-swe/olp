package kernel_test

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/surface/bedrock"
)

func init() {
	kernel.RegisterGateway = func(k *kernel.Server, deps kernel.Dependencies, mux *http.ServeMux) {
		gateway.Register(k, mux, deps, nil)
	}
	kernel.RegisterBedrock = bedrock.Register
}
