package grants

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/audit"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	workerAgent  = "olp-worker"
	gatewayAgent = "olp-gateway"
)

func permanent(failure error) bool {
	if reported, ok := errors.AsType[*abi.Error](failure); ok {
		return reported.Code == abi.CodeInvalidGrant || reported.Code == abi.CodeUnknownMethod
	}
	if refusal, ok := errors.AsType[*problem.Problem](failure); ok {
		return refusal.Code == plugins.CodeNotInstalled || refusal.Code == plugins.CodeNotApproved || refusal.Code == plugins.CodeABIUnsupported
	}
	return errors.Is(failure, errAnotherAccount) || errors.Is(failure, errRefreshInterrupted)
}

func lapse(ctx context.Context, tx pgx.Tx, g *dueGrant, reason string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE olp.provider_grants SET lapsed_at=now(),refresh_token_id=NULL,refresh_at=NULL,refresh_attempt_id=NULL,
		refresh_failures=refresh_failures+1,refresh_failure=$3,updated_at=now()
		WHERE credential_id=$1 AND refresh_token_id=$2 AND refresh_attempt_id IS NOT DISTINCT FROM $4::uuid`,
		g.credentialID, g.refreshTokenID, reason, g.refreshAttemptID)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	if err = ended(ctx, tx, g, "provider.grant.lapse"); err != nil {
		return false, err
	}
	notice, err := lapseNotice(ctx, tx, g.credentialID)
	if err != nil {
		return false, err
	}
	return true, notifications.NotifyGrantLapsed(ctx, tx, notice)
}

// Lapse marks an active provider grant as lapsed inside the caller's
// transaction, deletes any stored refresh token, records an audit event,
// advances release authority, and queues a grant-lapse notification.
// It is idempotent: if the grant does not exist or is already lapsed, it
// returns (false, nil).
func Lapse(ctx context.Context, tx pgx.Tx, credentialID, reason string) (bool, error) {
	var refreshTokenID *string
	err := tx.QueryRow(ctx, `UPDATE olp.provider_grants SET lapsed_at=now(),refresh_token_id=NULL,refresh_at=NULL,refresh_attempt_id=NULL,
		refresh_failures=refresh_failures+1,refresh_failure=$2,updated_at=now()
		WHERE credential_id=$1 AND lapsed_at IS NULL
		RETURNING old.refresh_token_id::text`, credentialID, reason).Scan(&refreshTokenID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if refreshTokenID != nil && *refreshTokenID != "" {
		if err = secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, *refreshTokenID); err != nil {
			return false, err
		}
	}
	if err = audit.Insert(ctx, tx, audit.Entry{
		Action: "provider.grant.lapse", ResourceType: "provider_credential", ResourceID: credentialID, Outcome: "success", UserAgentFamily: gatewayAgent,
	}); err != nil {
		return false, err
	}
	if _, err = release.AdvanceAuthority(ctx, tx); err != nil {
		return false, err
	}
	notice, err := lapseNotice(ctx, tx, credentialID)
	if err != nil {
		return false, err
	}
	return true, notifications.NotifyGrantLapsed(ctx, tx, notice)
}

const lapseNoticeSQL = `SELECT c.id::text,c.version,c.principal,p.id::text,p.name,g.lapsed_at,
 (SELECT coalesce(jsonb_agg(jsonb_build_object('id',s.id,'name',s.name) ORDER BY s.name,s.id),'[]')
   FROM (SELECT DISTINCT ON (id) id,name FROM (
     SELECT id,name,false AS published FROM olp.provider_slots WHERE credential_id=c.id
     UNION ALL
     SELECT (e->>'id')::uuid,e->>'name',true FROM olp.provider_revisions r CROSS JOIN jsonb_array_elements(r.slots) e
     WHERE r.id=p.active_revision_id AND e->>'credential_id'=c.id::text) bound
   ORDER BY id,published) s)
FROM olp.provider_credentials c
JOIN olp.providers p ON p.id=c.provider_id
JOIN olp.provider_grants g ON g.credential_id=c.id
WHERE c.id=$1`

func lapseNotice(ctx context.Context, tx pgx.Tx, credentialID string) (notifications.GrantLapse, error) {
	var n notifications.GrantLapse
	err := tx.QueryRow(ctx, lapseNoticeSQL, credentialID).Scan(&n.CredentialID, &n.CredentialVersion,
		&n.ObservedPrincipal, &n.ProviderID, &n.ProviderName, &n.LapsedAt, &n.CredentialSlots)
	return n, err
}

const retireGrantSQL = `UPDATE olp.provider_grants g SET lapsed_at=now(),refresh_token_id=NULL,refresh_at=NULL,refresh_attempt_id=NULL,updated_at=now()
	FROM olp.provider_credentials c WHERE c.id=g.credential_id`

func retire(ctx context.Context, tx pgx.Tx, g *dueGrant) (bool, error) {
	tag, err := tx.Exec(ctx, retireGrantSQL+` AND g.credential_id=$1 AND g.refresh_token_id=$2 AND `+using+` IS NULL`,
		g.credentialID, g.refreshTokenID)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	return true, ended(ctx, tx, g, "provider.grant.retire")
}

func RetireByPlugin(ctx context.Context, tx pgx.Tx, digest string) ([]string, error) {
	var retired, refreshTokens []string
	err := tx.QueryRow(ctx, `WITH retired AS (`+retireGrantSQL+` AND c.plugin_digest=$1 AND c.revoked_at IS NULL AND g.lapsed_at IS NULL
		RETURNING g.credential_id::text credential_id, old.refresh_token_id::text refresh_token_id
		) SELECT array_agg(credential_id), array_remove(array_agg(refresh_token_id), NULL) FROM retired`, digest).Scan(&retired, &refreshTokens)
	if err != nil || len(refreshTokens) == 0 {
		return retired, err
	}
	return retired, secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, refreshTokens...)
}

func ended(ctx context.Context, tx pgx.Tx, g *dueGrant, action string) error {
	if err := secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, g.refreshTokenID); err != nil {
		return err
	}
	if err := audit.Insert(ctx, tx, audit.Entry{
		Action: action, ResourceType: "provider_credential", ResourceID: g.credentialID, Outcome: "success", UserAgentFamily: workerAgent,
	}); err != nil {
		return err
	}
	_, err := release.AdvanceAuthority(ctx, tx)
	return err
}

func Revoke(ctx context.Context, tx pgx.Tx, credentialID string) error {
	var refreshTokenID *string
	err := tx.QueryRow(ctx, `UPDATE olp.provider_grants SET refresh_token_id=NULL,refresh_at=NULL,refresh_attempt_id=NULL,updated_at=now()
		WHERE credential_id=$1 RETURNING old.refresh_token_id::text`, credentialID).Scan(&refreshTokenID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && refreshTokenID == nil {
		return nil
	}
	if err != nil {
		return err
	}
	return secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, *refreshTokenID)
}
