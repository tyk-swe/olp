package project

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

func Applier(desired []Project) promotion.Applier {
	place := PlacementApplier(desired)
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		if err := place(ctx, tx, p); err != nil {
			return err
		}
		directory, err := ReadDirectory(ctx, tx)
		if err != nil {
			return err
		}
		return PolicyApplier(desired, directory)(ctx, tx, p)
	}
}

func PlacementApplier(desired []Project) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		current, err := Read(ctx, tx)
		if err != nil {
			return err
		}
		return promotion.Every(desired, func(project Project) error { return ensure(ctx, tx, p, project, current) })
	}
}

func PolicyApplier(desired []Project, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		imported, err := imports(desired, directory)
		if err != nil {
			return err
		}
		changed, err := projects.ApplyPolicies(ctx, tx, p, imported)
		if err != nil || !changed {
			return err
		}
		_, err = release.AdvanceAuthority(ctx, tx)
		return err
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

func ensure(ctx context.Context, tx pgx.Tx, p authz.Principal, project Project, state State) error {
	current, ok := state.Project(project.Name)
	if !ok {
		return create(ctx, tx, p, project)
	}
	if project.Organization == nil {
		return nil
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

func assign(ctx context.Context, tx pgx.Tx, p authz.Principal, project, organizationName string) error {
	organization, err := organizationID(ctx, tx, organizationName)
	if err != nil {
		return err
	}
	current, err := projects.LockProjectOrganization(ctx, tx, project)
	if err != nil {
		return err
	}
	if current != nil && *current == organization {
		return nil
	}
	if current != nil {
		return organizationImmutable()
	}
	if err := p.Authorize(authz.Access); err != nil {
		return err
	}
	return projects.AssignOrganization(ctx, tx, project, organization)
}

func organizationID(ctx context.Context, q database.Queryer, name string) (string, error) {
	id, found, err := projects.OrganizationIDByName(ctx, q, name)
	if err != nil || found {
		return id, err
	}
	return "", promotion.UnknownOrganization(name)
}
