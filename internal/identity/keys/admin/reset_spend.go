package admin

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/release"
)

type resetSpendRequest struct {
	Model *string `json:"model,omitempty"`
}

func decodeResetSpend(r *http.Request) (string, error) {
	if r.ContentLength == 0 {
		return "", nil
	}
	var raw json.RawMessage
	if err := httpkit.DecodeUnique(r, &raw); err != nil {
		return "", err
	}
	// Do not interpret misspelled or duplicate model filters as a key-wide reset.
	doc, err := oif.ParseJSON(raw, oif.Limits{MaxNodes: 2})
	if err != nil || doc.Root().Kind() != oif.Object {
		return "", problem.Invalid("model", "Send an object with at most one model filter.")
	}
	value, found := doc.Root().Lookup("model")
	if doc.Root().Len() == 0 || (found && value.Kind() == oif.Null) {
		return "", nil
	}
	text, ok := value.Text()
	model := strings.TrimSpace(text)
	if !ok || !authority.ValidModelIdentifier(model) {
		return "", problem.Invalid("model", "Use a valid upstream model identifier or omit model to reset total key spend.")
	}
	return model, nil
}

func (a *API) resetAPIKeySpend(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	model, err := decodeResetSpend(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	resetAt := time.Now().UTC()
	var snapshots []limits.Snapshot
	reply, err := access.Mutate(a.server, r, access.ProjectRow("api_keys", id).Authority(), resetSpendRequest{Model: nonEmptyPtr(model)}, func(tx pgx.Tx, p authz.Principal) (storedKey, error) {
		return lockKey(r, tx, p, id, false)
	}, func(tx pgx.Tx, _ authz.Principal, key storedKey) (httpkit.Reply, access.Event, error) {
		if err := key.live(r, "A revoked key's spend cannot be reset."); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		var resetErr error
		snapshots, resetErr = ledger.ResetKeySpend(r.Context(), tx, key.id, model, resetAt)
		if resetErr != nil {
			return httpkit.Reply{}, access.Event{}, resetErr
		}
		etag := ids.New()
		if _, err := tx.Exec(r.Context(), `UPDATE olp.api_keys SET etag=$1 WHERE id=$2`, etag, key.id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.AdvanceKeyAuthority(r.Context(), tx, key.id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		body := map[string]any{
			"id":                 key.id,
			"etag":               etag,
			"spend_reset_at":     resetAt,
			"runtime_generation": generation,
		}
		if model != "" {
			body["model"] = model
		}
		return httpkit.Detail(body, etag), keyEvent(auditActionResetSpend, key.id), nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}
	if a.spendRefresher != nil && len(snapshots) > 0 {
		if err := a.spendRefresher.InstallResetSnapshots(r.Context(), snapshots); err != nil {
			return httpkit.Reply{}, problem.Fail(http.StatusServiceUnavailable, "spend_reset_refresh_failed", "Spend reset was recorded, but live rate-limit counters could not be refreshed immediately; retry or wait for reconciliation.")
		}
	}
	return reply, nil
}

func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
