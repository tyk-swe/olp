package native

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/gateway/modelpath"
	"github.com/tyk-swe/olp/internal/gateway/surface/resourcehttp"
)

type surface struct {
	kernel resourcehttp.SurfaceDependencies
}

func Register(k resourcehttp.SurfaceDependencies, mux *http.ServeMux) {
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
