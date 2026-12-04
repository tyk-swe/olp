package nativeduplex

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/duplexrelay"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
)

var (
	errDuplexProviderError  = duplexrelay.ErrProviderError
	errDuplexProtocol       = duplexrelay.ErrProtocol
	errDuplexClientProtocol = duplexrelay.ErrClientProtocol
	errDuplexClientClosed   = duplexrelay.ErrClientClosed
	errDuplexIncomplete     = duplexrelay.ErrIncomplete
)

type surface struct{ kernel *kernel.Server }

func Register(k *kernel.Server, mux *http.ServeMux) {
	s := surface{kernel: k}
	mux.HandleFunc("GET /native/{dialect}/sessions/{route}", s.duplex)
}
