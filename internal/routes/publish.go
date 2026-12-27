package routes

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/guardrails/attachment"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

func PassthroughAccessError(err error) error {
	if refusal, ok := errors.AsType[*routing.Refusal](err); ok {
		return problem.Fail(422, refusal.Code, refusal.Message)
	}
	if validation, ok := errors.AsType[*routing.ValidationError](err); ok {
		return problem.Invalid(validation.Field, validation.Message)
	}
	return err
}

func publicationTargets(route routing.Route, targets []routing.PublishedTarget, live map[string]*resolved) ([]routing.PublishedTarget, error) {
	if err := route.ValidatePassthrough(); err != nil {
		return nil, PassthroughAccessError(err)
	}
	published := slices.Clone(targets)
	for i, t := range targets {
		r, ok := live[targetKey(t)]
		label := t.ProviderName + "/" + t.ProviderModel
		switch {
		case !ok:
			return nil, problem.Fail(422, "target_unknown", "Target "+label+" no longer exists.")
		case r.ProviderState != "active":
			return nil, problem.Fail(422, "provider_not_active", "Target "+label+" belongs to a connection that is not active.")
		case !r.Published:
			return nil, problem.Fail(422, "model_not_published", "Target "+label+" is not part of the connection's activated revision.")
		}
		wildcardTarget := t.ProviderModelID == "" && routing.IsWildcardTargetPattern(t.ProviderModel)
		for _, op := range route.Operations {
			if route.IsPassthrough() && op == routing.PassthroughOperation {
				continue
			}
			if wildcardTarget && route.AllowsUncatalogedModels() {
				continue
			}
			if !r.Operations[op] {
				return nil, problem.Fail(422, "capability_not_published", "Target "+label+" has no published "+op+" capability.")
			}
		}
		published[i].ProviderID, published[i].ProviderName = r.ProviderID, r.ProviderName
		if !wildcardTarget {
			published[i].ProviderModel = r.ProviderModel
		}
	}
	return published, nil
}

