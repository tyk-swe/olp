package keys

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

const (
	MaxActiveOverlaps               = 8
	MinAutoRotateOverlapSeconds     = 60
	MaxAutoRotateOverlapSeconds     = 86400
	DefaultAutoRotateOverlapSeconds = 86400
)

var (
	ErrOverlapLimitReached   = errors.New("maximum active overlap secrets reached")
	ErrRotatedSecretNotFound = errors.New("no unclaimed rotated secret exists")
	ErrRotatedSecretExpired  = errors.New("rotated secret claim window has expired")
	ErrSecretStoreRequired   = errors.New("secret key ring is required for sealed secret handoff")
)

type RotationRequest struct {
	KeyID             string
	OverlapSeconds    int
	Policy            []byte
	UpdateBudgetGroup bool
	BudgetGroupID     *string
	SealForClaim      bool
}

type RotationResult struct {
	KeyID            string
	ETag             string
	LookupID         string
	Secret           string
	RotatedAt        time.Time
	OverlapExpiresAt *time.Time
	ClaimExpiresAt   *time.Time
}

type ClaimedSecret struct {
	KeyID            string
	ETag             string
	LookupID         string
	Secret           string
	RotatedAt        *time.Time
	OverlapExpiresAt *time.Time
}

// Rotator performs API key secret rotation, overlap insertion, sealed one-time
// handoff storage, and runtime authority advancement inside a caller-managed
// transaction.
type Rotator struct {
	Auth             *secrets.AuthKey
	Keys             *secrets.KeyRing
	Installation     string
	AdvanceAuthority func(ctx context.Context, tx pgx.Tx, keyID string) error
}

// OverlapPreviousSecret purges expired overlaps (or all overlaps when seconds
// is 0) and records the current key digest as an active overlap secret.
func OverlapPreviousSecret(ctx context.Context, tx pgx.Tx, keyID string, seconds int) (*time.Time, error) {
	if _, err := tx.Exec(ctx, "DELETE FROM olp.api_key_overlaps WHERE api_key_id=$1 AND (expires_at<=now() OR $2=0)", keyID, seconds); err != nil {
		return nil, err
	}
	if seconds == 0 {
		return nil, nil
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM olp.api_key_overlaps WHERE api_key_id=$1", keyID).Scan(&count); err != nil {
		return nil, err
	}
	if count >= MaxActiveOverlaps {
		return nil, ErrOverlapLimitReached
	}
	var until *time.Time
	err := tx.QueryRow(ctx, `INSERT INTO olp.api_key_overlaps(lookup_id,api_key_id,digest,expires_at)
     SELECT lookup_id,id,digest,LEAST(now()+make_interval(secs=>$2),expires_at) FROM olp.api_keys WHERE id=$1 RETURNING expires_at`, keyID, seconds).Scan(&until)
	return until, err
}

