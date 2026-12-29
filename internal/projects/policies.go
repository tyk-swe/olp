package projects

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
)

type Policies struct {
	EndUser            *authority.EndUserPolicy
	Attribution        *attribution.Policy
	RouteGroups        authority.RouteGroups
	Budget             *authority.BudgetPolicy
	Templates          authority.LimitTemplates
	AttributionBudgets authority.AttributionBudgets
	SelfServiceKeys    *authority.SelfServiceKeysPolicy
}

const policyColumns = "end_user_policy,attribution_policy,route_groups,budget_policy,limit_templates,attribution_budgets,self_service_keys_policy"

func (p *Policies) targets() []any {
	return []any{&p.EndUser, &p.Attribution, &p.RouteGroups, &p.Budget, &p.Templates, &p.AttributionBudgets, &p.SelfServiceKeys}
}

func ReadPolicies(ctx context.Context, tx pgx.Tx, id string) (Policies, string, error) {
	var current Policies
	var etag string
	err := tx.QueryRow(ctx, "SELECT "+policyColumns+",etag::text FROM olp.projects WHERE id=$1 FOR UPDATE", id).Scan(append(current.targets(), &etag)...)
	return current, etag, err
}

type LockedPolicies struct {
	Policies
	ETag string
}

func LockPolicies(r *http.Request, id string) func(pgx.Tx, authz.Principal) (LockedPolicies, error) {
	return func(tx pgx.Tx, p authz.Principal) (LockedPolicies, error) {
		if err := p.Project(&id, authz.Change); err != nil {
			return LockedPolicies{}, err
		}
		current, etag, err := ReadPolicies(r.Context(), tx, id)
		if err != nil {
			return LockedPolicies{}, err
		}
		return LockedPolicies{Policies: current, ETag: etag}, nil
	}
}

func WritePolicies(ctx context.Context, tx pgx.Tx, id string, desired Policies) (string, error) {
	current, _, err := ReadPolicies(ctx, tx, id)
	if err != nil {
		return "", err
	}
	endUser, err := json.Marshal(desired.EndUser)
	if err != nil {
		return "", err
	}
	labels, err := json.Marshal(desired.Attribution)
	if err != nil {
		return "", err
	}
	budget, err := json.Marshal(desired.Budget)
	if err != nil {
		return "", err
	}
	if desired.Budget.Limited() {
		if err := ledger.EnsureAggregateBudget(ctx, tx, "project", id); err != nil {
			return "", err
		}
	}
	projAccountID := limits.AggregateBudgetID("project", id)
	hadProjTotal := current.Budget != nil && current.Budget.TotalCostLimit != nil
	hasProjTotal := desired.Budget != nil && desired.Budget.TotalCostLimit != nil
	if !hadProjTotal && hasProjTotal {
		if err := ledger.AnchorAggregateTotal(ctx, tx, projAccountID, true); err != nil {
			return "", err
		}
	} else if hadProjTotal && !hasProjTotal {
		if err := ledger.AnchorAggregateTotal(ctx, tx, projAccountID, false); err != nil {
			return "", err
		}
	}
	if err := ensureAttributionBudgetAccounts(ctx, tx, id, current.AttributionBudgets, desired.AttributionBudgets); err != nil {
		return "", err
	}
	routeGroups, err := desired.RouteGroups.JSON()
	if err != nil {
		return "", err
	}
	templates, err := desired.Templates.JSON()
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(current.EndUser, desired.EndUser) || !reflect.DeepEqual(current.Templates, desired.Templates) {
		if err := anchorProjectTotalPolicies(ctx, tx, id, endUser, templates); err != nil {
			return "", err
		}
	}
	attributionBudgets, err := desired.AttributionBudgets.JSON()
	if err != nil {
		return "", err
	}
	selfServiceKeys, err := json.Marshal(desired.SelfServiceKeys)
	if err != nil {
		return "", err
	}
	etag := ids.New()
	_, writeErr := tx.Exec(ctx, `UPDATE olp.projects SET end_user_policy=NULLIF($2::jsonb,'null'::jsonb),etag=$3,updated_at=now(),attribution_policy=NULLIF($4::jsonb,'null'::jsonb),route_groups=$5::jsonb,budget_policy=NULLIF($6::jsonb,'null'::jsonb),limit_templates=$7::jsonb,attribution_budgets=$8::jsonb,self_service_keys_policy=NULLIF($9::jsonb,'null'::jsonb) WHERE id=$1`, id, endUser, etag, labels, routeGroups, budget, templates, attributionBudgets, selfServiceKeys)
	return etag, writeErr
}

type PolicyImport struct {
	ProjectID          string
	EndUserDefaults    *authority.AdmissionLimits
	EndUserTemplate    *string
	Attribution        *attribution.Policy
	RouteGroups        authority.RouteGroups
	Budget             *authority.BudgetPolicy
	Templates          *authority.LimitTemplates
	AttributionBudgets authority.AttributionBudgets
}

func (desired PolicyImport) policies(current Policies) Policies {
	templates := current.Templates
	if desired.Templates != nil {
		templates = *desired.Templates
	}
	return Policies{EndUser: ImportedEndUserPolicy(current.EndUser, desired.EndUserDefaults, desired.EndUserTemplate), Attribution: desired.Attribution, RouteGroups: desired.RouteGroups, Budget: desired.Budget, Templates: templates, AttributionBudgets: desired.AttributionBudgets, SelfServiceKeys: current.SelfServiceKeys}
}

