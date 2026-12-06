package runs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func PrincipalDigest(key *secrets.AuthKey, a keyauthority.Authority) []byte {
	principal, _ := json.Marshal(struct{ Key, Project, Workload, DelegationAgent, DelegationMember, DelegationPair string }{
		a.ID, *a.ProjectID, a.WorkloadDigest, a.DelegationAgentID, a.DelegationMemberID, a.DelegationPairDigest,
	})
	return key.Digest(secrets.AgentPrincipalDigest, string(principal))
}

// StartRunTx deduplicates a correlation record. It grants no permission to
// resend a step and does not itself reserve or charge money.
func StartRunTx(ctx context.Context, tx pgx.Tx, key *secrets.AuthKey, a keyauthority.Authority, id, scope, resource, revision string) error {
	if key == nil || a.ProjectID == nil || !ids.Valid(id) || !a.AllowsResource(scope, resource, *a.ProjectID, time.Now()) {
		return debits.ErrAuthority
	}
	kind := "toolset"
	if scope == "agents" {
		kind = "agent"
	} else if scope != "tools" {
		return debits.ErrAuthority
	}
	digest := PrincipalDigest(key, a)
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.agent_publications p JOIN olp.agent_publication_revisions v ON v.publication_id=p.id JOIN olp.api_keys k ON k.id=$4 WHERE p.id=$1 AND v.id=$2 AND p.project_id=$3 AND p.kind=$5 AND k.project_id=$3 AND NOT p.retired AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>clock_timestamp()))`, resource, revision, *a.ProjectID, a.ID, kind).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return debits.ErrAuthority
	}
	_, err := tx.Exec(ctx, `INSERT INTO olp.agent_runs(id,api_key_id,project_id,revision_id,principal_digest) VALUES($1,$2,$3,$4,$5) ON CONFLICT(id) DO NOTHING`, id, a.ID, *a.ProjectID, revision, digest)
	if err != nil {
		return err
	}
	if err = tx.QueryRow(ctx, `SELECT api_key_id=$2 AND project_id=$3 AND revision_id=$4 AND principal_digest=$5 FROM olp.agent_runs WHERE id=$1`, id, a.ID, *a.ProjectID, revision, digest).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return debits.ErrConflict
	}
	return nil
}

// PrepareStepTx persists the run/step link and shared reservation intent in
// one transaction. Deferred foreign keys fence orphaned financial references.
func PrepareStepTx(ctx context.Context, tx pgx.Tx, a keyauthority.Authority, intent debits.Intent, ordinal int, owners []limits.Owner) (debits.State, error) {
	if a.ProjectID == nil || intent.APIKeyID != a.ID || intent.ProjectID != *a.ProjectID || ordinal < 0 || intent.RunID == "" || intent.StepID == "" {
		return "", debits.ErrAuthority
	}
	var allowed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.agent_runs r WHERE r.id=$1 AND r.api_key_id=$2 AND r.project_id=$3 AND (EXISTS(SELECT 1 FROM olp.agent_publication_revisions v JOIN olp.agent_publications p ON p.id=v.publication_id WHERE v.id=r.revision_id AND NOT p.retired) OR EXISTS(SELECT 1 FROM olp.route_revisions v JOIN olp.routes route ON route.id=v.route_id WHERE v.id=r.route_revision_id AND route.retired_at IS NULL AND (route.project_id IS NULL OR route.project_id=r.project_id))))`, intent.RunID, a.ID, *a.ProjectID).Scan(&allowed); err != nil {
		return "", err
	}
	if !allowed {
		return "", debits.ErrAuthority
	}
	state, err := debits.PrepareTx(ctx, tx, intent, owners)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO olp.agent_steps(id,run_id,dispatch_id,ordinal) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, intent.StepID, intent.RunID, intent.ID, ordinal)
	if err != nil {
		return "", err
	}
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.agent_steps WHERE id=$1 AND run_id=$2 AND dispatch_id=$3 AND ordinal=$4)`, intent.StepID, intent.RunID, intent.ID, ordinal).Scan(&allowed); err != nil {
		return "", err
	}
	if !allowed {
		return "", debits.ErrConflict
	}
	return state, nil
}

func EnsureBoundaryAccountsTx(ctx context.Context, tx pgx.Tx, authority keyauthority.Authority, boundaries keyauthority.CostBoundaries) error {
	if authority.EndUserDigest != "" {
		if err := ledger.EnsureEndUserAccounts(ctx, tx, authority.ID, authority.ProjectID, authority.EndUserDigest); err != nil {
			return err
		}
	}
	for _, boundary := range boundaries.Boundaries {
		if err := ensureAggregateAccount(ctx, tx, authority, boundary.Aggregate); err != nil {
			return err
		}
	}
	return nil
}

func ensureAggregateAccount(ctx context.Context, tx pgx.Tx, authority keyauthority.Authority, account *keyauthority.AggregateAccount) error {
	if account == nil {
		return nil
	}
	if account.Level == "attribution" {
		return ledger.EnsureAttributionBudget(ctx, tx, *authority.ProjectID, account.Key, account.Value)
	}
	return ledger.EnsureAggregateBudget(ctx, tx, account.Level, account.Key)
}
