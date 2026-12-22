package org

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/projects/budgets"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

const (
	maxOrganizations = 1000
	detail           = "Organization budget; destination memberships are preserved."
)

type Organization struct {
	Name   string                  `json:"name"`
	Budget *authority.BudgetPolicy `json:"budget,omitempty"`
}

func Parse(document contract.ConfigurationDocument) ([]Organization, error) {
	if document.Organizations == nil {
		return nil, nil
	}
	if len(*document.Organizations) > maxOrganizations {
		return nil, problem.Invalid("organizations", "Use at most 1000 organizations.")
	}
	declared, err := promotion.Convert[[]Organization](*document.Organizations)
	if err != nil {
		return nil, err
	}
	normalized, err := promotion.TryMap(declared, func(organization Organization) (Organization, error) {
		budget, err := organization.Budget.Normalized()
		if err != nil {
			return Organization{}, err
		}
		return Organization{Name: strings.TrimSpace(organization.Name), Budget: authority.NormalizedBudget(budget)}, nil
	})
	if err != nil {
		return nil, err
	}
	if err := validate(normalized); err != nil {
		return nil, err
	}
	return slices.SortedFunc(slices.Values(normalized), byName), nil
}

func Read(ctx context.Context, q database.Queryer) ([]Organization, error) {
	stored, err := projects.ReadOrganizationBudgets(ctx, q)
	if err != nil {
		return nil, err
	}
	organizations := promotion.Map(stored, func(organization projects.OrganizationBudget) Organization {
		return Organization{Name: organization.Name, Budget: organization.Budget}
	})
	return slices.SortedFunc(slices.Values(organizations), byName), nil
}

func Render(organizations []Organization) (*[]contract.ConfigurationOrganizationEntry, error) {
	if len(organizations) == 0 {
		return nil, nil
	}
	entries, err := promotion.Convert[[]contract.ConfigurationOrganizationEntry](organizations)
	if err != nil {
		return nil, err
	}
	return &entries, nil
}

func Planner(desired []Organization) promotion.Planner {
	return promotion.Planner{Plan: func(ctx context.Context, q database.Queryer, _ promotion.Directory) ([]promotion.Item, error) {
		current, err := Read(ctx, q)
		if err != nil {
			return nil, err
		}
		existing := promotion.Index(current, func(organization Organization) string { return strings.ToLower(organization.Name) })
		return promotion.Map(desired, func(organization Organization) promotion.Item {
			cur, ok := existing[strings.ToLower(organization.Name)]
			return promotion.Item{
				Kind:   contract.ConfigurationPlanItemKindOrganization,
				Key:    organization.Name,
				Action: promotion.ChangeAction(ok, reflect.DeepEqual(cur.Budget, organization.Budget)),
				Detail: detail,
			}
		}), nil
	}}
}

func Applier(desired []Organization) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		changed, err := promotion.ApplyEach(desired, func(organization Organization) (bool, error) {
			return apply(ctx, tx, p, organization)
		})
		return release.Changes{Authority: changed}, err
	}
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

func validate(organizations []Organization) error {
	seen := make(map[string]struct{}, len(organizations))
	for _, organization := range organizations {
		name := strings.TrimSpace(organization.Name)
		if err := problem.ValidateText("organizations", name, 100); err != nil {
			return err
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			return problem.Invalid("organizations", "Organization names must be unique.")
		}
		seen[key] = struct{}{}
	}
	return nil
}

func byName(a, b Organization) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
}
