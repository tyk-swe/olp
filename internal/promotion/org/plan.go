package org

import (
	"context"
	"reflect"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

const detail = "Organization budget; destination memberships are preserved."

func Planner(desired []Organization) promotion.Planner {
	return promotion.Planner{Plan: func(ctx context.Context, q database.Queryer, _ promotion.Directory) ([]promotion.Item, error) {
		current, err := Read(ctx, q)
		if err != nil {
			return nil, err
		}
		return plan(desired, current), nil
	}}
}

func plan(desired, current []Organization) []promotion.Item {
	existing := promotion.Index(current, func(organization Organization) string { return strings.ToLower(organization.Name) })
	return promotion.Map(desired, func(organization Organization) promotion.Item {
		return promotion.Item{Kind: contract.ConfigurationPlanItemKindOrganization, Key: organization.Name, Action: action(organization, existing), Detail: detail}
	})
}

func action(desired Organization, existing map[string]Organization) contract.ConfigurationPlanItemAction {
	current, ok := existing[strings.ToLower(desired.Name)]
	return promotion.ChangeAction(ok, reflect.DeepEqual(current.Budget, desired.Budget))
}

func Applier(desired []Organization) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		changed, err := applyAll(ctx, tx, p, desired)
		if err != nil || !changed {
			return err
		}
		if _, err := release.AdvanceAuthority(ctx, tx); err != nil {
			return err
		}
		return nil
	}
}

func applyAll(ctx context.Context, tx pgx.Tx, p authz.Principal, organizations []Organization) (bool, error) {
	var changed bool
	for _, organization := range organizations {
		updated, err := apply(ctx, tx, p, organization)
		if err != nil {
			return changed, err
		}
		changed = changed || updated
	}
	return changed, nil
}

func apply(ctx context.Context, tx pgx.Tx, p authz.Principal, organization Organization) (bool, error) {
	current, found, err := projects.LockOrganizationByName(ctx, tx, organization.Name)
	if err != nil {
		return false, err
	}
	if !found {
		return create(ctx, tx, p, organization)
	}
	return setBudget(ctx, tx, p, current, organization.Budget)
}

func create(ctx context.Context, tx pgx.Tx, p authz.Principal, organization Organization) (bool, error) {
	if err := p.Authorize(authz.Access); err != nil {
		return false, err
	}
	id, _, err := projects.CreateOrganization(ctx, tx, organization.Name, p.UserID())
	if err != nil {
		return false, err
	}
	if _, err := setBudget(ctx, tx, p, projects.LockedOrganization{ID: id}, organization.Budget); err != nil {
		return false, err
	}
	return true, nil
}

func setBudget(ctx context.Context, tx pgx.Tx, p authz.Principal, current projects.LockedOrganization, desired *authority.BudgetPolicy) (bool, error) {
	if reflect.DeepEqual(current.Budget, desired) {
		return false, nil
	}
	if err := p.Authorize(authz.ManageOrganization); err != nil {
		return false, err
	}
	if err := p.Organization(current.ID, authz.Change); err != nil {
		return false, err
	}
	if _, err := budgets.SetOrganizationBudget(ctx, tx, current.ID, desired); err != nil {
		return false, err
	}
	return true, nil
}
