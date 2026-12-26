package bedrock

import (
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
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
	mux.HandleFunc("/bedrock/", k.Entry.UnknownSurface)
	if store == nil {
		return
	}
	s := surface{kernel: k}
	converse := k.Infer(wire.Bedrock, kernel.InferenceOptions{})
	mux.HandleFunc("POST /bedrock/model/{path...}", func(w http.ResponseWriter, r *http.Request) {
		model, op, err := modelpath.ParseBedrockOperation(r.PathValue("path"))
		if err != nil {
			if errors.Is(err, modelpath.ErrInvalidSlug) {
				k.Entry.BeginRelease(w, r)
				fault.WriteSurfaceError(w, fault.InvalidRequest("invalid_value", "model must name a published route slug.", nil), "bedrock")
				return
			}
			k.Entry.UnknownSurface(w, r)
			return
		}
		r.SetPathValue("model", model)
		switch op {
		case modelpath.BedrockConverse, modelpath.BedrockConverseStream:
			converse(w, r)
		case modelpath.BedrockInvoke:
			s.invoke(w, r)
		case modelpath.BedrockInvokeStream:
			s.invokeStream(w, r)
		default:
			k.Entry.UnknownSurface(w, r)
		}
	})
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
