package gemini

import (
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/models"
)

func Register(k *kernel.Server, mux *http.ServeMux, catalog *models.Handler, actions map[string]http.HandlerFunc) {
	mux.HandleFunc("POST /gemini/v1beta/decisions", k.InferenceHandler(wire.GeminiDecisions))
	for _, prefix := range []string{"/gemini/v1", "/gemini/v1beta"} {
		mux.HandleFunc("GET "+prefix+"/models", catalog.Native)
		mux.HandleFunc("GET "+prefix+"/models/{model}", catalog.Native)
		mux.HandleFunc("OPTIONS "+prefix+"/", k.Preflight)
		mux.HandleFunc(prefix+"/", k.UnknownSurface)
		mux.HandleFunc("POST "+prefix+"/models/{action}", func(w http.ResponseWriter, r *http.Request) {
			model, action, ok := strings.Cut(r.PathValue("action"), ":")
			if !ok {
				k.BeginRelease(w, r)
				fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown Gemini operation."), "gemini")
				return
			}
			var family wire.Format
			switch action {
			case "generateContent":
				family = wire.Gemini
			case "streamGenerateContent":
				family = wire.GeminiStream
			case "countTokens":
				family = wire.GeminiCount
			case "embedContent":
				family = wire.GeminiEmbeddings
			case "batchEmbedContents":
				family = wire.GeminiEmbeddingsBatch
			default:
				if handle, served := actions[action]; served {
					r.SetPathValue("model", model)
					handle(w, r)
					return
				}
				k.BeginRelease(w, r)
				fault.WriteSurfaceError(w, fault.NotFoundError("not_found", "Unknown Gemini operation."), "gemini")
				return
			}
			r.SetPathValue("model", model)
			k.InferenceHandler(family)(w, r)
		})
	}
}
