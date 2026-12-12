package bedrock

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Plan     *kernel.Planner
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Egress   *egress.Policy
	Infer    func(wire.Format, kernel.InferenceOptions) http.HandlerFunc
}

type surface struct {
	kernel Dependencies
}

func Register(k Dependencies, mux *http.ServeMux, store *resources.Store) {
	mux.HandleFunc("OPTIONS /bedrock/", k.Entry.Preflight)
	mux.HandleFunc("/bedrock/", k.Entry.Unknown)
	if store == nil {
		return
	}
	s := surface{kernel: k}
	converse := k.Infer(wire.Bedrock, kernel.InferenceOptions{})
	mux.HandleFunc("POST /bedrock/model/{model}/converse", converse)
	mux.HandleFunc("POST /bedrock/model/{model}/converse-stream", converse)
	mux.HandleFunc("POST /bedrock/model/{model}/invoke", s.invoke)
	mux.HandleFunc("POST /bedrock/model/{model}/invoke-with-response-stream", s.invokeStream)
}

func qualified(p *routing.Provider, model, operation, mode string) bool {
	return p.Kind == "bedrock" &&
		p.Connector().Supports(operation, "bedrock", mode) &&
		p.Supports(model, operation, "bedrock", mode)
}

func (s surface) invoke(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, "unary", "invoke")
}

func (s surface) invokeStream(w http.ResponseWriter, r *http.Request) {
	s.serve(w, r, "streaming", "invoke-with-response-stream")
}
