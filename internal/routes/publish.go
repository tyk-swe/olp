package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/guardrails/attachment"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func PassthroughAccessError(err error) error {
	var refusal *routing.Refusal
	if errors.As(err, &refusal) {
		return problem.Fail(422, refusal.Code, refusal.Message)
	}
	var validation *routing.ValidationError
	if errors.As(err, &validation) {
		return problem.Invalid(validation.Field, validation.Message)
	}
	return err
}

// check verifies that every target can serve the draft's operations from its
// provider's activated revision.
func check(d *draft, live map[string]*resolved) error {
	if err := d.ValidateFidelity(); err != nil {
		return err
	}
	route, err := d.routingRoute(d.ID)
	if err != nil {
		return err
	}
	if err := route.ValidatePassthrough(); err != nil {
		return PassthroughAccessError(err)
	}
	for _, t := range d.Targets {
		r, ok := live[t.ProviderModelID]
		label := t.ProviderName + "/" + t.ProviderModel
		switch {
		case !ok:
			return problem.Fail(422, "target_unknown", "Target "+label+" no longer exists.")
		case r.ProviderState != "active":
			return problem.Fail(422, "provider_not_active", "Target "+label+" belongs to a connection that is not active.")
		case !r.Published:
			return problem.Fail(422, "model_not_published", "Target "+label+" is not part of the connection's activated revision.")
		}
		for _, op := range d.operations {
			if route.IsPassthrough() && op == routing.PassthroughOperation {
				continue
			}
			certified := false
			for key := range r.Certified {
				certified = certified || len(key) > len(op) && key[:len(op)+1] == op+"/"
			}
			if !certified {
				return problem.Fail(422, "capability_not_certified", "Target "+label+" has no certified "+op+" capability.")
			}
		}
	}
	return nil
}

// checkReferences verifies that every route a draft falls back to, delegates
// to or classifies with is active, and every plugin its selectors run is an
// approved confined plugin, so activation never dangles. A route retired
// afterwards is skipped at request time with a recorded reason.
func checkReferences(ctx context.Context, q database.Queryer, d *draft) error {
	behavior, err := routing.DecodeBehavior(d.behavior)
	if err != nil {
		return err
	}
	references := behavior.References()

	for _, slug := range references {
		var active bool
		if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.routes WHERE slug=$1 AND state='active')", slug).Scan(&active); err != nil {
			return err
		}
		if !active {
			return problem.Fail(422, "route_reference_unknown", "Route "+slug+" is not an active route.")
		}
	}
	for _, selector := range behavior.Selectors {
		if p := selector.When.Plugin; p != nil {
			var usable bool
			if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.plugins WHERE digest=$1 AND approved_at IS NOT NULL AND manifest->'capabilities'->>'route_predicate'='true')", p.Digest).Scan(&usable); err != nil {
				return err
			}
			if !usable {
				return problem.Fail(422, "route_plugin_unavailable", "Selector "+selector.ID+" names a plugin that is not an approved route predicate plugin.")
			}
		}
	}
	return nil
}

func sameBehavior(a, b []byte) bool {
	left, _ := routing.DecodeBehavior(a)
	right, _ := routing.DecodeBehavior(b)
	return reflect.DeepEqual(left, right)
}

type activateDraftReply struct {
	RouteID           string            `json:"route_id"`
	RevisionID        string            `json:"revision_id"`
	Revision          int               `json:"revision"`
	DraftETag         string            `json:"draft_etag"`
	RuntimeGeneration release.Published `json:"runtime_generation"`
}

type retireRouteReply struct {
	ETag              string            `json:"etag"`
	RuntimeGeneration release.Published `json:"runtime_generation"`
}

func (s *Server) validateDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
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
		if _, err := s.checkLockedDraft(r.Context(), tx, current); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag := ids.New()
		if _, err = tx.Exec(r.Context(), "UPDATE olp.route_drafts SET state='validated',etag=$2,updated_at=now() WHERE id=$1", id, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		current.State, current.ETag = "validated", etag
		return httpkit.Detail(current.summary(), etag), access.Event{Action: "route_draft.validate", Resource: "route_draft", ID: id}, nil
	})
}

