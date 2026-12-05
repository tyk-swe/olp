package organization

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/textfield"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/promotion"
)

const maxOrganizations = 1000

type Organization struct {
	Name   string                     `json:"name"`
	Budget *keyauthority.BudgetPolicy `json:"budget,omitempty"`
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
		return Organization{Name: strings.TrimSpace(organization.Name), Budget: keyauthority.NormalizedBudget(budget)}, nil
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

func validate(organizations []Organization) error {
	first := promotion.FirstIndex(organizations, func(organization Organization) string {
		return strings.ToLower(strings.TrimSpace(organization.Name))
	})
	for i, organization := range organizations {
		name := strings.TrimSpace(organization.Name)
		if err := textfield.Validate("organizations", name, 100); err != nil {
			return err
		}
		if first[strings.ToLower(name)] != i {
			return problem.Invalid("organizations", "Organization names must be unique.")
		}
	}
	return nil
}

func byName(a, b Organization) int {
	return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
}
