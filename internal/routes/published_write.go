package routes

import (
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/release"
)

const (
	maxBatchRoutes             = 100
	conflictPolicyFail         = "fail"
	conflictPolicySkipExisting = "skip_existing"
)

// BatchCreateInput is the request body for POST /api/v1/routes/batch.
type BatchCreateInput struct {
	Routes         []DraftInput `json:"routes"`
	ConflictPolicy string       `json:"conflict_policy,omitempty"`
}

// BatchSkippedRoute describes a route slug skipped during batch publication.
type BatchSkippedRoute struct {
	Slug   string `json:"slug"`
	Reason string `json:"reason"`
}

type batchCreateRoutesReply struct {
	Created           []routeView         `json:"created"`
	Skipped           []BatchSkippedRoute `json:"skipped"`
	RuntimeGeneration *release.Published  `json:"runtime_generation"`
}

// Published writes use the same draft validation and promotion as the console,
// inside one conditional transaction. Independent console drafts are untouched.
func (s *Server) createRoute(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return s.writePublished(r, "")
}

func (s *Server) createRoutesBatch(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input BatchCreateInput
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	policy, err := validateBatchInput(input)
	if err != nil {
		return httpkit.Reply{}, err
	}
	a := s.Access
	return access.Mutate(a, r, batchPublishedPlan(input.Routes), input, func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		checkedGlobal := false
		checkedProjects := make(map[string]struct{}, len(input.Routes))
		for _, route := range input.Routes {
			if route.ProjectID == nil {
				if checkedGlobal {
					continue
				}
				checkedGlobal = true
			} else {
				if _, ok := checkedProjects[*route.ProjectID]; ok {
					continue
				}
				checkedProjects[*route.ProjectID] = struct{}{}
			}
			if err := a.RequireProject(r.Context(), tx, p, route.ProjectID); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		slugs := make([]string, len(input.Routes))
		for i, route := range input.Routes {
			slugs[i] = route.Slug
		}
		existing := make(map[string]bool)
		rows, err := tx.Query(r.Context(), "SELECT slug FROM olp.routes WHERE slug = ANY($1::text[])", slugs)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		for rows.Next() {
			var slug string
			if err := rows.Scan(&slug); err != nil {
				rows.Close()
				return httpkit.Reply{}, access.Event{}, err
			}
			existing[slug] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return httpkit.Reply{}, access.Event{}, err
		}
		rows.Close()

		type preparedItem struct {
			input   DraftInput
			content DraftContent
		}
		prepared := make([]preparedItem, 0, len(input.Routes))
		skipped := make([]BatchSkippedRoute, 0)
		for _, route := range input.Routes {
			if existing[route.Slug] {
				if policy == conflictPolicySkipExisting {
					skipped = append(skipped, BatchSkippedRoute{Slug: route.Slug, Reason: "route_exists"})
					continue
				}
				return httpkit.Reply{}, access.Event{}, problem.Fail(409, "route_exists", "Route slug "+route.Slug+" already exists. Import the existing route or choose skip_existing.")
			}
			content, err := PrepareDraft(r.Context(), tx, route, route.ProjectID, nil, nil)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			prepared = append(prepared, preparedItem{input: route, content: content})
		}

		promotedIDs := make([]string, 0, len(prepared))
		for _, item := range prepared {
			draftID, draftETag := ids.New(), ids.New()
			if err := StageDraft(r.Context(), tx, NewDraft{ID: draftID, CreatedBy: p.UserID(), ProjectID: item.input.ProjectID}, draftETag, item.content); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			current, err := loadDraft(r.Context(), tx, draftID, false)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			promoted, err := s.promote(r.Context(), tx, current, p.UserID())
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			if err := access.AuditForProject(r.Context(), tx, r, p.Actor(), "route.create", "route", promoted.routeID, "success", item.input.ProjectID); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			promotedIDs = append(promotedIDs, promoted.routeID)
		}

		var generation *release.Published
		if len(promotedIDs) > 0 {
			published, err := release.Publish(r.Context(), tx, p.UserID())
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			generation = &published
		}

		created := make([]routeView, 0, len(promotedIDs))
		for _, routeID := range promotedIDs {
			row, err := scanRoute(tx.QueryRow(r.Context(), "SELECT "+routeColumns+routeFrom+" WHERE r.id=$1", routeID))
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			body, err := s.routeJSON(r.Context(), tx, row)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			created = append(created, body)
		}

		reply := httpkit.Reply{
			Status: http.StatusCreated,
			Body: batchCreateRoutesReply{
				Created:           created,
				Skipped:           skipped,
				RuntimeGeneration: generation,
			},
		}
		return reply, access.Event{}, nil
	})
}

