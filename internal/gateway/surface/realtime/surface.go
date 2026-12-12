package realtime

import (
	"log/slog"
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/routing"
)

type Dependencies struct {
	Entry          *kernel.Admission
	Plan           *kernel.Planner
	Settle         *kernel.Settlement
	Retained       *kernel.Retained
	Sessions       *kernel.Sessions
	Egress         *egress.Policy
	Log            *slog.Logger
	Limits         func(authority.Authority, *kernel.Pin, *routing.Route) *fault.Error
	PinEligibility func(*kernel.Pin) routing.Eligibility
}

type surface struct {
	kernel Dependencies
	calls  *callRegistry
}

func Register(k Dependencies, mux *http.ServeMux, store *resources.Store) {
	s := surface{kernel: k, calls: &callRegistry{sessions: map[string]*webrtcSession{}}}
	if store != nil {
		mux.HandleFunc("GET /v1/realtime", s.realtime)
	}
	mux.HandleFunc("POST /v1/realtime/calls", s.realtimeCallsCreate)
}
