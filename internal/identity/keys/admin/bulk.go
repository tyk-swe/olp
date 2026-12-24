package admin

import (
	"cmp"
	"errors"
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
		return "api_key.pause"
	case "resume":
		return "api_key.resume"
	default:
		return "api_key.revoke"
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
		now := time.Now()
		type eligibleKey struct {
			target bulkAPIKeyTarget
			key    storedKey
		}

		failuresByID := make(map[string]bulkAPIKeyFailed)
		eligible := make([]eligibleKey, 0, len(sortedTargets))

		for _, target := range sortedTargets {
			var key storedKey
			key.id = target.ID
			err := tx.QueryRow(r.Context(), `SELECT etag::text,name,revoked_at,project_id::text,paused_at,expires_at
 FROM olp.api_keys WHERE id=$1 FOR UPDATE`, target.ID).Scan(&key.etag, &key.name, &key.revoked, &key.project, &key.paused, &key.expires)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					failuresByID[target.ID] = bulkAPIKeyFailed{
						ID:     target.ID,
						Status: http.StatusNotFound,
						Code:   "not_found",
						Detail: "The API key was not found.",
					}
					continue
				}
				return httpkit.Reply{}, access.Event{}, err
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
			generation, err := release.AdvanceAuthority(r.Context(), tx)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			generationPtr = &generation
			auditAction := bulkAuditAction(req.Action)

			for _, entry := range eligible {
				etag := ids.New()
				result := bulkAPIKeySucceeded{ID: entry.key.id, ETag: etag}

				switch req.Action {
				case "pause":
					var pausedAt *time.Time
					if err := tx.QueryRow(r.Context(), `UPDATE olp.api_keys SET paused_at=now(),paused_authority_sequence=$1,etag=$2 WHERE id=$3 RETURNING paused_at`,
						generation.Sequence, etag, entry.key.id).Scan(&pausedAt); err != nil {
						return httpkit.Reply{}, access.Event{}, err
					}
					result.PausedAt = pausedAt
				case "resume":
					if _, err := tx.Exec(r.Context(), `UPDATE olp.api_keys SET paused_at=NULL,paused_authority_sequence=NULL,etag=$1 WHERE id=$2`,
						etag, entry.key.id); err != nil {
						return httpkit.Reply{}, access.Event{}, err
					}
				case "revoke":
					var revokedAt *time.Time
					if err := tx.QueryRow(r.Context(), `UPDATE olp.api_keys SET revoked_at=now(),etag=$1 WHERE id=$2 RETURNING revoked_at`,
						etag, entry.key.id).Scan(&revokedAt); err != nil {
						return httpkit.Reply{}, access.Event{}, err
					}
					result.RevokedAt = revokedAt
				}

				if err := access.AuditForProject(r.Context(), tx, r, p.Actor(), auditAction, "api_key", entry.key.id, "success", entry.key.project); err != nil {
					return httpkit.Reply{}, access.Event{}, err
				}
				succeededByID[entry.key.id] = result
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
		return httpkit.OK(reply), access.Event{}, nil
	})
}
