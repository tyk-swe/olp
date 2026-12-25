package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

type revisionRow struct {
	ID               string
	RouteID          string
	Revision         int
	Slug             string
	Operations       []string
	OverallTimeoutMS int
	MaxAttempts      int
	Targets          []routing.PublishedTarget
	Fidelity         []byte
	Behavior         []byte
	SourceDraftID    string
	ActivatedBy      string
	ActivatedAt      time.Time
	Policy           *routing.Policy
}

const revisionColumns = "v.id::text,v.route_id::text,v.revision,v.slug,v.operations,v.overall_timeout_ms,v.max_attempts,v.targets,v.source_draft_id::text,v.activated_by::text,v.activated_at,v.routing_policy,v.fidelity,v.behavior"

func (v *revisionRow) scanDestinations() []any {
	return []any{&v.ID, &v.RouteID, &v.Revision, &v.Slug, &v.Operations, &v.OverallTimeoutMS, &v.MaxAttempts, &v.Targets, &v.SourceDraftID, &v.ActivatedBy, &v.ActivatedAt, &v.Policy, &v.Fidelity, &v.Behavior}
}

func scanRevision(row pgx.Row) (*revisionRow, error) {
	var v revisionRow
	if err := row.Scan(v.scanDestinations()...); err != nil {
		return nil, err
	}
	return &v, nil
}

func loadRevision(ctx context.Context, q database.Queryer, routeID, ref string) (*revisionRow, error) {
	if n, err := strconv.Atoi(ref); err == nil {
		return scanRevision(q.QueryRow(ctx, "SELECT "+revisionColumns+" FROM olp.route_revisions v WHERE v.route_id=$1 AND v.revision=$2", routeID, n))
	}
	id, err := ids.Parse(ref)
	if err != nil {
		return nil, problem.Fail(404, "not_found", "Unknown revision.")
	}
	return scanRevision(q.QueryRow(ctx, "SELECT "+revisionColumns+" FROM olp.route_revisions v WHERE v.route_id=$1 AND v.id=$2", routeID, id))
}

type revisionView struct {
	ID               string          `json:"id"`
	RouteID          string          `json:"route_id"`
	Revision         int             `json:"revision"`
	Slug             string          `json:"slug"`
	OverallTimeoutMS int             `json:"overall_timeout_ms"`
	MaxAttempts      int             `json:"max_attempts"`
	SourceDraftID    string          `json:"source_draft_id"`
	ActivatedBy      string          `json:"activated_by"`
	ActivatedAt      time.Time       `json:"activated_at"`
	Operations       []string        `json:"operations"`
	Targets          []targetView    `json:"targets"`
	RoutingPolicy    *routing.Policy `json:"routing_policy"`
	Fidelity         json.RawMessage `json:"fidelity"`
	behaviorView
}

type routeView struct {
	ID             string       `json:"id"`
	Slug           string       `json:"slug"`
	State          string       `json:"state"`
	ETag           string       `json:"etag"`
	RetiredAt      *time.Time   `json:"retired_at"`
	RetiredBy      *string      `json:"retired_by"`
	CreatedAt      time.Time    `json:"created_at"`
	RevisionCount  int          `json:"revision_count"`
	LatestRevision revisionView `json:"latest_revision"`
	CreatedByEmail *string      `json:"created_by_email"`
	ProjectID      *string      `json:"project_id"`
	ProjectName    *string      `json:"project_name"`
	DraftID        *string      `json:"draft_id,omitempty"`
}

type revisionDiffView struct {
	FromRevision         int             `json:"from_revision"`
	ToRevision           int             `json:"to_revision"`
	SlugChanged          bool            `json:"slug_changed"`
	TimeoutChanged       bool            `json:"timeout_changed"`
	MaxAttemptsChanged   bool            `json:"max_attempts_changed"`
	OperationsAdded      []string        `json:"operations_added"`
	OperationsRemoved    []string        `json:"operations_removed"`
	TargetsAdded         []string        `json:"targets_added"`
	TargetsRemoved       []string        `json:"targets_removed"`
	TargetsChanged       []string        `json:"targets_changed"`
	RoutingPolicyChanged bool            `json:"routing_policy_changed"`
	RoutingPolicyBefore  *routing.Policy `json:"routing_policy_before"`
	RoutingPolicyAfter   *routing.Policy `json:"routing_policy_after"`
	FidelityChanged      bool            `json:"fidelity_changed"`
	FidelityBefore       json.RawMessage `json:"fidelity_before"`
	FidelityAfter        json.RawMessage `json:"fidelity_after"`
	BehaviorChanged      bool            `json:"behavior_changed"`
	BehaviorBefore       behaviorView    `json:"behavior_before"`
	BehaviorAfter        behaviorView    `json:"behavior_after"`
}

