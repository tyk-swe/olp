package simulate

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
)

func (s *Server) inspectionKey(r *http.Request, q database.Queryer, principal authz.Principal, selected *string, route routing.Route) (keyauthority.Authority, error) {
	if selected == nil {
		key := keyauthority.Authority{ProjectID: route.ProjectID}
		err := q.QueryRow(r.Context(), `SELECT p.budget_policy,p.organization_id::text,o.budget_policy,
COALESCE(p.attribution_budgets,'{}'::jsonb),COALESCE(p.attribution_policy,'{}'::jsonb),i.budget_policy
FROM olp.installation i LEFT JOIN olp.projects p ON p.id=$1::uuid
LEFT JOIN olp.organizations o ON o.id=p.organization_id WHERE i.singleton`, route.ProjectID).Scan(
			&key.ProjectBudget, &key.OrganizationID, &key.OrganizationBudget,
			&key.ProjectAttributionBudgets, &key.ProjectAttributionPolicy, &key.InstallationBudget)
		return key, err
	}
	id, err := ids.Parse(*selected)
	if err != nil {
		return keyauthority.Authority{}, problem.Invalid("api_key_id", "Use an API key identifier.")
	}
	authority := keyauthority.Authority{ID: id}
	var raw []byte
	var groups keyauthority.RouteGroups
	var templates keyauthority.LimitTemplates
	if err := q.QueryRow(r.Context(), `SELECT k.policy,k.expires_at,k.revoked_at,k.paused_at,k.project_id::text,
COALESCE(p.route_groups,'{}'::jsonb),COALESCE(p.limit_templates,'{}'::jsonb),
k.budget_group_id::text,g.limit_template,g.requests_per_minute,g.tokens_per_minute,g.max_concurrency,
g.daily_cost_limit::text,g.weekly_cost_limit::text,g.monthly_cost_limit::text,COALESCE(g.cost_basis,'cost'),
p.end_user_policy,COALESCE(p.attribution_policy,'{}'::jsonb),p.budget_policy,COALESCE(p.attribution_budgets,'{}'::jsonb),
p.organization_id::text,o.budget_policy,(SELECT budget_policy FROM olp.installation WHERE singleton)
FROM olp.api_keys k LEFT JOIN olp.budget_groups g ON g.id=k.budget_group_id
LEFT JOIN olp.projects p ON p.id=k.project_id LEFT JOIN olp.organizations o ON o.id=p.organization_id
WHERE k.id=$1`, id).Scan(&raw, &authority.ExpiresAt, &authority.RevokedAt, &authority.PausedAt, &authority.ProjectID,
		&groups, &templates, &authority.BudgetGroup.ID, &authority.BudgetGroup.LimitTemplate, &authority.BudgetGroup.Limits.RequestsPerMinute,
		&authority.BudgetGroup.Limits.TokensPerMinute, &authority.BudgetGroup.Limits.MaxConcurrency, &authority.BudgetGroup.Limits.DailyCostLimit,
		&authority.BudgetGroup.Limits.WeeklyCostLimit, &authority.BudgetGroup.Limits.MonthlyCostLimit, &authority.BudgetGroup.Limits.CostBasis,
		&authority.ProjectEndUserPolicy, &authority.ProjectAttributionPolicy, &authority.ProjectBudget,
		&authority.ProjectAttributionBudgets, &authority.OrganizationID, &authority.OrganizationBudget, &authority.InstallationBudget); err != nil {
		return keyauthority.Authority{}, err
	}
	if err := principal.Project(authority.ProjectID, authz.View); err != nil {
		return keyauthority.Authority{}, err
	}
	if !routes.SameProject(authority.ProjectID, route.ProjectID) {
		return keyauthority.Authority{}, problem.Invalid("api_key_id", "The API key and route must belong to the same project.")
	}
	if err := json.Unmarshal(raw, &authority.Policy); err != nil {
		return keyauthority.Authority{}, err
	}
	authority.Policy = authority.Policy.InRegion(s.config.Region)
	if err := authority.BindRouteGroups(groups); err != nil {
		return keyauthority.Authority{}, err
	}
	if authority.RevokedAt == nil {
		if err := authority.BindLimitTemplates(templates); err != nil {
			return keyauthority.Authority{}, err
		}
	}
	return authority, nil
}

func (m *simulation) permitted(route routing.Route) bool {
	if m.key.ID == "" {
		return routes.SameProject(m.named.ProjectID, route.ProjectID)
	}
	return m.key.Allows("inference", route.Slug, route.ProjectID, m.now)
}

func (m *simulation) keyReason(route routing.Route) string {
	if m.permitted(route) {
		return ""
	}
	if allowed := m.key.RouteAllowlist(); allowed != nil && !slices.Contains(allowed, route.Slug) {
		return "route_not_allowed_for_key"
	}
	return "api_key_not_authorized"
}
