package budgets

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
)

type BudgetTarget struct {
	Kind          string `json:"kind"`
	ID            string `json:"id,omitempty"`
	Route         string `json:"route,omitempty"`
	EndUserDigest string `json:"end_user_digest,omitempty"`
	Label         string `json:"label,omitempty"`
	Value         string `json:"value,omitempty"`
}

func (t BudgetTarget) normalized() (BudgetTarget, error) {
	if !limits.ValidBudgetBoundary(t.Kind) {
		return BudgetTarget{}, problem.Invalid("target.kind", "Choose a supported budget boundary.")
	}
	normalized := t
	if t.Kind != "installation" {
		id, err := ids.Parse(t.ID)
		if err != nil {
			return BudgetTarget{}, problem.Invalid("target.id", "A resource UUID is required.")
		}
		normalized.ID = id
	} else if t.ID != "" {
		return BudgetTarget{}, problem.Invalid("target.id", "Installation targets have no resource ID.")
	}
	if (t.Kind == "key_route" && !ids.ValidRouteSlug(t.Route)) || (t.Kind != "key_route" && t.Route != "") {
		return BudgetTarget{}, problem.Invalid("target.route", "Supply a route only for a key-route budget.")
	}
	identified := t.Kind == "key_end_user" || t.Kind == "project_end_user"
	if (identified && !attribution.ValidEndUserDigest(t.EndUserDigest)) || (!identified && t.EndUserDigest != "") {
		return BudgetTarget{}, problem.Invalid("target.end_user_digest", "Supply a digest only for an end-user budget.")
	}
	if t.Kind == "attribution" {
		if !attribution.ValidKey(t.Label) || !attribution.ValidValue(t.Value) {
			return BudgetTarget{}, problem.Invalid("target", "Supply a valid attribution label and value.")
		}
	} else if t.Label != "" || t.Value != "" {
		return BudgetTarget{}, problem.Invalid("target", "Labels belong only to attribution budgets.")
	}
	return normalized, nil
}

func costs(l keyauthority.AdmissionLimits) *keyauthority.BudgetPolicy {
	return &keyauthority.BudgetPolicy{DailyCostLimit: l.DailyCostLimit, WeeklyCostLimit: l.WeeklyCostLimit, MonthlyCostLimit: l.MonthlyCostLimit}
}

func (a *API) target(r *http.Request, tx pgx.Tx, p authz.Principal, t BudgetTarget) (string, *string, *keyauthority.BudgetPolicy, error) {
	ctx := r.Context()
	if t.Kind == "installation" {
		if err := p.Authorize(authz.Settings); err != nil {
			return "", nil, nil, err
		}
		var policy *keyauthority.BudgetPolicy
		err := tx.QueryRow(ctx, "SELECT budget_policy FROM olp.installation WHERE singleton").Scan(&policy)
		return limits.AggregateBudgetID("installation", a.installation), nil, policy, err
	}
	if t.Kind == "organization" {
		if err := p.Authorize(authz.ManageOrganization); err != nil {
			return "", nil, nil, err
		}
		if err := p.Organization(t.ID, authz.Change); err != nil {
			return "", nil, nil, err
		}
		var policy *keyauthority.BudgetPolicy
		err := tx.QueryRow(ctx, "SELECT budget_policy FROM olp.organizations WHERE id=$1", t.ID).Scan(&policy)
		return limits.AggregateBudgetID("organization", t.ID), nil, policy, err
	}
	if err := p.Authorize(authz.Keys); err != nil {
		return "", nil, nil, err
	}
	switch t.Kind {
	case "project", "project_end_user", "attribution":
		return projectBudgetTarget(ctx, tx, p, t)
	case "budget_group":
		return budgetGroupTarget(ctx, tx, p, t)
	default:
		return keyBudgetTarget(ctx, tx, p, t)
	}
}