func (v *revisionRow) view(live map[string]*resolved) revisionView {
	return revisionView{
		ID: v.ID, RouteID: v.RouteID, Revision: v.Revision, Slug: v.Slug,
		OverallTimeoutMS: v.OverallTimeoutMS, MaxAttempts: v.MaxAttempts,
		SourceDraftID: v.SourceDraftID, ActivatedBy: v.ActivatedBy, ActivatedAt: v.ActivatedAt.UTC(),
		Operations: v.Operations, Targets: targetsJSON(v.Targets, live),
		RoutingPolicy: policyOrDefault(v.Policy), Fidelity: json.RawMessage(v.Fidelity),
		behaviorView: decodeBehaviorView(v.Behavior),
	}
}

type routeRow struct {
	ID             string
	Slug           string
	State          string
	ETag           string
	RetiredAt      *time.Time
	RetiredBy      *string
	CreatedAt      time.Time
	RevisionCount  int
	CreatedByEmail *string
	ProjectID      *string
	ProjectName    *string
	Latest         *revisionRow
}

func (s *Server) routeJSON(ctx context.Context, q database.Queryer, row *routeRow) (routeView, error) {
	live, err := resolveTargets(ctx, q, row.Latest.Targets, s.Catalog)
	if err != nil {
		return routeView{}, err
	}
	return routeBody(row, live), nil
}

func routeBody(row *routeRow, live map[string]*resolved) routeView {
	var retiredAt *time.Time
	if row.RetiredAt != nil {
		t := row.RetiredAt.UTC()
		retiredAt = &t
	}
	return routeView{
		ID: row.ID, Slug: row.Slug, State: row.State, ETag: row.ETag,
		RetiredAt: retiredAt, RetiredBy: row.RetiredBy, CreatedAt: row.CreatedAt.UTC(),
		RevisionCount: row.RevisionCount, LatestRevision: row.Latest.view(live),
		CreatedByEmail: row.CreatedByEmail, ProjectID: row.ProjectID, ProjectName: row.ProjectName,
	}
}

const routeColumns = "r.id::text,r.slug,r.state,r.etag::text,r.retired_at,r.retired_by::text,r.created_at,r.latest_revision,u.email,r.project_id::text,pr.name," + revisionColumns
const routeFrom = " FROM olp.routes r JOIN olp.users u ON u.id=r.created_by JOIN olp.route_revisions v ON v.id=r.latest_revision_id LEFT JOIN olp.projects pr ON pr.id=r.project_id"

func authorizedRouteProject(ctx context.Context, q database.Queryer, id string, p authz.Principal, need authz.Need) (*string, error) {
	var project *string
	if err := q.QueryRow(ctx, "SELECT project_id::text FROM olp.routes WHERE id=$1", id).Scan(&project); err != nil {
		return nil, err
	}
	return project, p.Project(project, need)
}

func scanRoute(row pgx.Row) (*routeRow, error) {
	var r routeRow
	var v revisionRow
	fields := []any{&r.ID, &r.Slug, &r.State, &r.ETag, &r.RetiredAt, &r.RetiredBy, &r.CreatedAt, &r.RevisionCount, &r.CreatedByEmail, &r.ProjectID, &r.ProjectName}
	if err := row.Scan(append(fields, v.scanDestinations()...)...); err != nil {
		return nil, err
	}
	r.Latest = &v
	return &r, nil
}

const (
	maxRouteSearchLength      = 200
	routeInstallationSentinel = "installation"
)

type routeListFilter struct {
	searchPattern    any
	status           string
	projectFilter    any
	installationOnly bool
}

var routeLikeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLikePattern(raw string) string {
	return "%" + routeLikeEscaper.Replace(raw) + "%"
}

func parseRouteListFilter(r *http.Request) (routeListFilter, error) {
	query := r.URL.Query()
	var filter routeListFilter
	if raw := strings.TrimSpace(query.Get("q")); raw != "" {
		if len(raw) > maxRouteSearchLength {
			return routeListFilter{}, problem.Invalid("q", "Use a search query of at most 200 characters.")
		}
		filter.searchPattern = escapeLikePattern(raw)
	}
	if raw := strings.TrimSpace(query.Get("status")); raw != "" {
		switch raw {
		case "active", "retired":
			filter.status = raw
		default:
			return routeListFilter{}, problem.Invalid("status", "Use active or retired.")
		}
	}
	if raw := strings.TrimSpace(query.Get("project_id")); raw != "" {
		if strings.EqualFold(raw, routeInstallationSentinel) {
			filter.installationOnly = true
		} else {
			projectID, err := ids.Parse(raw)
			if err != nil {
				return routeListFilter{}, problem.Invalid("project_id", "Use a project UUID or installation.")
			}
			filter.projectFilter = projectID
		}
	}
	return filter, nil
}

