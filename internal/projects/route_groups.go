package projects

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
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
	var groups authority.RouteGroups
	return s.readProjectPolicyColumn(r, p, "route_groups", "groups", &groups)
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
	return UpdateProjectPolicy(s.access, r, id, "project.route_groups.update",
		func(tx pgx.Tx, cur Policies) (Policies, error) {
			for _, routes := range input.Groups {
				if err := ValidateRouteReferences(r.Context(), tx, routes, &id); err != nil {
					return Policies{}, err
				}
			}
			cur.RouteGroups = input.Groups
			return cur, nil
		},
		detailPolicyReply("groups", input.Groups),
	)
}
