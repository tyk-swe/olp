package native

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/duplex"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

var (
	errDuplexProviderError  = duplex.ErrProviderError
	errDuplexProtocol       = duplex.ErrProtocol
	errDuplexClientProtocol = duplex.ErrClientProtocol
	errDuplexClientClosed   = duplex.ErrClientClosed
	errDuplexIncomplete     = duplex.ErrIncomplete
)

type surface struct{ kernel *kernel.Server }

func Register(k *kernel.Server, mux *http.ServeMux) {
	s := surface{kernel: k}
	mux.HandleFunc("POST /native/{dialect}/models/{model}", func(w http.ResponseWriter, r *http.Request) {
		if family, ok := protocols.NativeGenerationFamily(r.PathValue("dialect")); ok {
			k.InferenceOperationHandler(family, "")(w, r)
			return
		}
		k.InferenceOperationHandler("", r.PathValue("dialect"))(w, r)
	})
	mux.HandleFunc("GET /native/{dialect}/sessions/{route}", s.duplex)
	mux.HandleFunc("OPTIONS /native/", k.Preflight)
}
