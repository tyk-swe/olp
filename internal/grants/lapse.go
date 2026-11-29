package grants

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/audit"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/plugin/abi"
)

// workerAgent is the user agent family of what a worker records in audit,
// where it acts on no user's or management token's behalf.
const workerAgent = "olp-worker"

// permanent reports whether a refresh failure means the grant can no longer
// be refreshed, which lapses it: the plugin reports that the upstream won't
// refresh it, or that it refreshes no grants; the plugin that enrolled it is
// no longer installed, or no longer approved, which only reinstalling it and
// enrolling again could undo; the refresh authorizes another account; or an
// abandoned refresh left a token whose outcome is unknown.
// Every other failure is transient, including an unconfined plugin that the
// deployment's configuration or image does not serve: that may differ between
// replicas during a rolling deployment, and is undone by deploying again.
func permanent(failure error) bool {
	if reported, ok := errors.AsType[*abi.Error](failure); ok {
		return reported.Code == abi.CodeInvalidGrant || reported.Code == abi.CodeUnknownMethod
	}
	if refusal, ok := errors.AsType[*plugins.Error](failure); ok {
		return refusal.Code == plugins.CodeNotInstalled || refusal.Code == plugins.CodeNotApproved
	}
	return errors.Is(failure, errAnotherAccount) || errors.Is(failure, errRefreshInterrupted)
}

// lapse records, in tx, that a grant lapsed for reason: it can no longer be
// refreshed. The grant's refresh token is discarded and nothing refreshes it
// again, the lapse is audited with the worker as the actor, each
// notification rule subscribed to grant lapses is sent one delivery of it, and
// key authority advances, so gateways stop serving the grant's credential
// version within one authority poll. Lapse is terminal: only a new grant
// enrollment, which creates another credential version, replaces the grant. A
// grant that ended meanwhile, no longer holding the refresh token the worker
// read, is left as it is. lapse reports whether it lapsed the grant.
func lapse(ctx context.Context, tx pgx.Tx, g *dueGrant, reason string) (bool, error) {
	if err := serialize(ctx, tx); err != nil {
		return false, err
	}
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

// retire retires, in tx, a due grant that no configuration or retained resource uses any more
// (using): a superseded credential version that re-enrollment unbound, or
// one a draft enrolled before moving to another plugin build. Refreshing it
// would spend the upstream's refresh quota and keep an authorization alive
// that nothing serves. Like a lapse, retirement discards the grant's refresh
// token for good and makes its credential version ineligible, should a
// restored revision select it again, until a new grant enrollment; but since
// nothing served the grant, nobody is notified. It is audited, as the reason
// the version lapsed. retire reports whether it retired the grant: one that a
// configuration uses again is left due, for the next pass to refresh.
func retire(ctx context.Context, tx pgx.Tx, g *dueGrant) (bool, error) {
	if err := serialize(ctx, tx); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, retireGrantSQL+` AND g.credential_id=$1 AND g.refresh_token_id=$2 AND `+using+` IS NULL`,
		g.credentialID, g.refreshTokenID)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	return true, ended(ctx, tx, g, "provider.grant.retire")
}

// RetireByPlugin retires, as a plugin build is uninstalled, the unrevoked
// grants its grant enrollment created that have not lapsed, deletes their
// refresh tokens, and returns their credential version IDs.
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

// serialize orders tx behind provider writes, which change what uses a
// credential version and revoke versions, and behind every other transaction
// that ends a grant, by holding the installation row as they do.
func serialize(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT FROM olp.installation WHERE singleton FOR UPDATE")
	return err
}

// ended completes, in tx, the end of a due grant whose lapsed_at is now set:
// its refresh token is deleted, action is audited with the worker as the
// actor, and key authority advances, so gateways stop serving the grant's
// credential version within one authority poll.
func ended(ctx context.Context, tx pgx.Tx, g *dueGrant, action string) error {
	if err := secrets.Delete(ctx, tx, secrets.ProviderGrantRefresh, g.refreshTokenID); err != nil {
		return err
	}
	if err := audit.Insert(ctx, tx, audit.Entry{
		Action: action, ResourceType: "provider_credential", ResourceID: g.credentialID, Outcome: "success", UserAgentFamily: workerAgent,
	}); err != nil {
		return err
	}
	_, err := access.AdvanceAuthority(ctx, tx)
	return err
}

// Revoke ends the grant beneath a credential version as an operator revokes
// the version, in the revocation's transaction: a revoked version never
// serves again, so the grant's refresh token is deleted and nothing refreshes
// the grant again. A version without a grant has nothing to end.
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
