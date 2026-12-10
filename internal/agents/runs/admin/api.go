package admin

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
)

type API struct{ access *access.Server }

func NewAPI(a *access.Server) *API { return &API{access: a} }
func (s *API) Register(mux *http.ServeMux) {
	s.access.Route(mux, "GET /api/v1/agent-runs", s.listRuns)
	s.access.Route(mux, "GET /api/v1/agent-runs/{run_id}", s.getRun)
	s.access.Route(mux, "GET /api/v1/agent-runs/{run_id}/spans", s.listRunSpans)
}
