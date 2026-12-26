package native

import (
	"log/slog"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry    *kernel.Admission
	Plan     *kernel.Planner
	Settle   *kernel.Settlement
	Retained *kernel.Retained
	Sessions *kernel.Sessions
	Egress   *egress.Policy
	Log      *slog.Logger
	Infer    func(wire.Format, kernel.InferenceOptions) http.HandlerFunc
	Limits   func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
}

type surface struct{ kernel Dependencies }

func Register(k Dependencies, mux *http.ServeMux) {
	s := surface{kernel: k}
	mux.HandleFunc("POST /native/{dialect}/models/{model...}", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := modelpath.ParseSlug(r.PathValue("model"))
		if !ok {
			k.Entry.UnknownSurface(w, r)
			return
		}
		r.SetPathValue("model", slug)
		if family, ok := protocols.NativeGenerationFamily(r.PathValue("dialect")); ok {
			k.Infer(family, kernel.InferenceOptions{})(w, r)
			return
		}
		k.Infer("", kernel.InferenceOptions{Dialect: r.PathValue("dialect")})(w, r)
	})
	mux.HandleFunc("GET /native/{dialect}/sessions/{route...}", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := modelpath.ParseSlug(r.PathValue("route"))
		if !ok {
			k.Entry.UnknownSurface(w, r)
			return
		}
		r.SetPathValue("route", slug)
		s.duplex(w, r)
	})
	mux.HandleFunc("OPTIONS /native/", k.Entry.Preflight)
}
