package pricing

import (
	"context"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
)

type destination struct {
	providers     promotion.Directory
	organizations promotion.Directory
	projects      promotion.Directory
}

func readDestination(ctx context.Context, q database.Queryer, directory promotion.Directory) (destination, error) {
	providerDirectory, err := readProviders(ctx, q)
	if err != nil {
		return destination{}, err
	}
	organizations, organizationErr := projects.ReadOrganizationNames(ctx, q)
	if organizationErr != nil {
		return destination{}, organizationErr
	}
	return destination{
		providers:     providerDirectory,
		organizations: promotion.DirectoryOf(organizations),
		projects:      directory,
	}, nil
}

func readProviders(ctx context.Context, q database.Queryer) (promotion.Directory, error) {
	names, err := providers.ReadProviderNames(ctx, q)
	if err != nil {
		return promotion.Directory{}, err
	}
	return promotion.DirectoryOf(names), nil
}

func resolves(d promotion.Directory, name *string) bool {
	_, ok := d.ID(ptr.Value(name))
	return name == nil || ok
}

func idOf(d promotion.Directory, name *string) *string {
	if name == nil {
		return nil
	}
	if id, ok := d.ID(*name); ok {
		return &id
	}
	return nil
}

func nameOf(d promotion.Directory, id *string) *string {
	if id == nil {
		return nil
	}
	if name, ok := d.Name(*id); ok {
		return &name
	}
	return nil
}

func declared(document func(string) bool, destination func(string) (string, bool), name *string) bool {
	if name == nil {
		return true
	}
	_, present := destination(*name)
	return present || document(*name)
}

func checkNames(desired Desired, names promotion.Names, at destination) error {
	providerDeclared := func(name *string) bool { return declared(names.Provider, at.providers.ID, name) }
	if i := slices.IndexFunc(ptr.Value(desired.Pricing).Prices, func(price Price) bool { return !providerDeclared(price.Provider) }); i >= 0 {
		return undeclaredPrice(i)
	}
	if i := slices.IndexFunc(desired.Discounts, func(discount Discount) bool { return !providerDeclared(discount.Provider) }); i >= 0 {
		return undeclaredDiscount(i)
	}
	for _, card := range desired.RateCards {
		if err := ownerDeclared(card.Owner, names, at); err != nil {
			return err
		}
	}
	return nil
}

func ownerDeclared(owner Owner, names promotion.Names, at destination) error {
	switch owner := owner.(type) {
	case Organization:
		if !declared(names.Organization, at.organizations.ID, &owner.Name) {
			return undeclaredOrganization()
		}
	case Project:
		if !declared(names.Project, at.projects.ID, &owner.Name) {
			return undeclaredProject()
		}
	}
	return nil
}

func undeclaredOrganization() error {
	return problem.Invalid("rate_cards.owner.organization", "The card names an organization neither the document nor this installation declares.")
}

func undeclaredProject() error {
	return problem.Invalid("rate_cards.owner.project", "The card names a project neither the document nor this installation declares.")
}
