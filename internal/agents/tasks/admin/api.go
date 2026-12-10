package admin

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
)

type API struct{ access *access.Server }

func NewAPI(a *access.Server) *API { return &API{access: a} }
func (s *API) Register(mux *http.ServeMux) {
	s.access.Route(mux, "GET /api/v1/a2a-tasks", s.listTasks)
	s.access.Route(mux, "GET /api/v1/a2a-tasks/{task_id}", s.getTask)
}
