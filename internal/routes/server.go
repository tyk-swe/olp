// Package routes serves route drafts, published routes, and revision history on the management surface.
package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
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
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/validate", s.validateDraft)
	s.Access.Route(mux, "POST /api/v1/route-drafts/{draft_id}/activate", s.activateDraft)
	s.Access.Route(mux, "GET /api/v1/routes", s.routes)
	s.Access.Route(mux, "POST /api/v1/routes", s.createRoute)
	s.Access.Route(mux, "PUT /api/v1/routes/{route_id}", s.updateRoute)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}", s.route)
	s.Access.Route(mux, "POST /api/v1/routes/{route_id}/retire", s.retireRoute)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions", s.revisions)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions/diff", s.revisionDiff)
	s.Access.Route(mux, "GET /api/v1/routes/{route_id}/revisions/{revision_id}", s.revision)
	s.Access.Route(mux, "POST /api/v1/routes/{route_id}/revisions/{revision_id}/restore-as-draft", s.restoreRevision)
	s.Access.Route(mux, "GET /api/v1/route-templates", s.templates)
	s.Access.Route(mux, "POST /api/v1/route-templates", s.createTemplate)
	s.Access.Route(mux, "GET /api/v1/route-templates/{template_id}", s.template)
	s.Access.Route(mux, "PUT /api/v1/route-templates/{template_id}", s.replaceTemplate)
	s.Access.Route(mux, "DELETE /api/v1/route-templates/{template_id}", s.deleteTemplate)
	s.Access.Route(mux, "POST /api/v1/route-templates/{template_id}/apply", s.applyTemplate)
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
	DraftPlan
	State           string
	BasedOnRevision *string
	CreatedBy       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	CreatedByEmail  *string
	ProjectName     *string
	RouteID         *string
}

const draftColumns = "d.id::text,d.slug,d.state,d.operations,d.overall_timeout_ms,d.max_attempts,d.targets,d.based_on_revision_id::text,d.etag::text,d.created_by::text,d.created_at,d.updated_at,u.email,d.project_id::text,pr.name,d.fidelity,d.behavior,r.id::text"
const draftFrom = " FROM olp.route_drafts d JOIN olp.users u ON u.id=d.created_by LEFT JOIN olp.projects pr ON pr.id=d.project_id LEFT JOIN olp.routes r ON r.slug=d.slug AND r.project_id IS NOT DISTINCT FROM d.project_id"

func scanDraft(row pgx.Row) (*draft, error) {
	var d draft
	var operations, targets []byte
	if err := row.Scan(&d.ID, &d.Slug, &d.State, &operations, &d.overallTimeoutMS, &d.maxAttempts, &targets, &d.BasedOnRevision, &d.ETag, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt, &d.CreatedByEmail, &d.ProjectID, &d.ProjectName, &d.fidelity, &d.behavior, &d.RouteID); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(operations, &d.operations); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(targets, &d.Targets); err != nil {
		return nil, err
	}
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
	Certified     map[string]bool
	AuthMode      string
	Slots         []routing.Slot
	// Lifecycle is the target model's documented deprecation and retirement.
	Lifecycle *catalog.LifecycleView
}

func (r *resolved) available() bool {
	return r != nil && r.ProviderState == "active" && r.Published && len(r.Certified) > 0
}