func ImportedEndUserPolicy(existing *authority.EndUserPolicy, defaults *authority.AdmissionLimits, template *string) *authority.EndUserPolicy {
	if defaults == nil && template == nil && (existing == nil || len(existing.Overrides)+len(existing.Blocked) == 0) {
		return nil
	}
	values := authority.AdmissionLimits{}
	if defaults != nil {
		values = *defaults
	}
	if existing == nil {
		return &authority.EndUserPolicy{LimitTemplate: template, Defaults: values}
	}
	return &authority.EndUserPolicy{LimitTemplate: template, Defaults: values, Overrides: existing.Overrides, Blocked: existing.Blocked}
}

func (desired PolicyImport) Changes(current Policies) bool {
	return !current.equal(desired.policies(current))
}

func (current Policies) equal(desired Policies) bool {
	return current.AttributionBudgets.Equal(desired.AttributionBudgets) && reflect.DeepEqual(current.Templates, desired.Templates) && reflect.DeepEqual(current.EndUser, desired.EndUser) && equalAttributionPolicy(current.Attribution, desired.Attribution) && current.RouteGroups.Equal(desired.RouteGroups) && reflect.DeepEqual(current.Budget, desired.Budget) && reflect.DeepEqual(current.SelfServiceKeys, desired.SelfServiceKeys)
}

func ApplyPolicies(ctx context.Context, tx pgx.Tx, principal authz.Principal, changes []PolicyImport) (bool, error) {
	anyChanged := false
	for _, change := range changes {
		current, _, err := ReadPolicies(ctx, tx, change.ProjectID)
		if err != nil {
			return false, err
		}
		desired := change.policies(current)
		if current.equal(desired) {
			continue
		}
		if err := principal.Authorize(authz.Keys); err != nil {
			return false, err
		}
		if _, err := WritePolicies(ctx, tx, change.ProjectID, desired); err != nil {
			return false, err
		}
		anyChanged = true
	}
	return anyChanged, nil
}

func equalAttributionPolicy(current, desired *attribution.Policy) bool {
	if current == nil || desired == nil {
		return current == desired
	}
	return slices.Equal(current.Required, desired.Required) && maps.Equal(current.Defaults, desired.Defaults)
}

func ensureAttributionBudgetAccounts(ctx context.Context, tx pgx.Tx, project string, current, desired authority.AttributionBudgets) error {
	for key, values := range desired {
		for value, policy := range values {
			if err := ledger.EnsureAttributionBudget(ctx, tx, project, key, value); err != nil {
				return err
			}
			prev := current[key][value]
			accountID := limits.AttributionBudgetID(project, key, value)
			if prev.TotalCostLimit == nil && policy.TotalCostLimit != nil {
				if err := ledger.AnchorAggregateTotal(ctx, tx, accountID, true); err != nil {
					return err
				}
			} else if prev.TotalCostLimit != nil && policy.TotalCostLimit == nil {
				if err := ledger.AnchorAggregateTotal(ctx, tx, accountID, false); err != nil {
					return err
				}
			}
		}
	}
	for key, values := range current {
		for value, prev := range values {
			if prev.TotalCostLimit != nil {
				if _, ok := desired[key][value]; !ok {
					if err := ledger.AnchorAggregateTotal(ctx, tx, limits.AttributionBudgetID(project, key, value), false); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// An individual tier or override may activate a total while other members
// already have one. Retain each continuing member's window and calendar spend.
func anchorProjectTotalPolicies(ctx context.Context, tx pgx.Tx, projectID string, endUser, templates []byte) error {
	_, err := tx.Exec(ctx, `WITH changed AS (
        SELECT a.id,
          olp.end_user_limits(CASE WHEN k.id IS NULL THEN p.end_user_policy ELSE k.policy->'end_user_policy' END,
            a.end_user_digest,p.limit_templates,u.limit_template,u.limits)->>'total_cost_limit' IS NOT NULL AS had_total,
          olp.end_user_limits(CASE WHEN k.id IS NULL THEN $2::jsonb ELSE k.policy->'end_user_policy' END,
            a.end_user_digest,$3::jsonb,u.limit_template,u.limits)->>'total_cost_limit' IS NOT NULL AS has_total
        FROM olp.end_user_accounts a
        LEFT JOIN olp.api_keys k ON k.id=a.api_key_id
        JOIN olp.projects p ON p.id=COALESCE(a.project_id,k.project_id)
        LEFT JOIN olp.project_end_users u ON u.project_id=a.project_id AND u.end_user_digest=a.end_user_digest
        WHERE p.id=$1
    )
    UPDATE olp.end_user_accounts a SET total_anchor_at=CASE WHEN c.has_total THEN now() END
    FROM changed c WHERE c.id=a.id AND c.had_total<>c.has_total`, projectID, endUser, templates)
	if err != nil {
		return err
	}
	// An inline total remains active regardless of template changes.
	_, err = tx.Exec(ctx, `UPDATE olp.budget_groups g
      SET total_anchor_at=CASE WHEN $2::jsonb->g.limit_template->>'total_cost_limit' IS NOT NULL THEN now() END
      FROM olp.projects p WHERE p.id=$1 AND g.project_id=p.id AND g.retired_at IS NULL
      AND g.limit_template IS NOT NULL AND g.total_cost_limit IS NULL
      AND (p.limit_templates->g.limit_template->>'total_cost_limit' IS NULL)
        <> ($2::jsonb->g.limit_template->>'total_cost_limit' IS NULL)`, projectID, templates)
	return err
}
