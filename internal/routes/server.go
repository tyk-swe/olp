// Package routes serves route drafts, published routes, and revision history on the management surface.
package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	"github.com/tyk-swe/olp/internal/routing"
)

// Server serves the route management surface.
type Server struct {
	Access *access.Server
	// Catalog is the reference catalog this release ships, whose documented
	// retirements targets carry.
	Catalog *catalog.Signed
}

func (s *Server) Register(mux *http.ServeMux) {
	s.Access.Route(mux, "GET /api/v1/route-drafts", s.drafts)
	s.Access.Route(mux, "POST /api/v1/route-drafts", s.createDraft)
	s.Access.Route(mux, "GET /api/v1/route-drafts/{draft_id}", s.draft)
	s.Access.Route(mux, "PUT /api/v1/route-drafts/{draft_id}", s.replaceDraft)
	s.Access.Route(mux, "DELETE /api/v1/route-drafts/{draft_id}", s.deleteDraft)
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/activate", s.activateDraft)
	s.Access.Route(mux, "GET /api/v1/routes", s.routes)
	s.Access.Route(mux, "POST /api/v1/routes", s.createRoute)
	s.Access.Route(mux, "POST /api/v1/routes/batch", s.createRoutesBatch)
	s.Access.Route(mux, "PUT /api/v1/routes/{route_id}", s.updateRoute)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}", s.route)
	s.Access.Route(mux, "POST /api/v1/routes/{route_id}/retire", s.retireRoute)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions", s.revisions)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions/diff", s.revisionDiff)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions/{revision_id}", s.revision)
	s.Access.Route(mux, "POST /api/v1/routes/{route_id}/revisions/{revision_id}/restore-as-draft", s.restoreRevision)
	s.Access.Route(mux, "GET /api/v1/routing-policies/{scope}/{id}", s.policy)
	s.Access.Route(mux, "PUT /api/v1/routing-policies/{scope}/{id}", s.putPolicy)
	s.Access.Route(mux, "DELETE /api/v1/routing-policies/{scope}/{id}", s.deletePolicy)
}

const (
	maxTargets      = 64
	maxTimeoutMS    = 3600000
	maxAttempts     = 32767
	maxPriority     = 32767
	maxTargetWeight = 1000000
)

type draft struct {
	DraftContent
	ID              string
	ETag            string
	ProjectID       *string
	rawBehavior     []byte
	behaviorErr     error
	State           string
	BasedOnRevision *string
	CreatedBy       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	CreatedByEmail  *string
	ProjectName     *string
	RouteID         *string
}

const draftColumns = "d.id::text,d.slug,d.state,d.operations,d.overall_timeout_ms,d.max_attempts,d.targets,d.based_on_revision_id::text,d.etag::text,d.created_by::text,d.created_at,d.updated_at,u.email,d.project_id::text,pr.name,d.fidelity,d.behavior,r.id::text,d.catalog_expose_upstream_models"
const draftFrom = " FROM olp.route_drafts d JOIN olp.users u ON u.id=d.created_by LEFT JOIN olp.projects pr ON pr.id=d.project_id LEFT JOIN olp.routes r ON r.slug=d.slug AND r.project_id IS NOT DISTINCT FROM d.project_id"

func scanDraft(row pgx.Row) (*draft, error) {
	var d draft
	if err := row.Scan(&d.ID, &d.Slug, &d.State, &d.Operations, &d.OverallTimeoutMS, &d.MaxAttempts, &d.Targets, &d.BasedOnRevision, &d.ETag, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt, &d.CreatedByEmail, &d.ProjectID, &d.ProjectName, &d.Fidelity, &d.rawBehavior, &d.RouteID, &d.ExposeUpstreamModels); err != nil {
		return nil, err
	}
	d.Behavior, d.behaviorErr = routing.DecodeBehavior(d.rawBehavior)
	d.CreatedAt, d.UpdatedAt = d.CreatedAt.UTC(), d.UpdatedAt.UTC()
	return &d, nil
}

func loadDraft(ctx context.Context, q database.Queryer, id string, lock bool) (*draft, error) {
	query := "SELECT " + draftColumns + draftFrom + " WHERE d.id=$1"
	if lock {
		query += " FOR UPDATE OF d"
	}
	return scanDraft(q.QueryRow(ctx, query, id))
}

// resolved is the live state of one provider model referenced by a target.
type resolved struct {
	ProviderID    string
	ProviderName  string
	ProviderModel string
	ProviderState string
	Published     bool
	Operations    map[string]bool
	// Lifecycle is the target model's documented deprecation and retirement.
	Lifecycle *catalog.LifecycleView
}

