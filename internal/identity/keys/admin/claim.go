package admin

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/keys"
)

func (a *API) claimRotatedAPIKeySecret(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return a.claimRotatedSecret(r, false)
}

func (a *API) claimRotatedPersonalAPIKeySecret(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return a.claimRotatedSecret(r, true)
}

func (a *API) claimRotatedSecret(r *http.Request, personal bool) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if a.keys == nil || a.installation == "" {
		return httpkit.Reply{}, problem.Fail(503, "secret_store_unavailable", "Rotated secret claiming is not available.")
	}
	// Use Transact (not Mutate) so the one-time plaintext secret is never
	// persisted in olp.mutation_replays and a second call always returns 404/410.
	return access.Transact(a.server, r, access.ProjectRow("api_keys", id), func(tx pgx.Tx, p authz.Principal) (storedKey, error) {
		key, err := lockKey(r, tx, p, id, personal)
		if err == nil && key.managed {
			return storedKey{}, problem.Fail(409, "workload_managed", "Workload principals do not have API secrets to claim.")
		}
		return key, err
	}, func(tx pgx.Tx, _ authz.Principal, key storedKey) (httpkit.Reply, access.Event, error) {
		if key.revoked != nil {
			return httpkit.Reply{}, access.Event{}, problem.Fail(409, "api_key_revoked", "This key is already revoked.")
		}
		rotator := keys.Rotator{Auth: a.auth, Keys: a.keys, Installation: a.installation}
		claimed, err := rotator.ClaimRotatedSecret(r.Context(), tx, key.id, key.etag, key.lookupID, key.rotated)
		if errors.Is(err, keys.ErrRotatedSecretNotFound) {
			return httpkit.Reply{}, access.Event{}, problem.Fail(404, "not_found", "No unclaimed rotated secret is available for this API key.")
		}
		if errors.Is(err, keys.ErrRotatedSecretExpired) {
			return httpkit.Reply{}, access.Event{}, problem.Fail(410, "rotated_secret_expired", "The rotated secret claim window has expired.")
		}
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		action := "api_key.claim_rotated_secret"
		if personal {
			action = "api_key.personal.claim_rotated_secret"
		}
		event := keyEvent(action, key.id)
		event.After = map[string]any{
			"lookup_id":          claimed.LookupID,
			"rotated_at":         claimed.RotatedAt,
			"overlap_expires_at": claimed.OverlapExpiresAt,
		}
		body := map[string]any{
			"id":                 claimed.KeyID,
			"etag":               claimed.ETag,
			"lookup_id":          claimed.LookupID,
			"secret":             claimed.Secret,
			"rotated_at":         claimed.RotatedAt,
			"overlap_expires_at": claimed.OverlapExpiresAt,
		}
		return httpkit.Detail(body, claimed.ETag), event, nil
	})
}
