package projects

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits/ledger"
)

type Policies struct {
	EndUser            *keyauthority.EndUserPolicy
	Attribution        *attribution.Policy
	RouteGroups        keyauthority.RouteGroups
	Budget             *keyauthority.BudgetPolicy
	Templates          keyauthority.LimitTemplates
	AttributionBudgets keyauthority.AttributionBudgets
}

const policyColumns = "end_user_policy,attribution_policy,route_groups,budget_policy,limit_templates,attribution_budgets"

func (p *Policies) targets() []any {
	return []any{&p.EndUser, &p.Attribution, &p.RouteGroups, &p.Budget, &p.Templates, &p.AttributionBudgets}
}

func ReadPolicies(ctx context.Context, tx pgx.Tx, id string) (Policies, string, error) {
	var current Policies
	var etag string
	err := tx.QueryRow(ctx, "SELECT "+policyColumns+",etag::text FROM olp.projects WHERE id=$1 FOR UPDATE", id).Scan(append(current.targets(), &etag)...)
	return current, etag, err
}

func WritePolicies(ctx context.Context, tx pgx.Tx, id string, desired Policies) (string, error) {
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
	if err := EnsureAttributionBudgetAccounts(ctx, tx, id, desired.AttributionBudgets); err != nil {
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
	attributionBudgets, err := desired.AttributionBudgets.JSON()
	if err != nil {
		return "", err
	}
	etag := ids.New()
	_, writeErr := tx.Exec(ctx, `UPDATE olp.projects SET end_user_policy=NULLIF($2::jsonb,'null'::jsonb),etag=$3,updated_at=now(),attribution_policy=NULLIF($4::jsonb,'null'::jsonb),route_groups=$5::jsonb,budget_policy=NULLIF($6::jsonb,'null'::jsonb),limit_templates=$7::jsonb,attribution_budgets=$8::jsonb WHERE id=$1`, id, endUser, etag, labels, routeGroups, budget, templates, attributionBudgets)
	return etag, writeErr
}

type PolicyImport struct {
	ProjectID          string
	EndUserDefaults    *keyauthority.AdmissionLimits
	EndUserTemplate    *string
	Attribution        *attribution.Policy
	RouteGroups        keyauthority.RouteGroups
	Budget             *keyauthority.BudgetPolicy
	Templates          *keyauthority.LimitTemplates
	AttributionBudgets keyauthority.AttributionBudgets
}

func (desired PolicyImport) policies(current Policies) Policies {
	templates := current.Templates
	if desired.Templates != nil {
		templates = *desired.Templates
	}
	return Policies{EndUser: ImportedEndUserPolicy(current.EndUser, desired.EndUserDefaults, desired.EndUserTemplate), Attribution: desired.Attribution, RouteGroups: desired.RouteGroups, Budget: desired.Budget, Templates: templates, AttributionBudgets: desired.AttributionBudgets}
}

func ImportedEndUserPolicy(existing *keyauthority.EndUserPolicy, defaults *keyauthority.AdmissionLimits, template *string) *keyauthority.EndUserPolicy {
	if defaults == nil && template == nil && (existing == nil || len(existing.Overrides)+len(existing.Blocked) == 0) {
		return nil
	}
	values := keyauthority.AdmissionLimits{}
	if defaults != nil {
		values = *defaults
	}
	if existing == nil {
		return &keyauthority.EndUserPolicy{LimitTemplate: template, Defaults: values}
	}
	return &keyauthority.EndUserPolicy{LimitTemplate: template, Defaults: values, Overrides: existing.Overrides, Blocked: existing.Blocked}
}

func (desired PolicyImport) Changes(current Policies) bool {
	return !current.equal(desired.policies(current))
}

func (current Policies) equal(desired Policies) bool {
	return current.AttributionBudgets.Equal(desired.AttributionBudgets) && reflect.DeepEqual(current.Templates, desired.Templates) && reflect.DeepEqual(current.EndUser, desired.EndUser) && equalAttributionPolicy(current.Attribution, desired.Attribution) && current.RouteGroups.Equal(desired.RouteGroups) && reflect.DeepEqual(current.Budget, desired.Budget)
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