func validateBatchInput(input BatchCreateInput) (string, error) {
	if len(input.Routes) == 0 {
		return "", problem.Invalid("routes", "Provide at least 1 route to publish.")
	}
	if len(input.Routes) > maxBatchRoutes {
		return "", problem.Invalid("routes", "Provide at most "+strconv.Itoa(maxBatchRoutes)+" routes per batch request.")
	}
	policy := input.ConflictPolicy
	if policy == "" {
		policy = conflictPolicyFail
	}
	if policy != conflictPolicyFail && policy != conflictPolicySkipExisting {
		return "", problem.Invalid("conflict_policy", "Use fail or skip_existing.")
	}
	seen := make(map[string]struct{}, len(input.Routes))
	for i, route := range input.Routes {
		if _, dup := seen[route.Slug]; dup {
			return "", problem.Invalid("routes."+strconv.Itoa(i)+".slug", "Each route in a batch must have a unique slug.")
		}
		seen[route.Slug] = struct{}{}
	}
	return policy, nil
}

func batchPublishedPlan(inputs []DraftInput) access.WritePlan {
	var plan access.WritePlan
	for _, input := range inputs {
		plan = plan.And(access.Create("routes", nil, input.Slug).InProject(input.ProjectID))
	}
	return plan.Publish()
}

func (s *Server) updateRoute(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "route_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.writePublished(r, id)
}

func (s *Server) writePublished(r *http.Request, id string) (httpkit.Reply, error) {
	var input DraftInput
	if err := httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	a := s.Access
	return access.Mutate(a, r, publishedPlan(id, input).Publish(), input, func(tx pgx.Tx, p authz.Principal) (*routeRow, error) {
		if id == "" {
			return nil, a.RequireProject(r.Context(), tx, p, input.ProjectID)
		}
		previous, err := scanRoute(tx.QueryRow(r.Context(), "SELECT "+routeColumns+routeFrom+" WHERE r.id=$1 FOR UPDATE OF r", id))
		if err != nil {
			return nil, err
		}
		return previous, p.Project(previous.ProjectID, authz.Change)
	}, func(tx pgx.Tx, p authz.Principal, previous *routeRow) (httpkit.Reply, access.Event, error) {
		content, err := publishedContent(r, tx, input, previous)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		draftID, draftETag := ids.New(), ids.New()
		project := input.ProjectID
		if previous != nil {
			project = previous.ProjectID
		}
		if err = StageDraft(r.Context(), tx, NewDraft{ID: draftID, CreatedBy: p.UserID(), ProjectID: project}, draftETag, content); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if previous != nil {
			if err = StageDraftPolicy(r.Context(), tx, draftID, draftETag, p.UserID(), policyOrDefault(previous.Latest.Policy)); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		current, err := loadDraft(r.Context(), tx, draftID, false)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		promoted, err := s.promote(r.Context(), tx, current, p.UserID())
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = release.Publish(r.Context(), tx, p.UserID()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		action := "route.update"
		if previous == nil {
			action = "route.create"
		}
		row, err := scanRoute(tx.QueryRow(r.Context(), "SELECT "+routeColumns+routeFrom+" WHERE r.id=$1", promoted.routeID))
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		body, err := s.routeJSON(r.Context(), tx, row)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply := httpkit.Detail(body, row.ETag)
		if previous == nil {
			reply.Status, reply.Location = http.StatusCreated, "/api/v1/routes/"+row.ID
		}
		return reply, access.Event{Action: action, Resource: "route", ID: promoted.routeID}, nil
	})
}

func publishedPlan(id string, input DraftInput) access.WritePlan {
	if id == "" {
		return access.Create("routes", nil, input.Slug).InProject(input.ProjectID)
	}
	return access.ProjectRow("routes", id)
}

func publishedContent(r *http.Request, tx pgx.Tx, input DraftInput, previous *routeRow) (DraftContent, error) {
	if previous == nil {
		var exists bool
		if err := tx.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM olp.routes WHERE slug=$1)", input.Slug).Scan(&exists); err != nil {
			return DraftContent{}, err
		}
		if exists {
			return DraftContent{}, problem.Fail(409, "route_exists", "Import the existing route before changing its published configuration.")
		}
		return PrepareDraft(r.Context(), tx, input, input.ProjectID, nil, nil)
	}
	if err := httpkit.Match(r, previous.ETag); err != nil {
		return DraftContent{}, err
	}
	if previous.State != "active" {
		return DraftContent{}, problem.Fail(409, "route_retired", "Import or restore retired routes explicitly before publishing a replacement.")
	}
	if input.Slug != previous.Slug {
		return DraftContent{}, problem.Invalid("slug", "A published route's slug is immutable.")
	}
	if input.ProjectID != nil && !SameProject(input.ProjectID, previous.ProjectID) {
		return DraftContent{}, problem.Invalid("project_id", "A published route's project is immutable.")
	}
	if input.Fidelity == nil {
		input.Fidelity = previous.Latest.Fidelity
	}
	return PrepareDraft(r.Context(), tx, input, previous.ProjectID, previous.Latest.Targets, nil)
}
