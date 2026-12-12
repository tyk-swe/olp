package native

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

type surface struct{ kernel *kernel.Server }

func Register(k *kernel.Server, mux *http.ServeMux) {
	s := surface{kernel: k}
	mux.HandleFunc("POST /native/{dialect}/models/{model}", func(w http.ResponseWriter, r *http.Request) {
		if family, ok := protocols.NativeGenerationFamily(r.PathValue("dialect")); ok {
			k.Inference.InferenceHandler(family, kernel.InferenceOptions{})(w, r)
			return
		}
		k.Inference.InferenceHandler("", kernel.InferenceOptions{Dialect: r.PathValue("dialect")})(w, r)
	})
	mux.HandleFunc("GET /native/{dialect}/sessions/{route}", s.duplex)
	mux.HandleFunc("OPTIONS /native/", k.Entry.Preflight)
}
