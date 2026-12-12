package catalog

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type Server struct {
	Access          *access.Server
	Runtime         *release.Manager
	AuthenticateKey func(*http.Request) (authority.Authority, error)
	Origin          string
}

type Publication struct {
	Enabled      bool   `json:"enabled"`
	PricesPublic bool   `json:"prices_public"`
	ETag         string `json:"etag"`
}

type Exposure struct {
	ExposeUpstreamModels bool   `json:"expose_upstream_models"`
	ETag                 string `json:"etag"`
}

func (s *Server) Register(mux *http.ServeMux) {
	s.Access.Route(mux, "GET /api/v1/catalog", s.list, access.InferenceKeyAuth(func(r *http.Request) (authority.Authority, error) {
		if s.AuthenticateKey == nil || s.Runtime == nil {
			return authority.Authority{}, problem.Fail(503, "authority_unavailable", "Key authority is unavailable.")
		}
		return s.AuthenticateKey(r)
	}))
	s.Access.Public(mux, "GET /api/v1/catalog/public/{project_id}", s.public)
	s.Access.Route(mux, "GET /api/v1/projects/{project_id}/catalog", s.getPublication)
	s.Access.Route(mux, "PUT /api/v1/projects/{project_id}/catalog", s.putPublication)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/catalog", s.getExposure)
	s.Access.Route(mux, "PUT /api/v1/routes/{route_id}/catalog", s.putExposure)
}

func (s *Server) list(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return s.describe(r, func(route routing.Route) bool {
		if p.Kind == "key" {
			return p.KeyAuthority != nil && p.KeyAuthority.Allows("models_read", route.Slug, route.ProjectID, time.Now())
		}
		return p.Project(route.ProjectID, authz.View) == nil
	}, true)
}

func (s *Server) public(r *http.Request) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	publication, err := readPublication(r.Context(), s.Access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if !publication.Enabled {
		return httpkit.Reply{}, problem.Fail(404, "not_found", "The resource was not found.")
	}
	return s.describe(r, func(route routing.Route) bool { return route.ProjectID != nil && *route.ProjectID == id }, publication.PricesPublic)
}

type catalogListReply struct {
	Items         []Model `json:"items"`
	PricesVisible bool    `json:"prices_visible"`
}