// RotateTx rotates the secret for a locked olp.api_keys row inside tx.
func (r Rotator) RotateTx(ctx context.Context, tx pgx.Tx, req RotationRequest) (RotationResult, error) {
	if req.SealForClaim && (r.Keys == nil || r.Installation == "") {
		return RotationResult{}, ErrSecretStoreRequired
	}
	overlapUntil, err := OverlapPreviousSecret(ctx, tx, req.KeyID, req.OverlapSeconds)
	if err != nil {
		return RotationResult{}, err
	}
	etag, lookup := ids.New(), secrets.Token()
	secret := "olp_" + lookup + "_" + secrets.Token()
	digest := r.Auth.Digest(secrets.APIKeyDigest, secret)

	var rotatedAt time.Time
	switch {
	case len(req.Policy) > 0 && req.UpdateBudgetGroup:
		err = tx.QueryRow(ctx,
			"UPDATE olp.api_keys SET limit_lookup_id=COALESCE(limit_lookup_id,lookup_id),lookup_id=$1,digest=$2,etag=$3,rotated_at=now(),policy=$4,budget_group_id=$5 WHERE id=$6 RETURNING rotated_at",
			lookup, digest, etag, req.Policy, req.BudgetGroupID, req.KeyID).Scan(&rotatedAt)
	case len(req.Policy) > 0:
		err = tx.QueryRow(ctx,
			"UPDATE olp.api_keys SET limit_lookup_id=COALESCE(limit_lookup_id,lookup_id),lookup_id=$1,digest=$2,etag=$3,rotated_at=now(),policy=$4 WHERE id=$5 RETURNING rotated_at",
			lookup, digest, etag, req.Policy, req.KeyID).Scan(&rotatedAt)
	default:
		err = tx.QueryRow(ctx,
			"UPDATE olp.api_keys SET limit_lookup_id=COALESCE(limit_lookup_id,lookup_id),lookup_id=$1,digest=$2,etag=$3,rotated_at=now() WHERE id=$4 RETURNING rotated_at",
			lookup, digest, etag, req.KeyID).Scan(&rotatedAt)
	}
	if err != nil {
		return RotationResult{}, err
	}

	var claimUntil *time.Time
	if req.SealForClaim {
		if overlapUntil == nil {
			fallback := rotatedAt.Add(time.Duration(req.OverlapSeconds) * time.Second)
			claimUntil = &fallback
		} else {
			t := *overlapUntil
			claimUntil = &t
		}
		if err := r.Keys.Store(ctx, tx, r.Installation, req.KeyID, secrets.RotatedAPIKeySecret, []byte(secret), claimUntil); err != nil {
			return RotationResult{}, err
		}
	} else {
		// Manual rotation returns the new secret directly; clear any stale
		// unclaimed secret from an earlier automatic rotation.
		if err := secrets.Delete(ctx, tx, secrets.RotatedAPIKeySecret, req.KeyID); err != nil {
			return RotationResult{}, err
		}
	}

	if r.AdvanceAuthority != nil {
		if err := r.AdvanceAuthority(ctx, tx, req.KeyID); err != nil {
			return RotationResult{}, err
		}
	}
	return RotationResult{
		KeyID:            req.KeyID,
		ETag:             etag,
		LookupID:         lookup,
		Secret:           secret,
		RotatedAt:        rotatedAt,
		OverlapExpiresAt: overlapUntil,
		ClaimExpiresAt:   claimUntil,
	}, nil
}

// ClaimRotatedSecret atomically unseals and deletes a pending auto-rotated
// secret for a locked API key row inside tx.
func (r Rotator) ClaimRotatedSecret(ctx context.Context, tx pgx.Tx, keyID, etag, lookupID string, rotatedAt *time.Time) (ClaimedSecret, error) {
	if r.Keys == nil || r.Installation == "" {
		return ClaimedSecret{}, ErrSecretStoreRequired
	}
	var version int
	var ciphertext []byte
	var expiresAt *time.Time
	var expired bool
	err := tx.QueryRow(ctx, `SELECT key_version, ciphertext, expires_at, (expires_at IS NOT NULL AND expires_at <= now())
 FROM olp.secrets
 WHERE id=$1 AND purpose=$2
 FOR UPDATE`, keyID, secrets.RotatedAPIKeySecret).Scan(&version, &ciphertext, &expiresAt, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return ClaimedSecret{}, ErrRotatedSecretNotFound
	}
	if err != nil {
		return ClaimedSecret{}, err
	}
	if err := secrets.Delete(ctx, tx, secrets.RotatedAPIKeySecret, keyID); err != nil {
		return ClaimedSecret{}, err
	}
	if expired {
		return ClaimedSecret{}, ErrRotatedSecretExpired
	}
	plain, err := r.Keys.Open(r.Installation, secrets.RotatedAPIKeySecret, keyID, version, ciphertext)
	if err != nil {
		return ClaimedSecret{}, err
	}
	return ClaimedSecret{
		KeyID:            keyID,
		ETag:             etag,
		LookupID:         lookupID,
		Secret:           string(plain),
		RotatedAt:        rotatedAt,
		OverlapExpiresAt: expiresAt,
	}, nil
}
