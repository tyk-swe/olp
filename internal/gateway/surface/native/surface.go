package native

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

func Register(k *kernel.Server, mux *http.ServeMux) {
	mux.HandleFunc("POST /native/{dialect}/models/{model}", func(w http.ResponseWriter, r *http.Request) {
		if family, ok := protocols.NativeGenerationFamily(r.PathValue("dialect")); ok {
			k.InferenceOperationHandler(family, "")(w, r)
			return
		}
		k.InferenceOperationHandler("", r.PathValue("dialect"))(w, r)
	})
	mux.HandleFunc("OPTIONS /native/", k.Preflight)
}
