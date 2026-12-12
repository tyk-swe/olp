package admin

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
)

type API struct {
	server *access.Server
	store  *cache.Store
}

func NewAPI(server *access.Server, store *cache.Store) *API {
	return &API{server: server, store: store}
}

func (a *API) Register(mux *http.ServeMux) {
	a.server.Route(mux, "POST /api/v1/cache/purge", a.purge)
	a.server.Route(mux, "GET /api/v1/cache/statistics", a.statistics)
}

type purgeTarget struct {
	kind string
	id   string
}

func (target purgeTarget) plan() access.WritePlan {
	if target.kind == "route" {
		return access.ProjectRow("routes", target.id)
	}
	return access.Row("projects", target.id).InProject(&target.id)
}

type purgeReply struct {
	Purged bool `json:"purged"`
}

type avoidedCost struct {
	Currency string `json:"currency"`
	Amount   string `json:"amount"`
}

type statisticsReply struct {
	Configured   bool          `json:"configured"`
	Requests     int64         `json:"requests"`
	Hits         int64         `json:"hits"`
	Misses       int64         `json:"misses"`
	Bypasses     int64         `json:"bypasses"`
	AvoidedCosts []avoidedCost `json:"avoided_costs"`
}

func (a *API) purge(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var in struct {
		RouteID   *string `json:"route_id"`
		ProjectID *string `json:"project_id"`
	}
	if err := httpkit.Decode(r, &in); err != nil {
		return httpkit.Reply{}, err
	}
	if (in.RouteID == nil) == (in.ProjectID == nil) {
		return httpkit.Reply{}, problem.Invalid("scope", "Supply exactly one route_id or project_id.")
	}
	if a.store == nil {
		return httpkit.Reply{}, problem.Fail(503, "cache_unavailable", "The response cache is unavailable.")
	}
	kind, rawID := "project", in.ProjectID
	if in.RouteID != nil {
		kind, rawID = "route", in.RouteID
	}
	parsed, err := uuid.Parse(*rawID)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid(kind+"_id", "Use a "+kind+" UUID.")
	}
	target := purgeTarget{kind: kind, id: parsed.String()}
	plan := target.plan()
	authorize := func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		project := &target.id
		if target.kind == "route" {
			if err := tx.QueryRow(r.Context(), "SELECT project_id::text FROM olp.routes WHERE id=$1", target.id).Scan(&project); err != nil {
				return struct{}{}, err
			}
		} else if err := a.server.RequireProject(r.Context(), tx, p, project); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, p.Project(project, authz.Change)
	}
	if _, err := access.Prepare(a.server, r, plan, authorize); err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.store.Purge(r.Context(), target.kind, target.id); err != nil {
		return httpkit.Reply{}, problem.Fail(503, "cache_unavailable", "The response cache is unavailable.")
	}
	return access.Transact(a.server, r, plan, authorize, func(_ pgx.Tx, _ authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		return httpkit.OK(purgeReply{Purged: true}), access.Event{Action: "cache.purge", Resource: target.kind, ID: target.id}, nil
	})
}

func (a *API) statistics(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	route := r.URL.Query().Get("route")
	if route != "" && !ids.ValidRouteSlug(route) {
		return httpkit.Reply{}, problem.Invalid("route", "Use a route slug.")
	}
	var requests, hits, misses, bypasses int64
	const bounds = ` FROM olp.requests r JOIN olp.api_keys k ON k.id=r.api_key_id WHERE r.started_at>=now()-interval '30 days' AND ($1 OR k.project_id=ANY($2::uuid[])) AND ($3='' OR r.route_slug=$3)`
	err := a.server.Pool.QueryRow(r.Context(), `SELECT count(*) FILTER (WHERE r.cache_result IS NOT NULL),count(*) FILTER (WHERE r.cache_result IN ('hit','semantic-hit')),count(*) FILTER (WHERE r.cache_result='miss'),count(*) FILTER (WHERE r.cache_result='bypass')`+bounds, p.AllProjects, p.ProjectIDs(), route).Scan(&requests, &hits, &misses, &bypasses)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := a.server.Pool.Query(r.Context(), `SELECT COALESCE(f.currency,''),sum(f.cache_avoided_cost)::text FROM olp.attempt_usage_facts f JOIN olp.requests r ON r.id=f.request_id AND r.started_at=f.request_started_at JOIN olp.api_keys k ON k.id=r.api_key_id WHERE f.response_cache AND r.started_at>=now()-interval '30 days' AND ($1 OR k.project_id=ANY($2::uuid[])) AND ($3='' OR r.route_slug=$3) GROUP BY f.currency ORDER BY f.currency`, p.AllProjects, p.ProjectIDs(), route)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	costs := []avoidedCost{}
	for rows.Next() {
		var cost avoidedCost
		if err = rows.Scan(&cost.Currency, &cost.Amount); err != nil {
			return httpkit.Reply{}, err
		}
		costs = append(costs, cost)
	}
	if err = rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(statisticsReply{Configured: a.store != nil, Requests: requests, Hits: hits, Misses: misses, Bypasses: bypasses, AvoidedCosts: costs}), nil
}
