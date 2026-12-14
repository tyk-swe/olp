package sessions

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/routing"
)

func paidCodeTarget(ctx context.Context, db database.Queryer, in PaidAdmission, lock bool) error {
	if err := paidBillingTarget(ctx, db, in, lock); err != nil {
		return err
	}
	runner := in.runnerID()
	if runner == "" {
		return nil
	}
	if !in.Route.Enabled {
		return code.Refuse(403, "code_paid_target_denied")
	}
	locking := func() string {
		if lock {
			return " FOR NO KEY UPDATE OF a"
		}
		return ""
	}()
	var profile string
	err := db.QueryRow(ctx, `SELECT r.profile_id
		FROM olp.code_published_accounts live
		JOIN olp.code_accounts a ON a.id=live.account_id
		JOIN olp.code_plugin_runners r ON r.id=a.runner_id AND r.billing='metered'
		JOIN olp.code_routes route ON route.latest_revision_id=live.revision_id
		WHERE live.revision_id=$1 AND live.pool_id=$2 AND a.project_id=$3 AND r.id=$4 AND live.models ? $5
		AND route.id=$6 AND olp.code_account_available(a)
		AND NOT EXISTS(SELECT 1 FROM olp.code_account_cooldowns cd WHERE cd.account_id=a.id
			AND cd.retry_at>now() AND (cd.model IS NULL OR cd.model=$5))
		AND (NOT a.draining OR EXISTS(SELECT 1 FROM olp.code_paid_bindings b
			WHERE b.route_id=route.id AND b.api_key_id=nullif($7,'')::uuid AND b.conversation=$8
			AND b.model=$9 AND b.runner_id=r.id))`+locking,
		in.Route.RevisionID, in.Route.PoolID, in.Route.ProjectID, runner, in.Operation.Model,
		in.Route.ID, in.APIKeyID, in.Operation.Identity.Conversation, in.Operation.PublicModel()).Scan(&profile)
	if errors.Is(err, pgx.ErrNoRows) {
		return code.Refuse(503, "code_account_unavailable")
	}
	if err != nil {
		return err
	}
	vendor, valid := adapter.ForConnection(adapter.RunnerKind, adapter.RunnerAuth, profile)
	protocol, ok := routing.CodePaidProtocol(in.Provider, in.Operation.Model)
	if !valid || !ok || adapter.RunnerProtocol(vendor.Adapter) != protocol || !vendor.ServesModel(protocol, in.Operation.Model) {
		return code.Refuse(403, "code_paid_target_denied")
	}
	return paidRunnerCapacity(ctx, db, runner)
}

func paidRunnerCapacity(ctx context.Context, db database.Queryer, runner string) error {
	var busy bool
	err := db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_attempts a
		JOIN olp.code_paid_bindings b ON b.id=a.paid_binding_id
		WHERE b.runner_id=$1 AND a.finished_at IS NULL
		AND a.created_at>statement_timestamp()-make_interval(secs=>$2))`, runner, float64(generationLeaseSeconds)).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return codeAccountBusy()
	}
	return nil
}
