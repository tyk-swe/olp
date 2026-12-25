package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/cache"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/param"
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
	ExactHits    int64         `json:"exact_hits"`
	SemanticHits int64         `json:"semantic_hits"`
	Hits         int64         `json:"hits"`
	Misses       int64         `json:"misses"`
	Bypasses     int64         `json:"bypasses"`
	HitRate      float64       `json:"hit_rate"`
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

type statisticsFilters struct {
	Start     *time.Time
	End       *time.Time
	ProjectID *string
	Route     *string
	APIKeyID  *string
	Model     *string
	Operation *string
}

func parseStatisticsFilters(r *http.Request, p authz.Principal, now time.Time) (statisticsFilters, error) {
	query := r.URL.Query()
	var (
		f   statisticsFilters
		err error
	)
	if f.Start, err = param.Time(query, "start"); err != nil {
		return f, err
	}
	if f.End, err = param.Time(query, "end"); err != nil {
		return f, err
	}
	if f.Start == nil && f.End == nil {
		defaultStart := now.UTC().Add(-30 * 24 * time.Hour)
		f.Start = &defaultStart
	}
	if f.Start != nil && f.End != nil && !f.End.After(*f.Start) {
		return f, problem.Fail(http.StatusBadRequest, "invalid_range", "Use a positive start to end range.")
	}
	if f.Route = param.Text(query, "route"); f.Route != nil && !ids.ValidRouteSlug(*f.Route) {
		return f, problem.Invalid("route", "Use a route slug.")
	}
	if f.ProjectID, err = param.UUID(query, "project_id"); err != nil {
		return f, err
	}
	if f.ProjectID != nil {
		if err = p.Project(f.ProjectID, authz.View); err != nil {
			return f, err
		}
	}
	if f.APIKeyID, err = param.UUID(query, "api_key_id"); err != nil {
		return f, err
	}
	f.Model = param.Text(query, "model")
	if f.Operation = param.Text(query, "operation"); f.Operation != nil && !usage.ValidOperation(*f.Operation) {
		return f, problem.Fail(http.StatusBadRequest, "invalid_operation", "The operation filter is invalid.")
	}
	return f, nil
}

type sqlBuilder struct {
	text strings.Builder
	args []any
}

func (b *sqlBuilder) push(fragment string) { b.text.WriteString(fragment) }

func (b *sqlBuilder) bind(value any) string {
	b.args = append(b.args, value)
	return "$" + strconv.Itoa(len(b.args))
}

func (b *sqlBuilder) appendCommonFilters(f statisticsFilters, p authz.Principal) {
	b.push(" AND (" + b.bind(p.AllProjects) + " OR k.project_id=ANY(" + b.bind(p.ProjectIDs()) + "::uuid[]))")
	if f.Start != nil {
		b.push(" AND r.started_at>=" + b.bind(*f.Start))
	}
	if f.End != nil {
		b.push(" AND r.started_at<" + b.bind(*f.End))
	}
	if f.ProjectID != nil {
		b.push(" AND k.project_id=" + b.bind(*f.ProjectID) + "::uuid")
	}
	if f.Route != nil {
		b.push(" AND r.route_slug=" + b.bind(*f.Route))
	}
	if f.APIKeyID != nil {
		b.push(" AND r.api_key_id=" + b.bind(*f.APIKeyID) + "::uuid")
	}
	if f.Operation != nil {
		b.push(" AND r.operation=" + b.bind(*f.Operation))
	}
}

func buildStatisticsQueries(f statisticsFilters, p authz.Principal) (countsSQL string, countsArgs []any, costsSQL string, costsArgs []any) {
	var counts sqlBuilder
	counts.push(`SELECT count(*) FILTER (WHERE r.cache_result IS NOT NULL),` +
		`count(*) FILTER (WHERE r.cache_result='hit'),` +
		`count(*) FILTER (WHERE r.cache_result='semantic-hit'),` +
		`count(*) FILTER (WHERE r.cache_result IN ('hit','semantic-hit')),` +
		`count(*) FILTER (WHERE r.cache_result='miss'),` +
		`count(*) FILTER (WHERE r.cache_result='bypass')` +
		` FROM olp.requests r JOIN olp.api_keys k ON k.id=r.api_key_id WHERE true`)
	counts.appendCommonFilters(f, p)
	if f.Model != nil {
		counts.push(` AND EXISTS (SELECT 1 FROM olp.attempts a WHERE a.request_id=r.id AND a.request_started_at=r.started_at AND a.upstream_model=` + counts.bind(*f.Model) + `)`)
	}

	var costs sqlBuilder
	costs.push(`SELECT COALESCE(btrim(f.currency),''),sum(f.cache_avoided_cost)::text` +
		` FROM olp.attempt_usage_facts f` +
		` JOIN olp.requests r ON r.id=f.request_id AND r.started_at=f.request_started_at` +
		` JOIN olp.api_keys k ON k.id=r.api_key_id` +
		` WHERE f.response_cache`)
	costs.appendCommonFilters(f, p)
	if f.Model != nil {
		costs.push(` AND f.upstream_model=` + costs.bind(*f.Model))
	}
	costs.push(` GROUP BY btrim(f.currency) ORDER BY btrim(f.currency)`)

	return counts.text.String(), counts.args, costs.text.String(), costs.args
}

func computeHitRate(requests, hits int64) float64 {
	if requests <= 0 {
		return 0
	}
	return float64(hits) / float64(requests)
}

func (a *API) statistics(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	filters, err := parseStatisticsFilters(r, p, time.Now())
	if err != nil {
		return httpkit.Reply{}, err
	}
	countsSQL, countsArgs, costsSQL, costsArgs := buildStatisticsQueries(filters, p)
	var requests, exactHits, semanticHits, hits, misses, bypasses int64
	if err = a.server.Pool.QueryRow(r.Context(), countsSQL, countsArgs...).Scan(&requests, &exactHits, &semanticHits, &hits, &misses, &bypasses); err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := a.server.Pool.Query(r.Context(), costsSQL, costsArgs...)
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
	return httpkit.OK(statisticsReply{
		Configured:   a.store != nil,
		Requests:     requests,
		ExactHits:    exactHits,
		SemanticHits: semanticHits,
		Hits:         hits,
		Misses:       misses,
		Bypasses:     bypasses,
		HitRate:      computeHitRate(requests, hits),
		AvoidedCosts: costs,
	}), nil
}
