package budgets

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/settings"
	"github.com/tyk-swe/olp/internal/release"
)

func (a *API) projectBudget(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.readAggregateBudget(r, p, true)
}

func (a *API) installationBudget(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.readAggregateBudget(r, p, false)
}

func (a *API) putProjectBudget(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.writeAggregateBudget(r, p, true)
}

func (a *API) putInstallationBudget(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.writeAggregateBudget(r, p, false)
}

// Table names are selected internally, never supplied by the request.
func (a *API) budgetBoundary(r *http.Request, p authz.Principal, project, change bool) (id, table, etagColumn, level string, err error) {
	id, table, etagColumn, level = a.installation, "olp.installation", "budget_etag", "installation"
	if r.PathValue("organization_id") != "" {
		table, etagColumn, level = "olp.organizations", "etag", "organization"
		id, err = httpkit.IDParam(r, "organization_id")
		if err != nil {
			return
		}
		need := authz.View
		if change {
			need = authz.Change
		}
		err = p.Organization(id, need)
		return
	}
	if !project {
		return
	}
	table, etagColumn, level = "olp.projects", "etag", "project"
	id, err = httpkit.IDParam(r, "project_id")
	if err != nil {
		return
	}
	need := authz.View
	if change {
		need = authz.Change
	}
	err = p.Project(&id, need)
	return
}

func (a *API) readAggregateBudget(r *http.Request, p authz.Principal, project bool) (httpkit.Reply, error) {
	id, table, column, level, err := a.budgetBoundary(r, p, project, false)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var policy, usage json.RawMessage
	var etag string
	err = a.server.Pool.QueryRow(r.Context(), "SELECT COALESCE(budget_policy,'null'::jsonb),"+column+"::text,"+aggregateReportSQL(level)+" FROM "+table+" p WHERE id=$1", id).Scan(&policy, &etag, &usage)
	return httpkit.Detail(map[string]any{"policy": policy, "etag": etag, "usage": usage, "subject_id": id}, etag), err
}

func (a *API) writeAggregateBudget(r *http.Request, _ authz.Principal, project bool) (httpkit.Reply, error) {
	var body struct {
		Policy json.RawMessage `json:"policy"`
	}
	if err := httpkit.Decode(r, &body); err != nil {
		return httpkit.Reply{}, err
	}
	if len(body.Policy) == 0 {
		return httpkit.Reply{}, problem.Invalid("policy", "A policy or explicit null is required.")
	}
	var policy *authority.BudgetPolicy
	if err := oif.DecodeStrict(body.Policy, &policy); err != nil {
		return httpkit.Reply{}, problem.Invalid("policy", "The budget policy is invalid.")
	}
	normalized, err := policy.Normalized()
	if err != nil {
		return httpkit.Reply{}, err
	}
	stored := authority.NormalizedBudget(normalized)
	type lockedBudget struct {
		id, table, level, etag string
		beforePolicy           json.RawMessage
	}
	return access.Transact(a.server, r, budgetPlan(r).Authority(), func(tx pgx.Tx, p authz.Principal) (lockedBudget, error) {
		id, table, column, level, err := a.budgetBoundary(r, p, project, true)
		if err != nil {
			return lockedBudget{}, err
		}
		var etag string
		var beforePolicy json.RawMessage
		if err := tx.QueryRow(r.Context(), "SELECT "+column+"::text,COALESCE(budget_policy,'null'::jsonb) FROM "+table+" WHERE id=$1 FOR UPDATE", id).Scan(&etag, &beforePolicy); err != nil {
			return lockedBudget{}, err
		}
		return lockedBudget{id: id, table: table, level: level, etag: etag, beforePolicy: beforePolicy}, nil
	}, func(tx pgx.Tx, _ authz.Principal, target lockedBudget) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, target.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var etag string
		var err error
		if target.level == "project" {
			current, _, readErr := projects.ReadPolicies(r.Context(), tx, target.id)
			if readErr != nil {
				return httpkit.Reply{}, access.Event{}, readErr
			}
			etag, err = projects.WritePolicies(r.Context(), tx, target.id, projects.Policies{EndUser: current.EndUser, Attribution: current.Attribution, RouteGroups: current.RouteGroups, Budget: stored, Templates: current.Templates, AttributionBudgets: current.AttributionBudgets, SelfServiceKeys: current.SelfServiceKeys})
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		} else if target.level == "organization" {
			if etag, err = SetOrganizationBudget(r.Context(), tx, target.id, stored); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		} else if etag, err = settings.SetInstallationBudget(r.Context(), tx, target.id, stored); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var usage json.RawMessage
		if err = tx.QueryRow(r.Context(), "SELECT "+aggregateReportSQL(target.level)+" FROM "+target.table+" p WHERE id=$1", target.id).Scan(&usage); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(map[string]any{"policy": stored, "etag": etag, "usage": usage, "subject_id": target.id}, etag), access.Event{
			Action:   target.level + ".budget.update",
			Resource: target.level,
			ID:       target.id,
			Before:   map[string]any{"policy": target.beforePolicy},
			After:    map[string]any{"policy": stored},
		}, nil
	})
}

