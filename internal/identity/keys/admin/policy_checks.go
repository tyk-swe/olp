package admin

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
)

func validateKeyCIDRs(cidrs []string) error {
	if len(cidrs) > authority.MaxKeyCIDRs {
		return problem.Invalid("allowed_cidrs", "Use at most 64 CIDR ranges.")
	}
	seen := make(map[netip.Prefix]bool, len(cidrs))
	for _, value := range cidrs {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Addr().Is4In6() {
			return problem.Invalid("allowed_cidrs", "Use IPv4 or IPv6 CIDR ranges; express IPv4-mapped addresses as IPv4.")
		}
		prefix = prefix.Masked()
		if seen[prefix] {
			return problem.Invalid("allowed_cidrs", "Use unique CIDR ranges.")
		}
		seen[prefix] = true
	}
	return nil
}

func checkKeyRouteGroups(r *http.Request, q database.Queryer, names []string, projectID *string) error {
	return checkRouteGroupNames(r.Context(), q, names, projectID)
}
func checkRouteGroupNames(ctx context.Context, q database.Queryer, names []string, projectID *string) error {
	if len(names) == 0 {
		return nil
	}
	if projectID == nil {
		return problem.Invalid("allowed_route_groups", "Route groups require a project-scoped key.")
	}
	var groups authority.RouteGroups
	if err := q.QueryRow(ctx, "SELECT route_groups FROM olp.projects WHERE id=$1", *projectID).Scan(&groups); err != nil {
		return err
	}
	for _, name := range names {
		if _, ok := groups[name]; !ok {
			return problem.Invalid("allowed_route_groups", "Every referenced group must exist in the key's project.")
		}
	}
	return nil
}

func ensureRouteBudgetAccounts(ctx context.Context, tx pgx.Tx, id string, policies authority.RouteLimits) error {
	for route, policy := range policies {
		if policy.CostBudgeted() {
			if err := ledger.EnsureKeyRouteBudget(ctx, tx, id, route); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureModelBudgetAccounts(ctx context.Context, tx pgx.Tx, id string, policies authority.ModelLimits) error {
	for model, policy := range policies {
		if policy.CostBudgeted() {
			if err := ledger.EnsureKeyModelBudget(ctx, tx, id, model); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkBudgetGroup(ctx context.Context, q database.Queryer, groupID, projectID *string) error {
	if groupID == nil {
		return nil
	}
	var groupProject *string
	if err := q.QueryRow(ctx, "SELECT project_id::text FROM olp.budget_groups WHERE id=$1 AND retired_at IS NULL", *groupID).Scan(&groupProject); err != nil {
		return err
	}
	if (groupProject == nil) != (projectID == nil) || (groupProject != nil && *groupProject != *projectID) {
		return problem.Invalid("budget_group_id", "Budget group must belong to the key's project.")
	}
	return nil
}

func checkBudgetFallbackRoutes(ctx context.Context, q database.Queryer, fallbacks authority.BudgetFallbacks, projectID *string) error {
	if len(fallbacks) == 0 {
		return nil
	}
	var slugs []string
	seen := make(map[string]bool)
	for _, routes := range fallbacks {
		for _, slug := range routes {
			if !seen[slug] {
				seen[slug] = true
				slugs = append(slugs, slug)
			}
		}
	}
	slices.Sort(slugs)
	if err := projects.ValidateRouteReferences(ctx, q, slugs, projectID); err != nil {
		if _, ok := errors.AsType[*problem.Problem](err); ok {
			return problem.Invalid("budget_fallbacks", "Budget fallback routes must belong to the key's project.")
		}
		return err
	}
	rows, err := q.Query(ctx, "SELECT slug FROM olp.routes WHERE project_id IS NOT DISTINCT FROM $1::uuid AND (slug=ANY($2::text[]) OR slug LIKE '%/*')", projectID, slugs)
	if err != nil {
		return err
	}
	defer rows.Close()
	exact := make(map[string]bool, len(slugs))
	var prefixes []string
	for rows.Next() {
		var routeSlug string
		if err := rows.Scan(&routeSlug); err != nil {
			return err
		}
		if prefix, ok := ids.WildcardRoutePrefix(routeSlug); ok {
			prefixes = append(prefixes, prefix)
		} else {
			exact[routeSlug] = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, slug := range slugs {
		if exact[slug] {
			continue
		}
		matched := false
		for _, prefix := range prefixes {
			if suffix, ok := strings.CutPrefix(slug, prefix); ok && ids.ValidWildcardModelSuffix(suffix) {
				matched = true
				break
			}
		}
		if !matched {
			return problem.Invalid("budget_fallbacks", "Every fallback route must exist in the key's project.")
		}
	}
	return nil
}