func projectBudgetTarget(ctx context.Context, tx pgx.Tx, p authz.Principal, t BudgetTarget) (string, *string, *keyauthority.BudgetPolicy, error) {
	project := &t.ID
	if err := p.Project(project, authz.Change); err != nil {
		return "", nil, nil, err
	}
	var policy *keyauthority.BudgetPolicy
	var endUser *keyauthority.EndUserPolicy
	var templates keyauthority.LimitTemplates
	var labels keyauthority.AttributionBudgets
	if err := tx.QueryRow(ctx, "SELECT budget_policy,end_user_policy,limit_templates,attribution_budgets FROM olp.projects WHERE id=$1", t.ID).Scan(&policy, &endUser, &templates, &labels); err != nil {
		return "", nil, nil, err
	}
	switch t.Kind {
	case "project":
		return limits.AggregateBudgetID("project", t.ID), project, policy, nil
	case "attribution":
		v := labels[t.Label][t.Value]
		return limits.AttributionBudgetID(t.ID, t.Label, t.Value), project, &v, nil
	default:
		var template *string
		var custom keyauthority.AdmissionLimits
		var blocked bool
		err := tx.QueryRow(ctx, "SELECT limit_template,limits,blocked FROM olp.project_end_users WHERE project_id=$1 AND end_user_digest=$2", t.ID, t.EndUserDigest).Scan(&template, &custom, &blocked)
		if err == nil {
			entry, compileErr := keyauthority.CompileProjectEndUserEntry(templates, template, custom, blocked)
			if compileErr != nil {
				return "", nil, nil, compileErr
			}
			if entry.HasLimits {
				return limits.EndUserProjectID(t.ID, t.EndUserDigest), project, costs(entry.Limits), nil
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return "", nil, nil, err
		}
		resolved, err := templates.EndUser(endUser)
		if err != nil {
			return "", nil, nil, err
		}
		return limits.EndUserProjectID(t.ID, t.EndUserDigest), project, costs(resolved.Limits(t.EndUserDigest)), nil
	}
}

func budgetGroupTarget(ctx context.Context, tx pgx.Tx, p authz.Principal, t BudgetTarget) (string, *string, *keyauthority.BudgetPolicy, error) {
	var project *string
	var l keyauthority.AdmissionLimits
	if err := tx.QueryRow(ctx, "SELECT project_id::text,effective_limits FROM olp.budget_groups_with_limits WHERE id=$1", t.ID).Scan(&project, &l); err != nil {
		return "", nil, nil, err
	}
	if err := p.Project(project, authz.Change); err != nil {
		return "", nil, nil, err
	}
	return t.ID, project, costs(l), nil
}

func keyBudgetTarget(ctx context.Context, tx pgx.Tx, p authz.Principal, t BudgetTarget) (string, *string, *keyauthority.BudgetPolicy, error) {
	var authority keyauthority.Authority
	var templates keyauthority.LimitTemplates
	if err := tx.QueryRow(ctx, `SELECT k.project_id::text,k.policy,COALESCE(p.limit_templates,'{}'::jsonb) FROM olp.api_keys k LEFT JOIN olp.projects p ON p.id=k.project_id WHERE k.id=$1 AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>now())`, t.ID).Scan(&authority.ProjectID, &authority.Policy, &templates); err != nil {
		return "", nil, nil, err
	}
	if err := p.Project(authority.ProjectID, authz.Change); err != nil {
		return "", nil, nil, err
	}
	if err := authority.BindLimitTemplates(templates); err != nil {
		return "", nil, nil, err
	}
	switch t.Kind {
	case "api_key":
		return t.ID, authority.ProjectID, costs(authority.Policy.AdmissionLimits()), nil
	case "key_route":
		return limits.KeyRouteBudgetID(t.ID, t.Route), authority.ProjectID, costs(authority.Policy.RouteLimits[t.Route]), nil
	default:
		return limits.EndUserKeyID(t.ID, t.EndUserDigest), authority.ProjectID, costs(authority.Policy.EndUserPolicy.Limits(t.EndUserDigest)), nil
	}
}
