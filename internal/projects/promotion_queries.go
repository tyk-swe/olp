package projects

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type OrganizationBudget struct {
	Name   string
	Budget *authority.BudgetPolicy
}

type LockedOrganization struct {
	ID     string
	Budget *authority.BudgetPolicy
}

type ProjectPolicies struct {
	ID           string
	Name         string
	Organization *string
	Policies     Policies
}

func AssignOrganization(ctx context.Context, tx pgx.Tx, project, organization string) error {
	if _, err := tx.Exec(ctx, "UPDATE olp.projects SET organization_id=$2,etag=$3,updated_at=now() WHERE id=$1", project, organization, ids.New()); err != nil {
		return err
	}
	snapshots, err := ledger.ReconcileAggregateBudget(ctx, tx, "organization", organization, time.Now())
	if err != nil {
		return err
	}
	if len(snapshots) > 0 {
		if err := debits.BumpOwnerVersionsTx(ctx, tx, []string{snapshots[0].OwnerID}); err != nil {
			return err
		}
	}
	return nil
}

func ReadProjectPolicies(ctx context.Context, q database.Queryer) ([]ProjectPolicies, error) {
	return database.QueryRowsFunc(ctx, q, func(row pgx.CollectableRow) (ProjectPolicies, error) {
		var project ProjectPolicies
		err := row.Scan(append([]any{&project.ID, &project.Name, &project.Organization}, project.Policies.targets()...)...)
		return project, err
	}, "SELECT id::text,name,(SELECT name FROM olp.organizations WHERE id=organization_id),"+policyColumns+" FROM olp.projects")
}

func ReadProjectNames(ctx context.Context, q database.Queryer) (map[string]string, error) {
	return readNames(ctx, q, "SELECT id::text,name FROM olp.projects")
}

func ReadOrganizationNames(ctx context.Context, q database.Queryer) (map[string]string, error) {
	return readNames(ctx, q, "SELECT id::text,name FROM olp.organizations")
}

func OrganizationName(ctx context.Context, q database.Queryer, id string) (string, error) {
	var name string
	err := q.QueryRow(ctx, "SELECT name FROM olp.organizations WHERE id=$1", id).Scan(&name)
	return name, err
}

func readNames(ctx context.Context, q database.Queryer, query string) (map[string]string, error) {
	rows, err := q.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	type named struct{ ID, Name string }
	entries, err := pgx.CollectRows(rows, pgx.RowToStructByPos[named])
	if err != nil {
		return nil, err
	}
	return maps.Collect(func(yield func(string, string) bool) {
		for _, entry := range entries {
			if !yield(entry.ID, entry.Name) {
				return
			}
		}
	}), nil
}

func ReadOrganizationBudgets(ctx context.Context, q database.Queryer) ([]OrganizationBudget, error) {
	rows, err := q.Query(ctx, "SELECT name,budget_policy FROM olp.organizations")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[OrganizationBudget])
}

func LockOrganizationByName(ctx context.Context, tx pgx.Tx, name string) (LockedOrganization, bool, error) {
	rows, err := tx.Query(ctx, "SELECT id::text,budget_policy FROM olp.organizations WHERE lower(name)=lower($1) FOR UPDATE", name)
	if err != nil {
		return LockedOrganization{}, false, err
	}
	locked, err := pgx.CollectOneRow(rows, pgx.RowToStructByPos[LockedOrganization])
	if errors.Is(err, pgx.ErrNoRows) {
		return LockedOrganization{}, false, nil
	}
	return locked, err == nil, err
}

func OrganizationIDByName(ctx context.Context, q database.Queryer, name string) (string, bool, error) {
	var id string
	err := q.QueryRow(ctx, "SELECT id::text FROM olp.organizations WHERE lower(name)=lower($1)", name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func LockProjectOrganization(ctx context.Context, tx pgx.Tx, project string) (*string, error) {
	var organization *string
	err := tx.QueryRow(ctx, "SELECT organization_id::text FROM olp.projects WHERE id=$1 FOR UPDATE", project).Scan(&organization)
	return organization, err
}
