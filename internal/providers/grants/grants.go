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
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/grants"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/plugin/abi"
)

const (
	maxPrincipal = 256
	maxFact      = 2048
)

func Store(ctx context.Context, tx pgx.Tx, store secrets.SecretStore, credentialID, digest, profileID string, grant abi.Grant) error {
	served, err := json.Marshal(connectors.GrantCredential{PluginDigest: digest, ProfileID: profileID, AccessToken: grant.AccessToken, Facts: grant.Facts})
	if err != nil {
		return err
	}
	if err = store.Keys.Store(ctx, tx, store.Installation, credentialID, secrets.ProviderCredential, served, nil); err != nil {
		return err
	}
	var refresh *string
	if grant.RefreshToken != "" {
		refresh = new(ids.New())
		if err = store.Keys.Store(ctx, tx, store.Installation, *refresh, secrets.ProviderGrantRefresh, []byte(grant.RefreshToken), nil); err != nil {
			return err
		}
	}
	expires, refreshAt := scheduleForProfile(profileID, credentialID, time.Now(), grant.ExpiresIn, refresh != nil)
	_, err = tx.Exec(ctx, "INSERT INTO olp.provider_grants(credential_id,refresh_token_id,expires_at,refresh_at) VALUES($1,$2,$3,$4)", credentialID, refresh, expires, refreshAt)
	return err
}

func RequestRefresh(ctx context.Context, db *pgxpool.Pool, credentialID string, generation int64) error {
	_, err := db.Exec(ctx, `UPDATE olp.provider_grants SET refresh_at=now()
		WHERE credential_id=$1 AND generation=$2 AND refresh_token_id IS NOT NULL AND refresh_attempt_id IS NULL
			AND refresh_failures=0 AND (refresh_at IS NULL OR refresh_at>now())`,
		credentialID, generation)
	return err
}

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

func validateTokens(grant abi.Grant) error {
	return grants.ValidateTokenMaterial(grant.AccessToken, grant.RefreshToken, grant.ExpiresIn)
}

func text(value string, least, most int) bool {
	return len(value) >= least && len(value) <= most && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}
