package sessions

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
)

func codeRecoveryFrom(recovery *Recovery) *string {
	if recovery == nil {
		return nil
	}
	return &recovery.From
}

func codeRecoveryExclusion(recovery *Recovery) *string {
	if recovery == nil || recovery.AccountID != "" {
		return nil
	}
	return &recovery.From
}

type codeRecoveryOwner struct {
	root      string
	account   string
	principal string
}

func codeRecoverySource(ctx context.Context, tx pgx.Tx, in Admission) (codeRecoveryOwner, error) {
	if in.Recovery == nil || !in.InitialRecovery || in.Route.InitialRecoveryAttempts < 1 || in.Operation.Identity.Parent != "" || in.PreviousResponse != "" {
		return codeRecoveryOwner{}, code.Refuse(409, "code_recovery_unsafe")
	}
	var root, account, principal string
	var safe bool
	sourceErr := tx.QueryRow(ctx, `SELECT b.id::text,a.account_id::text,b.principal,
		olp.code_initial_recovery_safe(b.id) AND a.initial_recovery AND a.nonexecution
		AND a.state='settled' AND a.reported_tokens=0 AND a.account_id=b.account_id
		AND a.model=(SELECT target_model FROM olp.code_pins WHERE root_id=b.id AND model=$5)
		AND a.operation=$6 AND a.route_revision_id=$7
		AND NOT EXISTS(SELECT 1 FROM olp.code_attempts WHERE recovery_from=a.id)
		AND (SELECT count(*) FROM olp.code_recovery_chain(a.id))=$8 AND $8 BETWEEN 1 AND $9
		FROM olp.code_attempts a JOIN olp.code_bindings b ON b.id=a.binding_id
		WHERE a.id=$1 AND b.route_id=$2 AND b.api_key_id=$3 AND b.conversation=$4`,
		in.Recovery.From, in.Route.ID, in.APIKeyID, in.Operation.Identity.Conversation, in.Operation.PublicModel(), in.Operation.Name, in.Route.RevisionID, in.Recovery.Number, in.Route.InitialRecoveryAttempts).Scan(&root, &account, &principal, &safe)
	if sourceErr != nil || !safe {
		return codeRecoveryOwner{}, code.Refuse(409, "code_recovery_unsafe")
	}
	return codeRecoveryOwner{root: root, account: account, principal: principal}, nil
}