func (r *resolved) available() bool {
	return r != nil && r.ProviderState == "active" && r.Published && len(r.Operations) > 0
}

func targetKey(t routing.PublishedTarget) string {
	return targetDedupKey(t.ProviderModelID, t.ProviderID, t.ProviderModel)
}

// resolveTargets looks up every provider model referenced by the targets against the
// providers' activated revisions, which is what the gateway will serve, and
// the reference catalog's documented lifecycle of each.
func resolveTargets(ctx context.Context, q database.Queryer, targets []routing.PublishedTarget, reference *catalog.Signed) (map[string]*resolved, error) {
	if len(targets) == 0 {
		return map[string]*resolved{}, nil
	}
	ids := make([]string, 0, len(targets))
	seen := make(map[string]struct{}, len(targets))
	var wildcardTargets []routing.PublishedTarget
	for _, t := range targets {
		if t.ProviderModelID == "" {
			wildcardTargets = append(wildcardTargets, t)
			continue
		}
		if _, ok := seen[t.ProviderModelID]; ok {
			continue
		}
		seen[t.ProviderModelID] = struct{}{}
		ids = append(ids, t.ProviderModelID)
	}
	out := make(map[string]*resolved, len(ids)+len(wildcardTargets))
	if len(ids) > 0 {
		rows, err := q.Query(ctx, `WITH target_models AS (
			SELECT m.id,p.id AS provider_id,p.name,m.upstream_model,p.state,p.active_revision_id,
				p.configuration AS provider_configuration,p.kind AS provider_kind
			FROM olp.provider_models m JOIN olp.providers p ON p.id=m.provider_id
			WHERE m.id=ANY($1::uuid[])
		),
		active_revisions AS (
			SELECT r.id,r.configuration,r.models
			FROM olp.provider_revisions r
			WHERE r.id IN (SELECT DISTINCT active_revision_id FROM target_models WHERE active_revision_id IS NOT NULL)
		),
		published_models AS (
			SELECT ar.id AS revision_id,
				elem->>'id' AS model_id,
				coalesce(array_agg(DISTINCT coalesce(cap->>'operation','')) FILTER (WHERE cap IS NOT NULL),ARRAY[]::text[]) AS operations
			FROM active_revisions ar
			CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(ar.models)='array' THEN ar.models ELSE '[]'::jsonb END) AS elem
			LEFT JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(elem->'capabilities')='array' THEN elem->'capabilities' ELSE '[]'::jsonb END) AS cap ON true
			WHERE elem->>'id' IN (SELECT id::text FROM target_models)
			GROUP BY ar.id,elem->>'id'
		)
		SELECT tm.id::text,tm.provider_id::text,tm.name,tm.upstream_model,tm.state,
			pm.model_id IS NOT NULL,coalesce(pm.operations,ARRAY[]::text[]),
			coalesce(coalesce(ar.configuration,tm.provider_configuration)->'options'->>'vendor_id',''),
			coalesce(ar.configuration->>'kind',tm.provider_kind),
			coalesce(coalesce(ar.configuration,tm.provider_configuration)->'options'->'models'->tm.upstream_model->>'canonical_model','')
		FROM target_models tm
		LEFT JOIN active_revisions ar ON ar.id=tm.active_revision_id
		LEFT JOIN published_models pm ON pm.revision_id=tm.active_revision_id AND pm.model_id=tm.id::text`, ids)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var operations []string
			var vendorID, kind, canonical string
			r := &resolved{Operations: map[string]bool{}}
			if err = rows.Scan(&id, &r.ProviderID, &r.ProviderName, &r.ProviderModel, &r.ProviderState, &r.Published, &operations, &vendorID, &kind, &canonical); err != nil {
				return nil, err
			}
			if vendorID == "" {
				vendorID = vendors.DefaultFor(kind)
			}
			r.Lifecycle = reference.Lifecycle(vendorID, r.ProviderModel, canonical)
			for _, op := range operations {
				r.Operations[op] = true
			}
			out[id] = r
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
	}
	if len(wildcardTargets) > 0 {
		if err := resolveWildcardTargets(ctx, q, wildcardTargets, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func resolveWildcardTargets(ctx context.Context, q database.Queryer, targets []routing.PublishedTarget, out map[string]*resolved) error {
	providerIDs := make([]string, 0, len(targets))
	seen := make(map[string]struct{}, len(targets))
	for _, t := range targets {
		if _, ok := seen[t.ProviderID]; ok {
			continue
		}
		seen[t.ProviderID] = struct{}{}
		providerIDs = append(providerIDs, t.ProviderID)
	}
	rows, err := q.Query(ctx, `WITH target_providers AS (
		SELECT p.id,p.name,p.state,p.active_revision_id
		FROM olp.providers p
		WHERE p.id=ANY($1::uuid[])
	),
	active_revisions AS (
		SELECT r.id,r.models
		FROM olp.provider_revisions r
		WHERE r.id IN (SELECT DISTINCT active_revision_id FROM target_providers WHERE active_revision_id IS NOT NULL)
	),
	published_ops AS (
		SELECT ar.id AS revision_id,
			coalesce(array_agg(DISTINCT coalesce(cap->>'operation','')) FILTER (WHERE cap IS NOT NULL),ARRAY[]::text[]) AS operations
		FROM active_revisions ar
		CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(ar.models)='array' THEN ar.models ELSE '[]'::jsonb END) AS elem
		LEFT JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(elem->'capabilities')='array' THEN elem->'capabilities' ELSE '[]'::jsonb END) AS cap ON true
		GROUP BY ar.id
	)
	SELECT tp.id::text,tp.name,tp.state,ar.id IS NOT NULL,coalesce(po.operations,ARRAY[]::text[])
	FROM target_providers tp
	LEFT JOIN active_revisions ar ON ar.id=tp.active_revision_id
	LEFT JOIN published_ops po ON po.revision_id=tp.active_revision_id`, providerIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	byProvider := make(map[string]*resolved, len(providerIDs))
	for rows.Next() {
		var operations []string
		r := &resolved{Operations: map[string]bool{}}
		if err = rows.Scan(&r.ProviderID, &r.ProviderName, &r.ProviderState, &r.Published, &operations); err != nil {
			return err
		}
		for _, op := range operations {
			r.Operations[op] = true
		}
		byProvider[r.ProviderID] = r
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, t := range targets {
		base, ok := byProvider[t.ProviderID]
		if !ok {
			continue
		}
		copied := *base
		copied.ProviderModel = t.ProviderModel
		out[targetKey(t)] = &copied
	}
	return nil
}

type targetView struct {
	ID              string                 `json:"id"`
	ProviderModelID string                 `json:"provider_model_id"`
	ProviderID      string                 `json:"provider_id"`
	ProviderName    string                 `json:"provider_name"`
	ProviderModel   string                 `json:"provider_model"`
	Available       bool                   `json:"available"`
	Priority        int                    `json:"priority"`
	Weight          int64                  `json:"weight"`
	TimeoutMS       int64                  `json:"timeout_ms"`
	Position        int                    `json:"position"`
	Lifecycle       *catalog.LifecycleView `json:"lifecycle"`
	Tags            []string               `json:"tags"`
	Shadow          *routing.Shadow        `json:"shadow"`
}

type behaviorView struct {
	Fallbacks                []routing.Fallback         `json:"fallbacks"`
	Selectors                []routing.Selector         `json:"selectors"`
	Retry                    routing.Retry              `json:"retry"`
	Affinity                 *routing.Affinity          `json:"affinity"`
	Budget                   *routing.CostLimits        `json:"budget"`
	MaxBodyBytes             *int64                     `json:"max_body_bytes"`
	CallerCostExempt         bool                       `json:"caller_cost_exempt"`
	ProviderFetchedDocuments bool                       `json:"provider_fetched_documents"`
	Cache                    *cache.Policy              `json:"cache"`
	PromptCache              *cache.PromptPolicy        `json:"prompt_cache"`
	Passthrough              *routing.PassthroughConfig `json:"passthrough"`
	ToolExecution            string                     `json:"tool_execution"`
	Toolsets                 []string                   `json:"toolsets"`
	ResponsesMCPItems        bool                       `json:"responses_mcp_items"`
	RunLimits                *limits.WorkflowBounds     `json:"run_limits"`
	UncatalogedModels        string                     `json:"uncataloged_models,omitempty"`
	Certification            string                     `json:"certification"`
}

type draftCreatedView struct {
	ID        string          `json:"id"`
	Slug      string          `json:"slug"`
	State     string          `json:"state"`
	ETag      string          `json:"etag"`
	ProjectID *string         `json:"project_id"`
	Fidelity  json.RawMessage `json:"fidelity"`
}

type draftDetailView struct {
	ID               string          `json:"id"`
	Slug             string          `json:"slug"`
	State            string          `json:"state"`
	OverallTimeoutMS int             `json:"overall_timeout_ms"`
	MaxAttempts      int             `json:"max_attempts"`
	ETag             string          `json:"etag"`
	Operations       []string        `json:"operations"`
	Targets          []targetView    `json:"targets"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	BasedOnRevision  *string         `json:"based_on_revision_id"`
	CreatedByEmail   *string         `json:"created_by_email"`
	ProjectID        *string         `json:"project_id"`
	ProjectName      *string         `json:"project_name"`
	RouteID          *string         `json:"route_id"`
	Fidelity         json.RawMessage `json:"fidelity"`
	behaviorView
}

func targetJSON(t routing.PublishedTarget, live *resolved) targetView {
	name, model, providerID := t.ProviderName, t.ProviderModel, t.ProviderID
	if live != nil {
		name, model, providerID = live.ProviderName, live.ProviderModel, live.ProviderID
	}
	var lifecycle *catalog.LifecycleView
	if live != nil {
		lifecycle = live.Lifecycle
	}
	return targetView{
		ID: t.ID, ProviderModelID: t.ProviderModelID, ProviderID: providerID, ProviderName: name,
		ProviderModel: model, Available: live.available(), Priority: t.Priority, Weight: t.Weight,
		TimeoutMS: t.TimeoutMS, Position: t.Position, Lifecycle: lifecycle, Tags: ptr.NonNil(t.Tags), Shadow: t.Shadow,
	}
}

func decodeBehaviorView(raw []byte) behaviorView {
	behavior, _ := routing.DecodeBehavior(raw)
	return viewBehavior(behavior)
}

func viewBehavior(behavior routing.Behavior) behaviorView {
	retry := behavior.Retry
	if retry == nil {
		retry = routing.Retry{}
	}
	certification := "certified"
	if behavior.Passthrough != nil {
		certification = "uncertified"
	}
	return behaviorView{
		Fallbacks: ptr.NonNil(behavior.Fallbacks), Selectors: ptr.NonNil(behavior.Selectors), Retry: retry,
		Affinity: behavior.Affinity, Budget: behavior.Budget, MaxBodyBytes: behavior.MaxBodyBytes,
		CallerCostExempt: behavior.CallerCostExempt, ProviderFetchedDocuments: behavior.ProviderFetchedDocuments,
		Cache: behavior.Cache, PromptCache: behavior.PromptCache, Passthrough: behavior.Passthrough,
		ToolExecution: behavior.ToolExecution, Toolsets: ptr.NonNil(behavior.Toolsets),
		ResponsesMCPItems: behavior.ResponsesMCPItems, RunLimits: behavior.RunLimits,
		UncatalogedModels: behavior.UncatalogedModels, Certification: certification,
	}
}

func targetsJSON(targets []routing.PublishedTarget, live map[string]*resolved) []targetView {
	out := make([]targetView, 0, len(targets))
	for _, t := range targets {
		out = append(out, targetJSON(t, live[targetKey(t)]))
	}
	return out
}

func (d *draft) detail(live map[string]*resolved) draftDetailView {
	return draftDetailView{
		ID: d.ID, Slug: d.Slug, State: d.State, OverallTimeoutMS: d.OverallTimeoutMS, MaxAttempts: d.MaxAttempts,
		ETag: d.ETag, Operations: d.Operations, Targets: targetsJSON(d.Targets, live),
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, BasedOnRevision: d.BasedOnRevision,
		CreatedByEmail: d.CreatedByEmail, ProjectID: d.ProjectID, ProjectName: d.ProjectName,
		RouteID: d.RouteID, Fidelity: d.Fidelity,
		behaviorView: viewBehavior(d.Behavior),
	}
}

func (s *Server) draftDetail(ctx context.Context, q database.Queryer, d *draft) (httpkit.Reply, error) {
	live, err := resolveTargets(ctx, q, d.Targets, s.Catalog)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(d.detail(live), d.ETag), nil
}

func (s *Server) drafts(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.Access.Pool.Query(r.Context(), "SELECT "+draftColumns+draftFrom+" WHERE d.id<$1 AND ($2 OR d.project_id=ANY($3::uuid[])) ORDER BY d.id DESC LIMIT $4", page.Before, p.AllProjects, p.ProjectIDs(), page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	var drafts []*draft
	var all []routing.PublishedTarget
	for rows.Next() {
		d, err := scanDraft(rows)
		if err != nil {
			return httpkit.Reply{}, err
		}
		drafts = append(drafts, d)
		all = append(all, d.Targets...)
	}
	if err = rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	rows.Close()
	live, err := resolveTargets(r.Context(), s.Access.Pool, all, s.Catalog)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]draftDetailView, 0, len(drafts))
	for _, d := range drafts {
		items = append(items, d.detail(live))
	}
	return httpkit.ListReplyBy(items, page, func(item draftDetailView) string { return item.ID }), nil
}

func (s *Server) draft(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	d, err := loadDraft(r.Context(), s.Access.Pool, id, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(d.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return s.draftDetail(r.Context(), s.Access.Pool, d)
}

func (s *Server) createDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	var input DraftInput
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a, r, access.Create("routes", nil, input.Slug).InProject(input.ProjectID), input, func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		// The stored reply carries what was created, so the caller must reach
		// its project before a replay is served.
		return struct{}{}, a.RequireProject(r.Context(), tx, p, input.ProjectID)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		content, err := PrepareDraft(r.Context(), tx, input, input.ProjectID, nil, nil)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		id, etag := ids.New(), ids.New()
		if err = StageDraft(r.Context(), tx, NewDraft{ID: id, CreatedBy: p.UserID(), ProjectID: input.ProjectID}, etag, content); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: 201, Location: "/api/v1/route-drafts/" + id, ETag: etag, Body: draftCreatedView{ID: id, Slug: input.Slug, State: "draft", ETag: etag, ProjectID: input.ProjectID, Fidelity: content.Fidelity}}
		return result, access.Event{
			Action:   "route_draft.create",
			Resource: "route_draft",
			ID:       id,
			After: map[string]any{
				"slug":       input.Slug,
				"project_id": input.ProjectID,
				"state":      "draft",
				"fidelity":   content.Fidelity,
			},
		}, nil
	})
}

func loadDraftForChange(ctx context.Context, id string) access.Load[*draft] {
	return func(tx pgx.Tx, p authz.Principal) (*draft, error) {
		current, err := loadDraft(ctx, tx, id, true)
		if err != nil {
			return nil, err
		}
		if err := p.Project(current.ProjectID, authz.Change); err != nil {
			return nil, err
		}
		return current, nil
	}
}

func (s *Server) transactMatchedDraft(r *http.Request, id string, plan access.WritePlan, apply access.Apply[*draft]) (httpkit.Reply, error) {
	return access.Transact(s.Access, r, plan, loadDraftForChange(r.Context(), id), func(tx pgx.Tx, p authz.Principal, current *draft) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return apply(tx, p, current)
	})
}

func (s *Server) replaceDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input DraftInput
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	plan := access.ProjectRow("route_drafts", id).And(access.Create("routes", nil, input.Slug))
	return s.transactMatchedDraft(r, id, plan, func(tx pgx.Tx, _ authz.Principal, current *draft) (httpkit.Reply, access.Event, error) {
		updated, err := replaceLockedDraft(r.Context(), tx, current, input)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result, err := s.draftDetail(r.Context(), tx, updated)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return result, access.Event{
			Action:   "route_draft.update",
			Resource: "route_draft",
			ID:       id,
			Before: map[string]any{
				"slug":     current.Slug,
				"fidelity": current.Fidelity,
				"targets":  current.Targets,
			},
			After: map[string]any{
				"slug":     updated.Slug,
				"fidelity": updated.Fidelity,
				"targets":  updated.Targets,
			},
		}, nil
	})
}

func replaceLockedDraft(ctx context.Context, tx pgx.Tx, current *draft, input DraftInput) (*draft, error) {
	if input.ProjectID != nil && !SameProject(input.ProjectID, current.ProjectID) {
		return nil, problem.Invalid("project_id", "The draft's project is set at creation and cannot change.")
	}
	if input.Fidelity == nil {
		input.Fidelity = current.Fidelity
	}
	content, err := PrepareDraft(ctx, tx, input, current.ProjectID, current.Targets, nil)
	if err != nil {
		return nil, err
	}
	if err := StageDraft(ctx, tx, ExistingDraft{ID: current.ID}, ids.New(), content); err != nil {
		return nil, err
	}
	return loadDraft(ctx, tx, current.ID, false)
}

func (s *Server) deleteDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.transactMatchedDraft(r, id, access.ProjectRow("route_drafts", id), func(tx pgx.Tx, _ authz.Principal, current *draft) (httpkit.Reply, access.Event, error) {
		if _, err := tx.Exec(r.Context(), "DELETE FROM olp.route_drafts WHERE id=$1", id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: 204}, access.Event{
			Action:   "route_draft.delete",
			Resource: "route_draft",
			ID:       id,
			Before: map[string]any{
				"id":         id,
				"slug":       current.Slug,
				"project_id": current.ProjectID,
			},
		}, nil
	})
}
