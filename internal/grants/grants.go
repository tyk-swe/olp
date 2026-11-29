// Package grants holds grants beneath immutable credential versions and runs
// grant enrollment through provider plugins.
//
// A grant is rotating upstream authorization a provider plugin obtains for an
// operator's upstream account. Grant enrollment creates an ordinary credential
// version that records the plugin, the observed principal and the grant facts,
// and holds the grant beneath it. The version's secret, under the
// provider_credential purpose, is a connectors.GrantCredential: the current
// access token and the facts, which is all the credential source serves
// gateways. The refresh token is kept apart under secrets.ProviderGrantRefresh,
// which gateway code never reads.
package grants

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/plugin/abi"
)

// Bounds on what a plugin may hand OLP to hold.
const (
	maxToken     = 16 << 10
	maxPrincipal = 256
	maxFact      = 2048
	maxExpiresIn = 10 * 365 * 24 * 60 * 60
)

// Store persists the grant beneath an already-inserted provider credential
// version, storing its served access token and optional refresh token.
func Store(ctx context.Context, tx pgx.Tx, a *access.Server, credentialID, digest, profileID string, grant abi.Grant) error {
	served, err := json.Marshal(connectors.GrantCredential{PluginDigest: digest, ProfileID: profileID, AccessToken: grant.AccessToken, Facts: grant.Facts})
	if err != nil {
		return err
	}
	if err = a.Keys.Store(ctx, tx, a.Installation, credentialID, secrets.ProviderCredential, served, nil); err != nil {
		return err
	}
	var refresh *string
	if grant.RefreshToken != "" {
		refresh = new(ids.New())
		if err = a.Keys.Store(ctx, tx, a.Installation, *refresh, secrets.ProviderGrantRefresh, []byte(grant.RefreshToken), nil); err != nil {
			return err
		}
	}
	expires, refreshAt := schedule(time.Now(), grant.ExpiresIn, refresh != nil)
	_, err = tx.Exec(ctx, "INSERT INTO olp.provider_grants(credential_id,refresh_token_id,expires_at,refresh_at) VALUES($1,$2,$3,$4)", credentialID, refresh, expires, refreshAt)
	return err
}

// RequestRefresh asks workers to refresh the grant beneath a credential
// version at once, because the upstream refused the access token of its
// generation. It changes nothing once a refresh replaced that token, while a
// refresh is in flight or backs off, or when the grant can't be refreshed,
// such as a lapsed grant.
func RequestRefresh(ctx context.Context, db *pgxpool.Pool, credentialID string, generation int64) error {
	_, err := db.Exec(ctx, `UPDATE olp.provider_grants SET refresh_at=now()
		WHERE credential_id=$1 AND generation=$2 AND refresh_token_id IS NOT NULL AND refresh_attempt_id IS NULL
			AND refresh_failures=0 AND (refresh_at IS NULL OR refresh_at>now())`,
		credentialID, generation)
	return err
}

// validate checks that a grant a plugin reported for a profile is one OLP can
// hold and place, and gives it an empty fact set when the profile declares
// none.
func validate(declared *abi.GrantAuthentication, grant *abi.Grant) error {
	if err := validateTokens(*grant); err != nil {
		return err
	}
	if !text(grant.Principal, 1, maxPrincipal) {
		return fmt.Errorf("it names no observed principal of at most %d bytes without control characters", maxPrincipal)
	}
	if grant.Facts == nil {
		grant.Facts = map[string]string{}
	}
	for name, value := range grant.Facts {
		if !slices.Contains(declared.Facts, name) {
			return fmt.Errorf("it reports grant fact %q, which the profile does not declare", name)
		}
		if !text(value, 0, maxFact) {
			return fmt.Errorf("grant fact %q exceeds %d bytes or has control characters", name, maxFact)
		}
	}
	for _, name := range declared.Facts {
		if _, reported := grant.Facts[name]; !reported {
			return fmt.Errorf("it does not report grant fact %q, which the profile declares", name)
		}
	}
	return nil
}

// validateTokens checks that OLP can hold a grant's tokens and place its
// access token in a header.
func validateTokens(grant abi.Grant) error {
	return ValidateTokenMaterial(grant.AccessToken, grant.RefreshToken, grant.ExpiresIn)
}

func ValidateTokenMaterial(accessToken, refreshToken string, expiresIn int64) error {
	switch {
	case accessToken == "" || len(accessToken) > maxToken || strings.ContainsAny(accessToken, "\r\n\x00"):
		return fmt.Errorf("access token is empty, exceeds 16 KiB or cannot be sent in a header")
	case len(refreshToken) > maxToken:
		return fmt.Errorf("refresh token exceeds 16 KiB")
	case expiresIn < 0 || expiresIn > maxExpiresIn:
		return fmt.Errorf("expiry must be within ten years")
	}
	return nil
}

func text(value string, least, most int) bool {
	return len(value) >= least && len(value) <= most && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

const LiveCondition = "g.lapsed_at IS NULL AND (g.expires_at IS NULL OR g.expires_at>now())"
