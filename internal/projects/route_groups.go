package projects

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/release"
)

func ValidateRouteReferences(ctx context.Context, q database.Queryer, routes []string, projectID *string) error {
	if len(routes) == 0 {
		return nil
	}
	var mismatched bool
	if err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM (SELECT slug,project_id FROM olp.routes UNION ALL SELECT slug,project_id FROM olp.code_routes) r WHERE slug=ANY($1::text[]) AND project_id IS DISTINCT FROM $2::uuid)", routes, projectID).Scan(&mismatched); err != nil {
		return err
	}
	if mismatched {
		return problem.Invalid("allowed_routes", "Allowed routes must belong to the key's project.")
	}
	return nil
}

func (s *Server) projectRouteGroups(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = p.Project(&id, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var groups authority.RouteGroups
	var etag string
	if err = s.access.Pool.QueryRow(r.Context(), "SELECT route_groups,etag::text FROM olp.projects WHERE id=$1", id).Scan(&groups, &etag); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(map[string]any{"groups": groups, "etag": etag}, etag), nil
}

func (s *Server) putProjectRouteGroups(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input struct {
		Groups authority.RouteGroups `json:"groups"`
	}
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	if input.Groups == nil {
		return httpkit.Reply{}, problem.Invalid("groups", "Provide the group map; an empty object removes all groups.")
	}
	if err = input.Groups.Validate(); err != nil {
		return httpkit.Reply{}, err
	}
	type lockedPolicies struct {
		policies Policies
		etag     string
	}
	return access.Transact(s.access, r, access.Row("projects", id).Authority(), func(tx pgx.Tx, p authz.Principal) (lockedPolicies, error) {
		if err := p.Project(&id, authz.Change); err != nil {
			return lockedPolicies{}, err
		}
		current, etag, err := ReadPolicies(r.Context(), tx, id)
		return lockedPolicies{policies: current, etag: etag}, err
	}, func(tx pgx.Tx, _ authz.Principal, locked lockedPolicies) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, locked.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		for _, routes := range input.Groups {
			if err := ValidateRouteReferences(r.Context(), tx, routes, &id); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		etag, err := WritePolicies(r.Context(), tx, id, Policies{EndUser: locked.policies.EndUser, Attribution: locked.policies.Attribution, RouteGroups: input.Groups, Budget: locked.policies.Budget, Templates: locked.policies.Templates, AttributionBudgets: locked.policies.AttributionBudgets})
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(map[string]any{"groups": input.Groups, "etag": etag}, etag), access.Event{Action: "project.route_groups.update", Resource: "project", ID: id}, nil
	})
}