func (s *Server) routes(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	filter, err := parseRouteListFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	const whereClause = ` WHERE r.id<$1
 AND ($2 OR r.project_id=ANY($3::uuid[]))
 AND ($4::text IS NULL OR r.slug ILIKE $4 ESCAPE '\')
 AND ($5::text = '' OR r.state=$5)
 AND ((NOT $6 AND $7::uuid IS NULL) OR ($6 AND r.project_id IS NULL) OR ($7::uuid IS NOT NULL AND r.project_id=$7))
 ORDER BY r.id DESC LIMIT $8`
	rows, err := s.Access.Pool.Query(r.Context(), "SELECT "+routeColumns+routeFrom+whereClause, page.Before, p.AllProjects, p.ProjectIDs(), filter.searchPattern, filter.status, filter.installationOnly, filter.projectFilter, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	routes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*routeRow, error) { return scanRoute(row) })
	if err != nil {
		return httpkit.Reply{}, err
	}
	var targets []routing.PublishedTarget
	for _, route := range routes {
		targets = append(targets, route.Latest.Targets...)
	}
	live, err := resolveTargets(r.Context(), s.Access.Pool, targets, s.Catalog)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]routeView, len(routes))
	for i, route := range routes {
		items[i] = routeBody(route, live)
	}
	return httpkit.ListReplyBy(items, page, func(item routeView) string { return item.ID }), nil
}