func (s *Server) describe(r *http.Request, visible func(routing.Route) bool, prices bool) (httpkit.Reply, error) {
	if s.Runtime == nil {
		return httpkit.Reply{}, problem.Fail(503, "catalog_unavailable", "The catalog is unavailable.")
	}
	release := s.Runtime.Release()
	if release == nil || release.Snapshot() == nil {
		return httpkit.Reply{}, problem.Fail(503, "catalog_unavailable", "The catalog is unavailable.")
	}
	rows, err := s.Access.Pool.Query(r.Context(), "SELECT route_id::text,expose_upstream_models FROM olp.model_catalog_route_settings")
	if err != nil {
		return httpkit.Reply{}, err
	}
	exposure := map[string]bool{}
	for rows.Next() {
		var id string
		var exposed bool
		if err = rows.Scan(&id, &exposed); err != nil {
			rows.Close()
			return httpkit.Reply{}, err
		}
		exposure[id] = exposed
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	models := []Model{}
	inputs, now := s.Runtime.RoutingInputs(), time.Now()
	for _, route := range release.Snapshot().Routes() {
		if visible(route) {
			models = append(models, Describe(release.Snapshot(), route, inputs, s.Origin, prices, exposure[route.ID], now))
		}
	}
	slices.SortFunc(models, func(a, b Model) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	return httpkit.OK(catalogListReply{Items: models, PricesVisible: prices}), nil
}

func readPublication(ctx context.Context, q database.Queryer, id string) (Publication, error) {
	var result Publication
	err := q.QueryRow(ctx, `SELECT COALESCE(c.enabled,false),COALESCE(c.prices_public,false),COALESCE(c.etag,p.etag)::text FROM olp.projects p LEFT JOIN olp.model_catalog_project_settings c ON c.project_id=p.id WHERE p.id=$1`, id).Scan(&result.Enabled, &result.PricesPublic, &result.ETag)
	if errors.Is(err, pgx.ErrNoRows) {
		err = problem.Fail(404, "not_found", "The resource was not found.")
	}
	return result, err
}

func (s *Server) getPublication(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&id, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	publication, err := readPublication(r.Context(), s.Access.Pool, id)
	return httpkit.Detail(publication, publication.ETag), err
}

func (s *Server) putPublication(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		Enabled      *bool `json:"enabled"`
		PricesPublic *bool `json:"prices_public"`
	}
	if err = httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Enabled == nil || input.PricesPublic == nil {
		return httpkit.Reply{}, problem.Invalid("enabled", "Include enabled and prices_public explicitly.")
	}
	return access.Transact(s.Access, r, access.Row("projects", id), func(tx pgx.Tx, p authz.Principal) (Publication, error) {
		if err := p.Project(&id, authz.Change); err != nil {
			return Publication{}, err
		}
		var locked string
		if err := tx.QueryRow(r.Context(), "SELECT id::text FROM olp.projects WHERE id=$1 FOR UPDATE", id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
			return Publication{}, problem.Fail(404, "not_found", "The resource was not found.")
		} else if err != nil {
			return Publication{}, err
		}
		return readPublication(r.Context(), tx, id)
	}, func(tx pgx.Tx, _ authz.Principal, current Publication) (httpkit.Reply, access.Event, error) {
		if err = httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result, err := SetProjectPublication(r.Context(), tx, id, *input.Enabled, *input.PricesPublic)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(result, result.ETag), access.Event{Action: "catalog.publish", Resource: "project", ID: id}, nil
	})
}

func readExposure(ctx context.Context, q database.Queryer, id string) (Exposure, *string, error) {
	var result Exposure
	var project *string
	err := q.QueryRow(ctx, `SELECT COALESCE(c.expose_upstream_models,false),COALESCE(c.etag,r.etag)::text,r.project_id::text FROM olp.routes r LEFT JOIN olp.model_catalog_route_settings c ON c.route_id=r.id WHERE r.id=$1 AND r.state='active'`, id).Scan(&result.ExposeUpstreamModels, &result.ETag, &project)
	if errors.Is(err, pgx.ErrNoRows) {
		err = problem.Fail(404, "not_found", "The resource was not found.")
	}
	return result, project, err
}

func (s *Server) getExposure(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	result, project, err := readExposure(r.Context(), s.Access.Pool, id)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(project, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(result, result.ETag), nil
}

func (s *Server) putExposure(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		ExposeUpstreamModels *bool `json:"expose_upstream_models"`
	}
	if err = httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.ExposeUpstreamModels == nil {
		return httpkit.Reply{}, problem.Invalid("expose_upstream_models", "Include expose_upstream_models explicitly.")
	}
	return access.Transact(s.Access, r, access.ProjectRow("routes", id), func(tx pgx.Tx, p authz.Principal) (Exposure, error) {
		var locked string
		if err := tx.QueryRow(r.Context(), "SELECT id::text FROM olp.routes WHERE id=$1 AND state='active' FOR UPDATE", id).Scan(&locked); errors.Is(err, pgx.ErrNoRows) {
			return Exposure{}, problem.Fail(404, "not_found", "The resource was not found.")
		} else if err != nil {
			return Exposure{}, err
		}
		current, project, err := readExposure(r.Context(), tx, id)
		if err != nil {
			return Exposure{}, err
		}
		return current, p.Project(project, authz.Change)
	}, func(tx pgx.Tx, _ authz.Principal, current Exposure) (httpkit.Reply, access.Event, error) {
		if err = httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result, err := setRoutePublication(r.Context(), tx, id, *input.ExposeUpstreamModels)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(result, result.ETag), access.Event{Action: "catalog.exposure", Resource: "route", ID: id}, nil
	})
}