func (s *Server) activateDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var slug string
	if err := a.Pool.QueryRow(r.Context(), "SELECT slug FROM olp.route_drafts WHERE id=$1", id).Scan(&slug); err != nil {
		return httpkit.Reply{}, err
	}
	draftPlan := access.ProjectRow("route_drafts", id).And(access.Create("routes", nil, slug)).Publish()
	return access.Mutate(a, r, draftPlan, nil, func(tx pgx.Tx, p authz.Principal) (*draft, error) {
		// The stored reply discloses the draft, so the caller must still reach
		// its project before a replay is served.
		current, err := loadDraft(r.Context(), tx, id, true)
		if err != nil {
			return nil, err
		}
		if err := p.Project(current.ProjectID, authz.Change); err != nil {
			return nil, err
		}
		return current, nil
	}, func(tx pgx.Tx, p authz.Principal, current *draft) (httpkit.Reply, access.Event, error) {
		if err = httpkit.Match(r, current.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if current.Slug != slug {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusPreconditionFailed, "etag_mismatch", "Reload the draft and retry.")
		}
		promoted, err := s.promote(r.Context(), tx, current, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.Publish(r.Context(), tx, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if behavior, _ := routing.DecodeBehavior(current.behavior); behavior.Cache != nil && behavior.Cache.AllowUnsealedVectors {
			if err = access.Audit(r.Context(), tx, r, p.Actor(), "cache.semantic_acknowledge", "route", promoted.routeID, "success"); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		result := httpkit.Detail(activateDraftReply{RouteID: promoted.routeID, RevisionID: promoted.revisionID, Revision: promoted.revision, DraftETag: promoted.etag, RuntimeGeneration: generation}, promoted.etag)
		return result, access.Event{Action: "route.activate", Resource: "route", ID: promoted.routeID}, nil
	})
}

// promotion is the route revision a draft became.
type promotion struct {
	routeID, revisionID string
	revision            int
	etag                string
}

func (s *Server) checkLockedDraft(ctx context.Context, tx pgx.Tx, current *draft) (map[string]*resolved, error) {
	if err := reserveOrdinarySlug(ctx, tx, current.Slug); err != nil {
		return nil, err
	}
	live, err := resolveTargets(ctx, tx, current.Targets, s.Catalog)
	if err != nil {
		return nil, err
	}
	if err := check(current, live); err != nil {
		return nil, err
	}
	if err := checkReferences(ctx, tx, current); err != nil {
		return nil, err
	}
	if err := compileDraftExecution(ctx, tx, current); err != nil {
		return nil, err
	}
	return live, nil
}

// promote checks a locked draft against live provider state and records it
// as its route's next revision without publishing a release, so a caller can
// promote several drafts and publish once.
func (s *Server) promote(ctx context.Context, tx pgx.Tx, current *draft, actor string) (promotion, error) {
	live, err := s.checkLockedDraft(ctx, tx, current)
	if err != nil {
		return promotion{}, err
	}
	for i := range current.Targets {
		t := &current.Targets[i]
		if l := live[t.ProviderModelID]; l != nil {
			t.ProviderID, t.ProviderName, t.ProviderModel = l.ProviderID, l.ProviderName, l.ProviderModel
		}
	}
	var routeID string
	var revision int
	var routeProject *string
	err = tx.QueryRow(ctx, "SELECT id::text,latest_revision,project_id::text FROM olp.routes WHERE slug=$1 FOR UPDATE", current.Slug).Scan(&routeID, &revision, &routeProject)
	revisionID := ids.New()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		routeID, revision = ids.New(), 1
		if _, err = tx.Exec(ctx, "INSERT INTO olp.routes(id,slug,created_by,latest_revision,latest_revision_id,etag,project_id) VALUES($1,$2,$3,1,$4,$5,$6)", routeID, current.Slug, actor, revisionID, ids.New(), current.ProjectID); err != nil {
			return promotion{}, err
		}
	case err != nil:
		return promotion{}, err
	case !SameProject(routeProject, current.ProjectID):
		return promotion{}, problem.Fail(409, "route_project_mismatch", "An existing route with this slug belongs to a different project.")
	default:
		revision++
	}
	operations, _ := json.Marshal(current.operations)
	targets, _ := json.Marshal(current.Targets)
	policy, _, err := loadPolicy(ctx, tx, "route-draft", current.ID, false)
	if err != nil {
		return promotion{}, err
	}
	encodedPolicy, _ := json.Marshal(policy)
	if _, err = tx.Exec(ctx, "INSERT INTO olp.route_revisions(id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity,behavior) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)", revisionID, routeID, revision, current.Slug, operations, current.overallTimeoutMS, current.maxAttempts, targets, current.ID, actor, encodedPolicy, current.fidelity, current.behavior); err != nil {
		return promotion{}, err
	}
	if _, err = tx.Exec(ctx, "UPDATE olp.routes SET latest_revision=$2,latest_revision_id=$3,state='active',retired_at=NULL,retired_by=NULL,etag=$4 WHERE id=$1", routeID, revision, revisionID, ids.New()); err != nil {
		return promotion{}, err
	}
	if err = attachment.Promote(ctx, tx, actor, current.ID, routeID); err != nil {
		return promotion{}, err
	}
	var exposure *bool
	if err = tx.QueryRow(ctx, "SELECT catalog_expose_upstream_models FROM olp.route_drafts WHERE id=$1", current.ID).Scan(&exposure); err != nil {
		return promotion{}, err
	}
	if exposure != nil {
		if err = SetCatalogExposure(ctx, tx, routeID, *exposure, ids.New()); err != nil {
			return promotion{}, err
		}
		if _, err = tx.Exec(ctx, "UPDATE olp.route_drafts SET catalog_expose_upstream_models=NULL WHERE id=$1", current.ID); err != nil {
			return promotion{}, err
		}
	}
	etag := ids.New()
	if _, err = tx.Exec(ctx, "UPDATE olp.route_drafts SET state='validated',targets=$2,etag=$3,based_on_revision_id=$4,updated_at=now() WHERE id=$1", current.ID, targets, etag, revisionID); err != nil {
		return promotion{}, err
	}
	return promotion{routeID: routeID, revisionID: revisionID, revision: revision, etag: etag}, nil
}

func (s *Server) retireRoute(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a, r, access.ProjectRow("routes", id).Publish(), nil, func(tx pgx.Tx, p authz.Principal) (retirable, error) {
		// The stored reply discloses the route, so the caller must still reach
		// its project before a replay is served.
		var state, current string
		var project *string
		if err = tx.QueryRow(r.Context(), "SELECT state,etag::text,project_id::text FROM olp.routes WHERE id=$1 FOR UPDATE", id).Scan(&state, &current, &project); err != nil {
			return retirable{}, err
		}
		if err := p.Project(project, authz.Change); err != nil {
			return retirable{}, err
		}
		return retirable{state: state, etag: current}, nil
	}, func(tx pgx.Tx, p authz.Principal, target retirable) (httpkit.Reply, access.Event, error) {
		state, current := target.state, target.etag
		if err = httpkit.Match(r, current); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if state == "retired" {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "route_retired", "This route is already retired.")
		}
		etag := ids.New()
		if _, err = tx.Exec(r.Context(), "UPDATE olp.routes SET state='retired',retired_at=now(),retired_by=$2,etag=$3 WHERE id=$1", id, p.UserID(), etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.Publish(r.Context(), tx, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		result := httpkit.Detail(retireRouteReply{ETag: etag, RuntimeGeneration: generation}, etag)
		return result, access.Event{Action: "route.retire", Resource: "route", ID: id}, nil
	})
}

type retirable struct{ state, etag string }

func SetCatalogExposure(ctx context.Context, tx pgx.Tx, routeID string, exposeUpstreamModels bool, etag string) error {
	_, err := tx.Exec(ctx, `INSERT INTO olp.model_catalog_route_settings(route_id,expose_upstream_models,etag) VALUES($1,$2,$3) ON CONFLICT(route_id) DO UPDATE SET expose_upstream_models=excluded.expose_upstream_models,etag=excluded.etag`, routeID, exposeUpstreamModels, etag)
	return err
}