// resolveTargets looks up every provider model referenced by the targets against the
// providers' activated revisions, which is what the gateway will serve, and
// the reference catalog's documented lifecycle of each.
func resolveTargets(ctx context.Context, q database.Queryer, targets []routing.PublishedTarget, reference *catalog.Signed) (map[string]*resolved, error) {
	ids := make([]string, 0, len(targets))
	for _, t := range targets {
		ids = append(ids, t.ProviderModelID)
	}
	rows, err := q.Query(ctx, `SELECT m.id::text,p.id::text,p.name,m.upstream_model,p.state,
		coalesce(r.models,'[]'::jsonb),coalesce(r.configuration->>'auth_mode','none'),
		coalesce(r.slots,'[]'::jsonb),
		ARRAY(SELECT c.id::text FROM olp.provider_credentials c WHERE c.provider_id=p.id AND c.revoked_at IS NULL),
		coalesce(coalesce(r.configuration,p.configuration)->'options'->>'vendor_id',''),coalesce(r.configuration->>'kind',p.kind),
		coalesce(coalesce(r.configuration,p.configuration)->'options'->'models'->m.upstream_model->>'canonical_model','')
		FROM olp.provider_models m JOIN olp.providers p ON p.id=m.provider_id
		LEFT JOIN olp.provider_revisions r ON r.id=p.active_revision_id
		WHERE m.id=ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*resolved{}
	for rows.Next() {
		var id string
		var models, slots []byte
		var credentials []string
		var vendorID, kind, canonical string
		r := &resolved{Certified: map[string]bool{}}
		if err = rows.Scan(&id, &r.ProviderID, &r.ProviderName, &r.ProviderModel, &r.ProviderState, &models, &r.AuthMode, &slots, &credentials, &vendorID, &kind, &canonical); err != nil {
			return nil, err
		}
		if vendorID == "" {
			vendorID = vendors.DefaultFor(kind)
		}
		r.Lifecycle = reference.Lifecycle(vendorID, r.ProviderModel, canonical)
		if err = json.Unmarshal(slots, &r.Slots); err != nil {
			return nil, err
		}
		for i := range r.Slots {
			slot := &r.Slots[i]
			if slot.CredentialID != nil && !slices.Contains(credentials, *slot.CredentialID) {
				slot.CredentialID = nil
			}
		}
		var published []routing.RevisionModel
		if err = json.Unmarshal(models, &published); err != nil {
			return nil, err
		}
		for _, m := range published {
			if m.ID != id {
				continue
			}
			r.Published = true
			for _, c := range m.Capabilities {
				if c.Source == "certified" {
					r.Certified[c.Operation+"/"+c.Surface+"/"+c.Mode] = true
				}
			}
		}
		out[id] = r
	}
	return out, rows.Err()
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
	Certification            string                     `json:"certification"`
}

type draftSummaryView struct {
	ID          string          `json:"id"`
	Slug        string          `json:"slug"`
	State       string          `json:"state"`
	ETag        string          `json:"etag"`
	ProjectID   *string         `json:"project_id"`
	ProjectName *string         `json:"project_name"`
	Fidelity    json.RawMessage `json:"fidelity"`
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
		ResponsesMCPItems: behavior.ResponsesMCPItems, RunLimits: behavior.RunLimits, Certification: certification,
	}
}

func targetsJSON(targets []routing.PublishedTarget, live map[string]*resolved) []targetView {
	out := make([]targetView, 0, len(targets))
	for _, t := range targets {
		out = append(out, targetJSON(t, live[t.ProviderModelID]))
	}
	return out
}

func (d *draft) summary() draftSummaryView {
	return draftSummaryView{ID: d.ID, Slug: d.Slug, State: d.State, ETag: d.ETag, ProjectID: d.ProjectID, ProjectName: d.ProjectName, Fidelity: json.RawMessage(d.fidelity)}
}

func (d *draft) detail(live map[string]*resolved) draftDetailView {
	return draftDetailView{
		ID: d.ID, Slug: d.Slug, State: d.State, OverallTimeoutMS: d.overallTimeoutMS, MaxAttempts: d.maxAttempts,
		ETag: d.ETag, Operations: d.operations, Targets: targetsJSON(d.Targets, live),
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, BasedOnRevision: d.BasedOnRevision,
		CreatedByEmail: d.CreatedByEmail, ProjectID: d.ProjectID, ProjectName: d.ProjectName,
		RouteID: d.RouteID, Fidelity: json.RawMessage(d.fidelity),
		behaviorView: decodeBehaviorView(d.behavior),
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
		targets, err := ValidateAndNormalizeDraftInput(r.Context(), tx, &input, input.ProjectID, nil)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		id, etag := ids.New(), ids.New()
		if err = StageDraft(r.Context(), tx, NewDraft{ID: id, CreatedBy: p.UserID(), ProjectID: input.ProjectID}, etag, input.Content(targets, nil)); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Reply{Status: 201, Location: "/api/v1/route-drafts/" + id, ETag: etag, Body: draftCreatedView{ID: id, Slug: input.Slug, State: "draft", ETag: etag, ProjectID: input.ProjectID, Fidelity: input.Fidelity}}
		return result, access.Event{Action: "route_draft.create", Resource: "route_draft", ID: id}, nil
	})
}

func (s *Server) replaceDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input DraftInput
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a, r, access.ProjectRow("route_drafts", id).And(access.Create("routes", nil, input.Slug)), func(tx pgx.Tx, p authz.Principal) (*draft, error) {
		current, err := loadDraft(r.Context(), tx, id, true)
		if err != nil {
			return nil, err
		}
		return current, p.Project(current.ProjectID, authz.Change)
	}, func(tx pgx.Tx, _ authz.Principal, current *draft) (httpkit.Reply, access.Event, error) {
		if err = httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if input.ProjectID != nil && !SameProject(input.ProjectID, current.ProjectID) {
			return httpkit.Reply{}, access.Event{}, problem.Invalid("project_id", "The draft's project is set at creation and cannot change.")
		}
		targets, err := ValidateAndNormalizeDraftInput(r.Context(), tx, &input, current.ProjectID, current.Targets)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag := ids.New()
		if err = StageDraft(r.Context(), tx, ExistingDraft{ID: id}, etag, input.Content(targets, nil)); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		updated, err := loadDraft(r.Context(), tx, id, false)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result, err := s.draftDetail(r.Context(), tx, updated)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return result, access.Event{Action: "route_draft.update", Resource: "route_draft", ID: id}, nil
	})
}

func (s *Server) deleteDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a, r, access.ProjectRow("route_drafts", id), func(tx pgx.Tx, p authz.Principal) (*draft, error) {
		current, err := loadDraft(r.Context(), tx, id, true)
		if err != nil {
			return nil, err
		}
		return current, p.Project(current.ProjectID, authz.Change)
	}, func(tx pgx.Tx, _ authz.Principal, current *draft) (httpkit.Reply, access.Event, error) {
		if err = httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = tx.Exec(r.Context(), "DELETE FROM olp.route_drafts WHERE id=$1", id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Reply{Status: 204}, access.Event{Action: "route_draft.delete", Resource: "route_draft", ID: id}, nil
	})
}
