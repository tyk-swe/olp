package main

import (
	"net/http"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/surface/playground"
	jobsmanage "github.com/tyk-swe/olp/internal/media/jobs/manage"
	resourcesmanage "github.com/tyk-swe/olp/internal/resources/manage"
	"github.com/tyk-swe/olp/internal/retrieval"
	"github.com/tyk-swe/olp/internal/routing"
)

func playgroundCaller(principal authz.Principal) playground.Caller {
	return playground.Caller{
		UserID: principal.ID,
		Admit: func(route *routing.Route) *fault.Error {
			if principal.Project(route.ProjectID, authz.View) != nil {
				return fault.ModelNotFound(route.Slug)
			}
			return nil
		},
	}
}

func (m Management) registerInference(mux *http.ServeMux) {
	retrieval.NewAPI(m.Access).Register(mux)
	runner := playground.New(m.serving.gateway)
	playgroundLimits := []access.RouteOption{access.MaxBody(playground.BodyLimit), access.Deadline(playground.Timeout)}
	m.Access.Route(mux, "POST /api/v1/playground", func(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
		result, err := runner.Handle(r, playgroundCaller(principal))
		if err != nil {
			return httpkit.Reply{}, err
		}
		return httpkit.Reply{
			Status:              http.StatusOK,
			Body:                result.Body,
			DisableHTMLEscaping: result.DisableHTMLEscaping,
		}, nil
	}, playgroundLimits...)
	m.Access.Stream(mux, "POST /api/v1/playground/stream", func(w http.ResponseWriter, r *http.Request, principal authz.Principal) error {
		return runner.Stream(w, r, playgroundCaller(principal))
	}, playgroundLimits...)
	(&jobsmanage.API{Access: m.Access, Jobs: m.media.service, Spool: m.media.spool, Log: m.log}).Register(mux)
	resourcesmanage.New(m.Access).Register(mux)
}
