package project

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routes/catalog"
)

func PlacementApplier(desired []Project) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		current, err := Read(ctx, tx)
		if err != nil {
			return release.Changes{}, err
		}
		changed, err := promotion.ApplyEach(desired, func(project Project) (bool, error) { return ensure(ctx, tx, p, project, current) })
		return release.Changes{Authority: changed, Snapshot: changed}, err
	}
}

func PolicyApplier(desired []Project, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		imported, err := imports(desired, directory)
		if err != nil {
			return release.Changes{}, err
		}
		changed, err := projects.ApplyPolicies(ctx, tx, p, imported)
		return release.Changes{Authority: changed}, err
	}
}

func imports(desired []Project, directory promotion.Directory) ([]projects.PolicyImport, error) {
	return promotion.TryMap(desired, func(project Project) (projects.PolicyImport, error) {
		id, ok := directory.ID(project.Name)
		if !ok {
			return projects.PolicyImport{}, promotion.UnknownProject(project.Name)
		}
		return project.imported(id), nil
	})
}

func ensure(ctx context.Context, tx pgx.Tx, p authz.Principal, project Project, state State) (bool, error) {
	current, ok := state.Project(project.Name)
	if !ok {
		return project.Organization != nil, create(ctx, tx, p, project)
	}
	if project.Organization == nil {
		return false, nil
	}
	return assign(ctx, tx, p, current.ID, *project.Organization)
}

func create(ctx context.Context, tx pgx.Tx, p authz.Principal, project Project) error {
	organization, err := createIn(ctx, tx, p, project.Organization)
	if err != nil {
		return err
	}
	if _, _, err := projects.CreateProjectInOrganization(ctx, tx, project.Name, p.UserID(), organization); err != nil {
		return err
	}
	return nil
}

func createIn(ctx context.Context, tx pgx.Tx, p authz.Principal, name *string) (*string, error) {
	if name == nil {
		return nil, nil
	}
	id, err := organizationID(ctx, tx, *name)
	if err != nil {
		return nil, err
	}
	if err := p.Authorize(authz.Access); err != nil {
		return nil, err
	}
	return &id, nil
}

func assign(ctx context.Context, tx pgx.Tx, p authz.Principal, project, organizationName string) (bool, error) {
	organization, err := organizationID(ctx, tx, organizationName)
	if err != nil {
		return false, err
	}
	current, err := projects.LockProjectOrganization(ctx, tx, project)
	if err != nil {
		return false, err
	}
	if current != nil && *current == organization {
		return false, nil
	}
	if current != nil {
		return false, organizationImmutable()
	}
	if err := p.Authorize(authz.Access); err != nil {
		return false, err
	}
	return true, projects.AssignOrganization(ctx, tx, project, organization)
}

func organizationID(ctx context.Context, q database.Queryer, name string) (string, error) {
	id, found, err := projects.OrganizationIDByName(ctx, q, name)
	if err != nil || found {
		return id, err
	}
	return "", promotion.UnknownOrganization(name)
}

func CatalogApplier(desired []Project) promotion.Applier {
	return promotion.Configure(func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		current, err := Read(ctx, tx)
		if err != nil {
			return err
		}
		if err := authorizeCatalog(p, desired, current); err != nil {
			return err
		}
		for _, project := range publishing(desired, current) {
			existing, ok := current.Project(project.Name)
			if !ok {
				return promotion.UnknownProject(project.Name)
			}
			if _, err := catalog.SetProjectPublication(ctx, tx, existing.ID, project.PublicCatalog, project.PublicCatalogPrices); err != nil {
				return err
			}
		}
		return nil
	})
}

func TemplateApplier(desired []Project) promotion.Applier {
	return promotion.Configure(func(ctx context.Context, tx pgx.Tx, _ authz.Principal) error {
		current, err := Read(ctx, tx)
		if err != nil {
			return err
		}
		for _, project := range desired {
			existing, ok := current.Project(project.Name)
			if !ok {
				return promotion.UnknownProject(project.Name)
			}
			if err := projects.ValidateTemplateReferences(ctx, tx, existing.ID, existing.Policies.Templates); err != nil {
				return err
			}
		}
		return nil
	})
}