func checkReferences(ctx context.Context, q database.Queryer, behavior routing.Behavior) error {
	for _, selector := range behavior.Selectors {
		p := selector.When.Plugin
		if p == nil {
			continue
		}
		var usable bool
		if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.plugins WHERE digest=$1 AND approved_at IS NOT NULL AND manifest->'capabilities'->>'route_predicate'='true')", p.Digest).Scan(&usable); err != nil {
			return err
		}
		if !usable {
			return problem.Fail(422, "route_plugin_unavailable", "Selector "+selector.ID+" names a plugin that is not an approved route predicate plugin.")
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

func (s *Server) activateDraft(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	a := s.Access
	id, err := httpkit.IDParam(r, "draft_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input *DraftInput
	var slug string
	if r.ContentLength != 0 {
		input = new(DraftInput)
		if err := httpkit.DecodeUnique(r, input); err != nil {
			return httpkit.Reply{}, err
		}
		slug = input.Slug
	} else if err := a.Pool.QueryRow(r.Context(), "SELECT slug FROM olp.route_drafts WHERE id=$1", id).Scan(&slug); err != nil {
		return httpkit.Reply{}, err
	}
	draftPlan := access.ProjectRow("route_drafts", id).And(access.Create("routes", nil, slug)).Publish()
	return access.Mutate(a, r, draftPlan, input, func(tx pgx.Tx, p authz.Principal) (*draft, error) {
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
		candidate, err := activationDraft(r, tx, current, input, slug)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		promoted, err := s.promote(r.Context(), tx, candidate, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.Publish(r.Context(), tx, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if cache := candidate.Behavior.Cache; cache != nil && cache.AllowUnsealedVectors {
			if err = access.Audit(r.Context(), tx, r, p.Actor(), "cache.semantic_acknowledge", "route", promoted.routeID, "success"); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		result := httpkit.Detail(activateDraftReply{RouteID: promoted.routeID, RevisionID: promoted.revisionID, Revision: promoted.revision, DraftETag: promoted.etag, RuntimeGeneration: generation}, promoted.etag)
		return result, access.Event{
			Action:   "route.activate",
			Resource: "route",
			ID:       promoted.routeID,
			After: map[string]any{
				"route_id":    promoted.routeID,
				"revision_id": promoted.revisionID,
				"revision":    promoted.revision,
				"slug":        candidate.Slug,
				"state":       "active",
			},
		}, nil
	})
}

func activationDraft(r *http.Request, tx pgx.Tx, current *draft, input *DraftInput, slug string) (*draft, error) {
	if err := httpkit.Match(r, current.ETag); err != nil {
		return nil, err
	}
	if input != nil {
		return replaceLockedDraft(r.Context(), tx, current, *input)
	}
	if current.Slug != slug {
		return nil, problem.Fail(http.StatusPreconditionFailed, "etag_mismatch", "Reload the draft and retry.")
	}
	return current, nil
}

// promotion is the route revision a draft became.
type promotion struct {
	routeID, revisionID string
	revision            int
	etag                string
}

func (s *Server) checkLockedDraft(ctx context.Context, tx pgx.Tx, current *draft) ([]routing.PublishedTarget, error) {
	if err := reserveOrdinarySlug(ctx, tx, current.Slug); err != nil {
		return nil, err
	}
	live, err := resolveTargets(ctx, tx, current.Targets, s.Catalog)
	if err != nil {
		return nil, err
	}
	fidelity, err := routing.DecodeFidelity(current.Fidelity)
	if err != nil {
		return nil, problem.Invalid("fidelity", err.Error())
	}
	if current.behaviorErr != nil {
		return nil, current.behaviorErr
	}
	route := current.routingRoute(ptr.Or(current.RouteID, current.ID), current.ID, current.ProjectID, fidelity)
	targets, err := publicationTargets(route, current.Targets, live)
	if err != nil {
		return nil, err
	}
	if err := checkReferences(ctx, tx, route.Behavior); err != nil {
		return nil, err
	}
	if err := compileDraftExecution(ctx, tx, current.ID, route); err != nil {
		return nil, err
	}
	return targets, nil
}

// compileDraftExecution checks the same configured links used by release
// installation. It is read-only and never performs provider inference or probes.
func compileDraftExecution(ctx context.Context, tx pgx.Tx, draftID string, route routing.Route) error {
	if !route.Fidelity.Strict() && !route.IsPassthrough() {
		return nil
	}
	snapshot, err := release.ReadRouteDependencies(ctx, tx, route)
	if err != nil {
		return err
	}
	staged, err := attachment.Staged(ctx, tx, draftID, route.ID)
	if err != nil {
		return err
	}
	if snapshot.Guardrails, err = snapshot.Guardrails.WithStaged(staged); err != nil {
		return err
	}
	if err = snapshot.ValidateRouteContracts(route); err != nil {
		if refusal := problem.FromContract(err); refusal != nil {
			return refusal
		}
		return err
	}
	return nil
}

// promote checks a locked draft against live provider state and records it
// as its route's next revision without publishing a release, so a caller can
// promote several drafts and publish once.
func (s *Server) promote(ctx context.Context, tx pgx.Tx, current *draft, actor string) (promotion, error) {
	published, err := s.checkLockedDraft(ctx, tx, current)
	if err != nil {
		return promotion{}, err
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
	policy, _, err := loadPolicy(ctx, tx, "route-draft", current.ID, false)
	if err != nil {
		return promotion{}, err
	}
	if _, err = tx.Exec(ctx, "INSERT INTO olp.route_revisions(id,route_id,revision,slug,operations,overall_timeout_ms,max_attempts,targets,source_draft_id,activated_by,routing_policy,fidelity,behavior) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)", revisionID, routeID, revision, current.Slug, current.Operations, current.OverallTimeoutMS, current.MaxAttempts, published, current.ID, actor, policy, current.Fidelity, current.rawBehavior); err != nil {
		return promotion{}, err
	}
	if _, err = tx.Exec(ctx, "UPDATE olp.routes SET latest_revision=$2,latest_revision_id=$3,state='active',retired_at=NULL,retired_by=NULL,etag=$4 WHERE id=$1", routeID, revision, revisionID, ids.New()); err != nil {
		return promotion{}, err
	}
	if err = attachment.Promote(ctx, tx, actor, current.ID, routeID); err != nil {
		return promotion{}, err
	}
	if exposure := current.ExposeUpstreamModels; exposure != nil {
		if err = SetCatalogExposure(ctx, tx, routeID, *exposure, ids.New()); err != nil {
			return promotion{}, err
		}
	}
	etag := ids.New()
	if _, err = tx.Exec(ctx, "UPDATE olp.route_drafts SET state='validated',catalog_expose_upstream_models=NULL,targets=$2,etag=$3,based_on_revision_id=$4,updated_at=now() WHERE id=$1", current.ID, published, etag, revisionID); err != nil {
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
		return result, access.Event{
			Action:   "route.retire",
			Resource: "route",
			ID:       id,
			Before:   map[string]any{"state": state},
			After:    map[string]any{"state": "retired"},
		}, nil
	})
}

type retirable struct{ state, etag string }

func SetCatalogExposure(ctx context.Context, tx pgx.Tx, routeID string, exposeUpstreamModels bool, etag string) error {
	_, err := tx.Exec(ctx, `INSERT INTO olp.model_catalog_route_settings(route_id,expose_upstream_models,etag) VALUES($1,$2,$3) ON CONFLICT(route_id) DO UPDATE SET expose_upstream_models=excluded.expose_upstream_models,etag=excluded.etag`, routeID, exposeUpstreamModels, etag)
	return err
}
