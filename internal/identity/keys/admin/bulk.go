package admin

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
)

const maxBulkAPIKeys = 50

type bulkAPIKeyTarget struct {
	ID   string `json:"id"`
	ETag string `json:"etag"`
}

type bulkAPIKeysRequest struct {
	Action string             `json:"action"`
	Items  []bulkAPIKeyTarget `json:"items"`
}

type bulkAPIKeySucceeded struct {
	ID        string     `json:"id"`
	ETag      string     `json:"etag"`
	PausedAt  *time.Time `json:"paused_at,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

type bulkAPIKeyFailed struct {
	ID     string `json:"id"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

type bulkAPIKeysResponse struct {
	Action            string                       `json:"action"`
	Succeeded         []bulkAPIKeySucceeded        `json:"succeeded"`
	Failed            []bulkAPIKeyFailed           `json:"failed"`
	RuntimeGeneration *release.AuthorityGeneration `json:"runtime_generation"`
}

func decodeBulkAPIKeysRequest(r *http.Request) (bulkAPIKeysRequest, error) {
	if strings.TrimSpace(r.Header.Get("Idempotency-Key")) == "" {
		return bulkAPIKeysRequest{}, problem.Fail(http.StatusBadRequest, "idempotency_key_required", "Provide an Idempotency-Key header.")
	}
	var raw bulkAPIKeysRequest
	if err := httpkit.Decode(r, &raw); err != nil {
		return bulkAPIKeysRequest{}, err
	}
	switch raw.Action {
	case "pause", "resume", "revoke":
	default:
		return bulkAPIKeysRequest{}, problem.Invalid("action", "Use pause, resume, or revoke.")
	}
	if len(raw.Items) == 0 || len(raw.Items) > maxBulkAPIKeys {
		return bulkAPIKeysRequest{}, problem.Invalid("items", "Select between 1 and 50 API keys.")
	}
	seen := make(map[string]struct{}, len(raw.Items))
	normalized := bulkAPIKeysRequest{
		Action: raw.Action,
		Items:  make([]bulkAPIKeyTarget, len(raw.Items)),
	}
	for i, item := range raw.Items {
		id, err := ids.Parse(item.ID)
		if err != nil {
			return bulkAPIKeysRequest{}, problem.Invalid("items", "Each item requires a valid API key UUID.")
		}
		etag, err := ids.Parse(item.ETag)
		if err != nil {
			return bulkAPIKeysRequest{}, problem.Invalid("items", "Each item requires a valid ETag UUID.")
		}
		if _, dup := seen[id]; dup {
			return bulkAPIKeysRequest{}, problem.Invalid("items", "Duplicate API key ID in bulk request.")
		}
		seen[id] = struct{}{}
		normalized.Items[i] = bulkAPIKeyTarget{ID: id, ETag: etag}
	}
	return normalized, nil
}

func bulkTransitionDecision(action string, key storedKey, now time.Time) error {
	switch action {
	case "pause":
		return pauseDecision(key, now)
	case "resume":
		return resumeDecision(key, now)
	case "revoke":
		if key.revoked != nil {
			return problem.Fail(http.StatusConflict, "api_key_revoked", "This key is already revoked.")
		}
		return nil
	default:
		return problem.Invalid("action", "Use pause, resume, or revoke.")
	}
}

func bulkAuditAction(action string) string {
	switch action {
	case "pause":
		return auditActionPause
	case "resume":
		return auditActionResume
	default:
		return auditActionRevoke
	}
}

func bulkFailureFor(id string, err error) bulkAPIKeyFailed {
	p, _ := httpkit.ProblemFor(err)
	return bulkAPIKeyFailed{
		ID:     id,
		Status: p.Status,
		Code:   p.Code,
		Detail: p.Detail,
	}
}

func (a *API) bulkAPIKeys(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	req, err := decodeBulkAPIKeysRequest(r)
	if err != nil {
		return httpkit.Reply{}, err
	}

	sortedTargets := slices.Clone(req.Items)
	slices.SortFunc(sortedTargets, func(x, y bulkAPIKeyTarget) int {
		return cmp.Compare(x.ID, y.ID)
	})

	var plan access.WritePlan
	for _, target := range sortedTargets {
		plan = plan.And(access.ProjectRow("api_keys", target.ID))
	}
	plan = plan.Authority()

	return access.Mutate(a.server, r, plan, req, access.Unlocked, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		reply, err := applyBulkAPIKeys(r.Context(), tx, r, p, req, sortedTargets)
		return reply, access.Event{}, err
	})
}