func (s *Server) route(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	row, err := scanRoute(s.Access.Pool.QueryRow(r.Context(), "SELECT "+routeColumns+routeFrom+" WHERE r.id=$1", id))
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(row.ProjectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	item, err := s.routeJSON(r.Context(), s.Access.Pool, row)
	if err != nil {
		return httpkit.Reply{}, err
	}
	draftID, found, err := FindLatestDraftID(r.Context(), s.Access.Pool, row.Slug, row.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if found {
		item.DraftID = &draftID
	}
	return httpkit.Detail(item, row.ETag), nil
}

func (s *Server) revisions(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	page, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err := authorizedRouteProject(r.Context(), s.Access.Pool, id, p, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	rows, err := s.Access.Pool.Query(r.Context(), "SELECT "+revisionColumns+" FROM olp.route_revisions v WHERE v.route_id=$1 AND v.id<$2 ORDER BY v.id DESC LIMIT $3", id, page.Before, page.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	revisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*revisionRow, error) { return scanRevision(row) })
	if err != nil {
		return httpkit.Reply{}, err
	}
	var all []routing.PublishedTarget
	for _, v := range revisions {
		all = append(all, v.Targets...)
	}
	live, err := resolveTargets(r.Context(), s.Access.Pool, all, s.Catalog)
	if err != nil {
		return httpkit.Reply{}, err
	}
	items := make([]revisionView, 0, len(revisions))
	for _, v := range revisions {
		items = append(items, v.view(live))
	}
	return httpkit.ListReplyBy(items, page, func(item revisionView) string { return item.ID }), nil
}

func (s *Server) revision(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err := authorizedRouteProject(r.Context(), s.Access.Pool, id, p, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	v, err := loadRevision(r.Context(), s.Access.Pool, id, r.PathValue("revision_id"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	live, err := resolveTargets(r.Context(), s.Access.Pool, v.Targets, s.Catalog)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.OK(v.view(live)), nil
}

func (s *Server) revisionDiff(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if _, err := authorizedRouteProject(r.Context(), s.Access.Pool, id, p, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	from, err := loadRevision(r.Context(), s.Access.Pool, id, r.URL.Query().Get("from"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	to, err := loadRevision(r.Context(), s.Access.Pool, id, r.URL.Query().Get("to"))
	if err != nil {
		return httpkit.Reply{}, err
	}
	label := func(t routing.PublishedTarget) string { return t.ProviderName + "/" + t.ProviderModel }
	before := map[string]routing.PublishedTarget{}
	for _, t := range from.Targets {
		before[targetIdentityKey(t.ProviderModelID, t.ProviderID, t.ProviderModel)] = t
	}
	after := map[string]routing.PublishedTarget{}
	for _, t := range to.Targets {
		after[targetIdentityKey(t.ProviderModelID, t.ProviderID, t.ProviderModel)] = t
	}
	added, removed, changed := []string{}, []string{}, []string{}
	for key, t := range after {
		prev, ok := before[key]
		switch {
		case !ok:
			added = append(added, label(t))
		case prev.Priority != t.Priority || prev.Weight != t.Weight || prev.TimeoutMS != t.TimeoutMS || !slices.Equal(prev.Tags, t.Tags) || !reflect.DeepEqual(prev.Shadow, t.Shadow):
			changed = append(changed, label(t))
		}
	}
	for key, t := range before {
		if _, ok := after[key]; !ok {
			removed = append(removed, label(t))
		}
	}
	opsAdded, opsRemoved := []string{}, []string{}
	for _, op := range to.Operations {
		if !slices.Contains(from.Operations, op) {
			opsAdded = append(opsAdded, op)
		}
	}
	for _, op := range from.Operations {
		if !slices.Contains(to.Operations, op) {
			opsRemoved = append(opsRemoved, op)
		}
	}
	for _, list := range []*[]string{&added, &removed, &changed} {
		slices.Sort(*list)
	}
	return httpkit.OK(revisionDiffView{
		FromRevision: from.Revision, ToRevision: to.Revision,
		SlugChanged: from.Slug != to.Slug, TimeoutChanged: from.OverallTimeoutMS != to.OverallTimeoutMS, MaxAttemptsChanged: from.MaxAttempts != to.MaxAttempts,
		OperationsAdded: opsAdded, OperationsRemoved: opsRemoved,
		TargetsAdded: added, TargetsRemoved: removed, TargetsChanged: changed,
		RoutingPolicyChanged: !SamePolicy(from.Policy, to.Policy), RoutingPolicyBefore: policyOrDefault(from.Policy), RoutingPolicyAfter: policyOrDefault(to.Policy),
		FidelityChanged: !bytes.Equal(bytes.TrimSpace(from.Fidelity), bytes.TrimSpace(to.Fidelity)), FidelityBefore: json.RawMessage(from.Fidelity), FidelityAfter: json.RawMessage(to.Fidelity),
		BehaviorChanged: !sameBehavior(from.Behavior, to.Behavior), BehaviorBefore: decodeBehaviorView(from.Behavior), BehaviorAfter: decodeBehaviorView(to.Behavior),
	}), nil
}

func (s *Server) restoreRevision(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	ref := r.PathValue("revision_id")
	return access.Mutate(a, r, access.ProjectRow("routes", id), nil, func(tx pgx.Tx, p authz.Principal) (*string, error) {
		// The stored reply discloses the restored draft, so the caller must still
		// reach the route's project before a replay is served.
		return authorizedRouteProject(r.Context(), tx, id, p, authz.Change)
	}, func(tx pgx.Tx, p authz.Principal, project *string) (httpkit.Reply, access.Event, error) {
		v, err := loadRevision(r.Context(), tx, id, ref)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		behavior, err := routing.DecodeBehavior(v.Behavior)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		draftID, etag := ids.New(), ids.New()
		targets := slices.Clone(v.Targets)
		for i := range targets {
			targets[i].ID = ids.New()
		}
		content := DraftContent{
			Slug: v.Slug, Operations: v.Operations, OverallTimeoutMS: v.OverallTimeoutMS, MaxAttempts: v.MaxAttempts, Targets: targets,
			Fidelity: v.Fidelity, Behavior: behavior,
		}
		if err = StageDraft(r.Context(), tx, NewDraft{ID: draftID, CreatedBy: p.UserID(), ProjectID: project, BasedOn: &v.ID}, etag, content); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err = StageDraftPolicy(r.Context(), tx, draftID, etag, p.UserID(), v.Policy); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		d, err := loadDraft(r.Context(), tx, draftID, false)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result, err := s.draftDetail(r.Context(), tx, d)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result.Status, result.Location = 201, "/api/v1/route-drafts/"+draftID
		return result, access.Event{Action: "route_draft.restore", Resource: "route_draft", ID: draftID}, nil
	})
}

type SlugOwner struct {
	RouteID   string
	ProjectID *string
}

func RouteSlug(ctx context.Context, q database.Queryer, id string) (string, error) {
	var slug string
	err := q.QueryRow(ctx, "SELECT slug FROM olp.routes WHERE id=$1", id).Scan(&slug)
	return slug, err
}

func RouteBySlug(ctx context.Context, q database.Queryer, slug string) (SlugOwner, error) {
	var owner SlugOwner
	err := q.QueryRow(ctx, "SELECT id::text,project_id::text FROM olp.routes WHERE slug=$1", slug).Scan(&owner.RouteID, &owner.ProjectID)
	return owner, err
}

func SlugProjectIDs(ctx context.Context, q database.Queryer, slugs []string) ([]*string, error) {
	rows, err := q.Query(ctx, `SELECT r.project_id::text FROM (SELECT slug,project_id FROM olp.routes UNION ALL SELECT slug,project_id FROM olp.code_routes) r WHERE r.slug=ANY($1::text[])`, slugs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[*string])
}