func recoverCodeBinding(ctx context.Context, tx pgx.Tx, in Admission) (*codeSelection, error) {
	source, err := codeRecoverySource(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	root, account, principal := source.root, source.account, source.principal
	if in.Recovery.AccountID != "" {
		if in.Recovery.AccountID != account || in.Recovery.GrantGeneration < 1 {
			return nil, code.Refuse(409, "code_recovery_unsafe")
		}
		return nil, recoverCodeGrant(ctx, tx, in.Recovery, account, principal)
	}
	pins, pinsErr := codePins(ctx, tx, root)
	if pinsErr != nil {
		return nil, pinsErr
	}
	operations, modelErr := in.Route.RecoveryModels(in.Operation, pins)
	if modelErr != nil {
		return nil, modelErr
	}
	operation, selection, destinationErr := codeRecoveryDestination(ctx, tx, in, operations)
	if destinationErr != nil {
		return nil, destinationErr
	}
	destination := selection.account
	if destination.ID == account {
		return nil, code.Refuse(409, "code_recovery_unsafe")
	}
	if _, err := tx.Exec(ctx, `UPDATE olp.code_bindings SET account_id=$2,principal=$3 WHERE id=$1`, root, destination.ID, destination.Principal); err != nil {
		return nil, err
	}
	if _, pinErr := tx.Exec(ctx, `UPDATE olp.code_pins SET account_id=$2,principal=$3,target_model=$6,adapter=`+adapter.SQLAdapter("v.connections->($4::text)")+` FROM olp.code_route_revisions v WHERE root_id=$1 AND v.id=$5`, root, destination.ID, destination.Principal, destination.ProviderID, in.Route.RevisionID, operation.Model); pinErr != nil {
		return nil, pinErr
	}
	return &selection, nil
}

func recoverCodeGrant(ctx context.Context, tx pgx.Tx, recovery *Recovery, account, principal string) error {
	var draining bool
	var health string
	if err := tx.QueryRow(ctx, `SELECT a.draining,a.health FROM olp.code_accounts a JOIN olp.provider_grants g ON g.credential_id=a.credential_id
		WHERE a.id=$1 AND a.principal=$2 AND a.credential_id=$3 AND g.generation>$4 AND g.lapsed_at IS NULL`,
		account, principal, recovery.CredentialID, recovery.GrantGeneration).Scan(&draining, &health); err != nil {
		return code.Refuse(409, "code_recovery_unsafe")
	}
	if draining || health == "deactivated" {
		return code.Refuse(503, "code_account_unavailable")
	}
	updated, err := tx.Exec(ctx, `UPDATE olp.code_accounts SET health='healthy',unavailable_until=NULL WHERE id=$1 AND health='unavailable' AND unavailable_until<=$2`, account, recovery.RejectedUntil)
	if err != nil {
		return err
	}
	if updated.RowsAffected() != 1 {
		return code.Refuse(503, "code_account_unavailable")
	}
	return nil
}

func (s *Store) ConfirmNonexecution(ctx context.Context, attempt string, status int) error {
	if status != 401 && status != 429 {
		return code.Refuse(409, "code_recovery_unsafe")
	}
	command, err := s.pool.Exec(ctx, `UPDATE olp.code_attempts SET nonexecution=true
		WHERE id=$1 AND state='uncertain' AND outcome_origin='upstream' AND outcome='rejected' AND upstream_status=$2`, attempt, status)
	if err != nil {
		return err
	}
	if command.RowsAffected() != 1 {
		return code.Refuse(409, "code_recovery_unsafe")
	}
	return nil
}

func (s *Store) ObserveCooldown(ctx context.Context, account string, until time.Time) error {
	_, err := s.pool.Exec(ctx, `UPDATE olp.code_accounts SET unavailable_until=greatest(unavailable_until,$2) WHERE id=$1 AND health<>'deactivated'`, account, until)
	return err
}

func (s *Store) ObserveCooldownClass(ctx context.Context, accountID, model string, classification adapter.Classification, observedAt time.Time) error {
	classes := code.CooldownClasses()
	if !slices.Contains(classes[:], classification.Class) || classification.RetryAt.IsZero() || observedAt.IsZero() {
		return code.Refuse(400, "code_cooldown_invalid")
	}
	if classification.Scope != adapter.ScopeCredential && classification.Scope != adapter.ScopeModel {
		return code.Refuse(400, "code_cooldown_invalid")
	}
	if classification.Scope == adapter.ScopeModel && model == "" {
		return code.Refuse(400, "code_cooldown_invalid")
	}
	var storedModel *string
	if classification.Scope == adapter.ScopeModel {
		storedModel = &model
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO olp.code_account_cooldowns(account_id,model,class,retry_at,observed_at) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT (account_id, (coalesce(model, ''))) DO UPDATE SET
			class=CASE WHEN excluded.retry_at>=code_account_cooldowns.retry_at THEN excluded.class ELSE code_account_cooldowns.class END,
			observed_at=CASE WHEN excluded.retry_at>=code_account_cooldowns.retry_at THEN excluded.observed_at ELSE code_account_cooldowns.observed_at END,
			retry_at=greatest(code_account_cooldowns.retry_at,excluded.retry_at)`,
		accountID, storedModel, string(classification.Class), classification.RetryAt, observedAt); err != nil {
		return err
	}
	if classification.Scope != adapter.ScopeCredential {
		return nil
	}
	status := "unavailable"
	if classification.Class == code.CooldownQuota {
		status = "quota_limited"
	}
	return s.ObserveHealth(ctx, accountID, code.HealthObservation{Status: status, ObservedAt: observedAt, RetryAt: &classification.RetryAt})
}

func codeRecoveryDestination(ctx context.Context, tx pgx.Tx, in Admission, operations []code.Operation) (code.Operation, codeSelection, error) {
	var retryAts []*time.Time
	for _, operation := range operations {
		selected := in.withOperation(operation)
		var authority keyauthority.Authority
		if err := codeAuthorityCheck(ctx, tx, selected, &authority, codeInference); err != nil {
			return code.Operation{}, codeSelection{}, err
		}
		selection, err := codeAccount(ctx, tx, selected, "", "", nil)
		if err == nil {
			return operation, selection, nil
		}
		var refusal *code.Refusal
		if !errors.As(err, &refusal) || refusal.Code != "code_account_unavailable" {
			return code.Operation{}, codeSelection{}, err
		}
		retryAts = append(retryAts, refusal.RetryAt)
	}
	return code.Operation{}, codeSelection{}, &code.Refusal{Status: 503, Code: "code_account_unavailable", RetryAt: code.EarliestRecovery(time.Now().UTC(), retryAts...)}
}
