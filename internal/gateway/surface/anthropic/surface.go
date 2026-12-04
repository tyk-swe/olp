package anthropic

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
)

func Register(k *kernel.Server, mux *http.ServeMux, catalog *models.Handler) {
	mux.HandleFunc("POST /anthropic/v1/messages", k.InferenceHandler(wire.Anthropic))
	mux.HandleFunc("POST /anthropic/v1/messages/count_tokens", k.InferenceHandler(wire.AnthropicCount))
	mux.HandleFunc("GET /anthropic/v1/models", catalog.Native)
	mux.HandleFunc("GET /anthropic/v1/models/{model}", catalog.Native)
	mux.HandleFunc("OPTIONS /anthropic/v1/", k.Preflight)
	mux.HandleFunc("/anthropic/v1/", k.UnknownSurface)
}