func applyBulkAPIKeys(ctx context.Context, tx pgx.Tx, r *http.Request, p authz.Principal, req bulkAPIKeysRequest, sortedTargets []bulkAPIKeyTarget) (httpkit.Reply, error) {
	now := time.Now()
	type eligibleKey struct {
		target bulkAPIKeyTarget
		key    storedKey
	}

	targetIDs := make([]string, len(sortedTargets))
	for i, target := range sortedTargets {
		targetIDs[i] = target.ID
	}

	rows, err := tx.Query(ctx, `SELECT id::text,etag::text,name,revoked_at,project_id::text,paused_at,expires_at
 FROM olp.api_keys WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`, targetIDs)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()
	keysByID := make(map[string]storedKey, len(sortedTargets))
	for rows.Next() {
		var key storedKey
		if err := rows.Scan(&key.id, &key.etag, &key.name, &key.revoked, &key.project, &key.paused, &key.expires); err != nil {
			return httpkit.Reply{}, err
		}
		keysByID[key.id] = key
	}
	if err := rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	rows.Close()

	failuresByID := make(map[string]bulkAPIKeyFailed)
	eligible := make([]eligibleKey, 0, len(sortedTargets))

	for _, target := range sortedTargets {
		key, exists := keysByID[target.ID]
		if !exists {
			failuresByID[target.ID] = bulkAPIKeyFailed{
				ID:     target.ID,
				Status: http.StatusNotFound,
				Code:   "not_found",
				Detail: "The API key was not found.",
			}
			continue
		}
		if err := p.Project(key.project, authz.Change); err != nil {
			failuresByID[target.ID] = bulkFailureFor(target.ID, err)
			continue
		}
		if key.etag != target.ETag {
			failuresByID[target.ID] = bulkAPIKeyFailed{
				ID:     target.ID,
				Status: http.StatusPreconditionFailed,
				Code:   "etag_mismatch",
				Detail: "This record changed. Reload it before saving.",
			}
			continue
		}
		if err := bulkTransitionDecision(req.Action, key, now); err != nil {
			failuresByID[target.ID] = bulkFailureFor(target.ID, err)
			continue
		}
		eligible = append(eligible, eligibleKey{target: target, key: key})
	}

	succeededByID := make(map[string]bulkAPIKeySucceeded, len(eligible))
	var generationPtr *release.AuthorityGeneration

	if len(eligible) > 0 {
		generation, err := release.AdvanceAuthority(ctx, tx)
		if err != nil {
			return httpkit.Reply{}, err
		}
		generationPtr = &generation
		auditAction := bulkAuditAction(req.Action)

		eligibleIDs := make([]string, len(eligible))
		eligibleETags := make([]string, len(eligible))
		auditItems := make([]access.AuditItem, len(eligible))
		for i, entry := range eligible {
			etag := ids.New()
			eligibleIDs[i] = entry.key.id
			eligibleETags[i] = etag
			succeededByID[entry.key.id] = bulkAPIKeySucceeded{ID: entry.key.id, ETag: etag}
			auditItems[i] = access.AuditItem{
				Action:    auditAction,
				Resource:  "api_key",
				ID:        entry.key.id,
				Outcome:   "success",
				ProjectID: entry.key.project,
			}
		}

		switch req.Action {
		case "pause":
			updateRows, err := tx.Query(ctx, `UPDATE olp.api_keys AS k
 SET paused_at=now(),paused_authority_sequence=$1,etag=u.etag
 FROM unnest($2::uuid[],$3::uuid[]) AS u(id,etag)
 WHERE k.id=u.id
 RETURNING k.id::text,k.paused_at`, generation.Sequence, eligibleIDs, eligibleETags)
			if err != nil {
				return httpkit.Reply{}, err
			}
			defer updateRows.Close()
			for updateRows.Next() {
				var id string
				var pausedAt *time.Time
				if err := updateRows.Scan(&id, &pausedAt); err != nil {
					return httpkit.Reply{}, err
				}
				result := succeededByID[id]
				result.PausedAt = pausedAt
				succeededByID[id] = result
			}
			if err := updateRows.Err(); err != nil {
				return httpkit.Reply{}, err
			}
			updateRows.Close()
		case "resume":
			if _, err := tx.Exec(ctx, `UPDATE olp.api_keys AS k
 SET paused_at=NULL,paused_authority_sequence=NULL,etag=u.etag
 FROM unnest($1::uuid[],$2::uuid[]) AS u(id,etag)
 WHERE k.id=u.id`, eligibleIDs, eligibleETags); err != nil {
				return httpkit.Reply{}, err
			}
		case "revoke":
			updateRows, err := tx.Query(ctx, `UPDATE olp.api_keys AS k
 SET revoked_at=now(),etag=u.etag
 FROM unnest($1::uuid[],$2::uuid[]) AS u(id,etag)
 WHERE k.id=u.id
 RETURNING k.id::text,k.revoked_at`, eligibleIDs, eligibleETags)
			if err != nil {
				return httpkit.Reply{}, err
			}
			defer updateRows.Close()
			for updateRows.Next() {
				var id string
				var revokedAt *time.Time
				if err := updateRows.Scan(&id, &revokedAt); err != nil {
					return httpkit.Reply{}, err
				}
				result := succeededByID[id]
				result.RevokedAt = revokedAt
				succeededByID[id] = result
			}
			if err := updateRows.Err(); err != nil {
				return httpkit.Reply{}, err
			}
			updateRows.Close()
			if err := secrets.Delete(ctx, tx, secrets.RotatedAPIKeySecret, eligibleIDs...); err != nil {
				return httpkit.Reply{}, err
			}
		}

		if err := access.AuditBatch(ctx, tx, r, p.Actor(), auditItems); err != nil {
			return httpkit.Reply{}, err
		}
	}

	succeeded := make([]bulkAPIKeySucceeded, 0, len(succeededByID))
	failed := make([]bulkAPIKeyFailed, 0, len(failuresByID))
	for _, item := range req.Items {
		if ok, exists := succeededByID[item.ID]; exists {
			succeeded = append(succeeded, ok)
		} else if fail, exists := failuresByID[item.ID]; exists {
			failed = append(failed, fail)
		}
	}

	reply := bulkAPIKeysResponse{
		Action:            req.Action,
		Succeeded:         succeeded,
		Failed:            failed,
		RuntimeGeneration: generationPtr,
	}
	return httpkit.OK(reply), nil
}
