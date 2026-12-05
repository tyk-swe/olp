package openai

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/delegation"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
	"github.com/tyk-swe/olp/internal/gateway/traceingest"
)

func Register(k *kernel.Server, mux *http.ServeMux, deps kernel.Dependencies, catalog *models.Handler, traces *traceingest.Store) {
	mux.Handle("POST /v1/delegations", delegation.New(delegation.Dependencies{
		Gate:  k.Gate,
		Keys:  deps.Runtime,
		Begin: func(w http.ResponseWriter, r *http.Request) { k.BeginRelease(w, r) },
	}))
	mux.Handle("POST /v1/traces", traceingest.New(deps.Runtime, k.Config.TrustedProxies, traces))
	mux.HandleFunc("POST /v1/chat/completions", k.InferenceHandler(wire.Chat))
	mux.HandleFunc("POST /v1/responses", k.InferenceHandler(wire.Responses))
	mux.HandleFunc("POST /v1/completions", k.InferenceHandler(wire.Completions))
	mux.HandleFunc("POST /v1/decisions", k.InferenceHandler(wire.Decisions))
	mux.HandleFunc("POST /v1/ocr", k.InferenceHandler(wire.OCR))
	mux.HandleFunc("POST /v1/search", k.InferenceHandler(wire.Search))
	mux.HandleFunc("POST /v1/systemone", k.InferenceHandler(wire.SystemOne))
	mux.HandleFunc("POST /v1/responses/input_tokens", k.InferenceHandler(wire.InputTokens))
	mux.HandleFunc("POST /v1/embeddings", k.InferenceHandler(wire.Embeddings))
	mux.HandleFunc("POST /v1/rerank", k.InferenceHandler(wire.Rerank))
	mux.HandleFunc("POST /v1/moderations", k.InferenceHandler(wire.Moderation))
	mux.HandleFunc("GET /v1/models", catalog.List)
	mux.HandleFunc("GET /v1/models/{model}", catalog.Get)
	mux.HandleFunc("OPTIONS /v1/", k.Preflight)
	mux.HandleFunc("/v1/", k.Unknown)
}
