package simulate

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

type Config struct {
	Region              string
	DurableContinuation bool
	Inputs              func() *signals.Inputs
	Workflows           mcp.WorkflowResolver
	Release             func() *release.Release
	InlineMedia         protocols.InlineMediaLimits
	Supply              routing.SupplyReader
	Fleet               interface {
		Circuits(ctx context.Context, now time.Time) (map[string]time.Time, error)
	}
}

type Server struct {
	access *access.Server
	config Config
}

func NewAPI(server *access.Server, config Config) *Server {
	return &Server{access: server, config: config}
}

func (s *Server) Register(mux *http.ServeMux) {
	s.access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/simulate", s.simulateDraft, access.MaxBody(1<<20))
	s.access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/check-fixtures", s.checkFixtures, access.MaxBody(maxFixtureFileBytes))
	s.access.Route(mux, "POST /api/v1/routing/simulate", s.simulateRouting, access.MaxBody(1<<20))
	preview := guardrailPreviewAPI{serving: s.config.Release, query: s.access.Pool.QueryRow}
	s.access.Route(mux, "GET /api/v1/guardrails/preview", preview.handle)
}