func aggregateReportSQL(level string) string {
	switch level {
	case "organization":
		return `olp.budget_allowances((SELECT id FROM olp.aggregate_budget_accounts WHERE organization_id=p.id),COALESCE(p.budget_policy,'{}'::jsonb),` + ledger.OrganizationBudgetSQL("p") + `)`
	case "project":
		return `olp.budget_allowances((SELECT id FROM olp.aggregate_budget_accounts WHERE project_id=p.id AND attribution_key IS NULL),COALESCE(p.budget_policy,'{}'::jsonb),` + ledger.ProjectBudgetSQL("p") + `)`
	default:
		return `olp.budget_allowances((SELECT id FROM olp.aggregate_budget_accounts WHERE installation_id=p.id),COALESCE(p.budget_policy,'{}'::jsonb),` + ledger.InstallationBudgetSQL("p") + `)`
	}
}

func SetOrganizationBudget(ctx context.Context, tx pgx.Tx, id string, policy *authority.BudgetPolicy) (string, error) {
	var current *authority.BudgetPolicy
	if err := tx.QueryRow(ctx, "SELECT budget_policy FROM olp.organizations WHERE id=$1", id).Scan(&current); err != nil {
		return "", err
	}
	if policy.Limited() {
		if err := ledger.EnsureAggregateBudget(ctx, tx, "organization", id); err != nil {
			return "", err
		}
	}
	accountID := limits.AggregateBudgetID("organization", id)
	hadTotal := current != nil && current.TotalCostLimit != nil
	hasTotal := policy != nil && policy.TotalCostLimit != nil
	if !hadTotal && hasTotal {
		if err := ledger.AnchorAggregateTotal(ctx, tx, accountID, true); err != nil {
			return "", err
		}
	} else if hadTotal && !hasTotal {
		if err := ledger.AnchorAggregateTotal(ctx, tx, accountID, false); err != nil {
			return "", err
		}
	}
	encoded, err := json.Marshal(policy)
	if err != nil {
		return "", err
	}
	etag := ids.New()
	if _, err := tx.Exec(ctx, "UPDATE olp.organizations SET budget_policy=NULLIF($2::jsonb,'null'::jsonb),etag=$3,updated_at=now() WHERE id=$1", id, encoded, etag); err != nil {
		return "", err
	}
	return etag, nil
}

func budgetPlan(r *http.Request) access.WritePlan {
	if id := r.PathValue("organization_id"); id != "" {
		return access.Row("organizations", id)
	}
	if id := r.PathValue("project_id"); id != "" {
		return access.Row("projects", id)
	}
	return access.Change("installation", "budget")
}
