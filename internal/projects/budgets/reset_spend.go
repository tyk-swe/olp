package budgets

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/release"
)

func (a *API) resetBudgetGroupSpend(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "budget_group_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	type lockedGroup struct {
		etag      string
		projectID *string
		retiredAt *time.Time
	}
	resetAt := time.Now().UTC()
	var snapshots []limits.Snapshot
	reply, err := access.Mutate(a.server, r, access.ProjectRow("budget_groups", id).Authority(), struct{}{}, func(tx pgx.Tx, p authz.Principal) (lockedGroup, error) {
		var target lockedGroup
		if err := tx.QueryRow(r.Context(), "SELECT etag::text,project_id::text,retired_at FROM olp.budget_groups WHERE id=$1 FOR UPDATE", id).Scan(&target.etag, &target.projectID, &target.retiredAt); err != nil {
			return lockedGroup{}, err
		}
		if err := p.Project(target.projectID, authz.Change); err != nil {
			return lockedGroup{}, err
		}
		return target, nil
	}, func(tx pgx.Tx, _ authz.Principal, target lockedGroup) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, target.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if target.retiredAt != nil {
			return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusConflict, "budget_group_retired", "A retired budget group's spend cannot be reset.")
		}
		var resetErr error
		snapshots, resetErr = ledger.ResetBudgetGroupSpend(r.Context(), tx, id, resetAt)
		if resetErr != nil {
			return httpkit.Reply{}, access.Event{}, resetErr
		}
		etag := ids.New()
		if _, err := tx.Exec(r.Context(), `UPDATE olp.budget_groups SET etag=$1,updated_at=now() WHERE id=$2`, etag, id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.AdvanceAuthority(r.Context(), tx)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		body := map[string]any{
			"id":                 id,
			"etag":               etag,
			"spend_reset_at":     resetAt,
			"runtime_generation": generation,
		}
		return httpkit.Detail(body, etag), access.Event{
			Action:   "budget_group.reset_spend",
			Resource: "budget_group",
			ID:       id,
			Project:  target.projectID,
			After:    map[string]any{"spend_reset_at": resetAt},
		}, nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.refreshReset(r.Context(), limits.OwnerGroup, id, snapshots); err != nil {
		return httpkit.Reply{}, err
	}
	return reply, nil
}

func (a *API) resetProjectBudgetSpend(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.resetAggregateBudgetSpend(r, p, true)
}

func (a *API) resetOrganizationBudgetSpend(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.resetAggregateBudgetSpend(r, p, false)
}

func (a *API) resetInstallationBudgetSpend(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return a.resetAggregateBudgetSpend(r, p, false)
}

func (a *API) resetAggregateBudgetSpend(r *http.Request, _ authz.Principal, project bool) (httpkit.Reply, error) {
	type lockedBudget struct {
		id, table, level, etag string
	}
	resetAt := time.Now().UTC()
	var snapshots []limits.Snapshot
	var accountID string
	reply, err := access.Mutate(a.server, r, budgetPlan(r).Authority(), struct{}{}, func(tx pgx.Tx, p authz.Principal) (lockedBudget, error) {
		id, table, column, level, err := a.budgetBoundary(r, p, project, true)
		if err != nil {
			return lockedBudget{}, err
		}
		if level == "installation" {
			if err := p.Authorize(authz.Settings); err != nil {
				return lockedBudget{}, err
			}
		}
		var etag string
		if err := tx.QueryRow(r.Context(), "SELECT "+column+"::text FROM "+table+" WHERE id=$1 FOR UPDATE", id).Scan(&etag); err != nil {
			return lockedBudget{}, err
		}
		accountID = limits.AggregateBudgetID(level, id)
		return lockedBudget{id: id, table: table, level: level, etag: etag}, nil
	}, func(tx pgx.Tx, _ authz.Principal, target lockedBudget) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, target.etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var resetErr error
		snapshots, resetErr = ledger.ResetAggregateBudgetSpend(r.Context(), tx, target.level, target.id, resetAt)
		if resetErr != nil {
			return httpkit.Reply{}, access.Event{}, resetErr
		}
		etag := ids.New()
		if err := updateAggregateBudgetETag(r.Context(), tx, target.level, target.id, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.AdvanceAuthority(r.Context(), tx)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		body := map[string]any{
			"id":                 target.id,
			"etag":               etag,
			"spend_reset_at":     resetAt,
			"runtime_generation": generation,
		}
		return httpkit.Detail(body, etag), access.Event{
			Action:   target.level + ".budget.reset_spend",
			Resource: target.level,
			ID:       target.id,
			After:    map[string]any{"spend_reset_at": resetAt},
		}, nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err := a.refreshReset(r.Context(), limits.OwnerAggregate, accountID, snapshots); err != nil {
		return httpkit.Reply{}, err
	}
	return reply, nil
}

func updateAggregateBudgetETag(ctx context.Context, tx pgx.Tx, level, id, etag string) error {
	switch level {
	case "project":
		_, err := tx.Exec(ctx, `UPDATE olp.projects SET etag=$1,updated_at=now() WHERE id=$2`, etag, id)
		return err
	case "organization":
		_, err := tx.Exec(ctx, `UPDATE olp.organizations SET etag=$1,updated_at=now() WHERE id=$2`, etag, id)
		return err
	default:
		_, err := tx.Exec(ctx, `UPDATE olp.installation SET budget_etag=$1 WHERE id=$2`, etag, id)
		return err
	}
}

// refreshReset installs a reset in Valkey. An Idempotency-Key replay skips the
// mutation and so has no snapshots; it rereads the post-reset balances so that a
// retry can recover a failed refresh.
func (a *API) refreshReset(ctx context.Context, kind limits.OwnerKind, ownerID string, snapshots []limits.Snapshot) error {
	if len(snapshots) == 0 && a.spendRefresher != nil {
		var err error
		snapshots, err = ledger.OwnerSnapshots(ctx, a.server.Pool, kind, ownerID, time.Now().UTC())
		// A group retired since the reset has no balances left to install.
		if err != nil && !errors.Is(err, limits.ErrUninitializedCost) {
			return err
		}
	}
	return a.installResetSnapshots(ctx, snapshots)
}

func (a *API) installResetSnapshots(ctx context.Context, snapshots []limits.Snapshot) error {
	if a.spendRefresher == nil || len(snapshots) == 0 {
		return nil
	}
	if err := a.spendRefresher.InstallResetSnapshots(ctx, snapshots); err != nil {
		return problem.Fail(http.StatusServiceUnavailable, "spend_reset_refresh_failed", "Spend reset was recorded, but live rate-limit counters could not be refreshed immediately; retry or wait for reconciliation.")
	}
	return nil
}
