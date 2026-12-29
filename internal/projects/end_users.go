package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/release"
)

const maxBulkProjectEndUsers = 500

type projectEndUserRecord struct {
	EndUserDigest   string                    `json:"end_user_digest"`
	LimitTemplate   *string                   `json:"limit_template"`
	Limits          authority.AdmissionLimits `json:"limits"`
	EffectiveLimits authority.AdmissionLimits `json:"effective_limits"`
	Blocked         bool                      `json:"blocked"`
	ETag            string                    `json:"etag"`
	CreatedAt       string                    `json:"created_at"`
	UpdatedAt       string                    `json:"updated_at"`
}

type projectEndUserUpsertInput struct {
	EndUserID     *string                    `json:"end_user_id,omitempty"`
	EndUserDigest *string                    `json:"end_user_digest,omitempty"`
	LimitTemplate *string                    `json:"limit_template,omitempty"`
	Limits        *authority.AdmissionLimits `json:"limits,omitempty"`
	Blocked       bool                       `json:"blocked,omitempty"`
}

type projectEndUserPutInput struct {
	LimitTemplate *string                    `json:"limit_template,omitempty"`
	Limits        *authority.AdmissionLimits `json:"limits,omitempty"`
	Blocked       bool                       `json:"blocked,omitempty"`
}

type projectEndUserBulkInput struct {
	Items []projectEndUserUpsertInput `json:"items"`
}

// projectEndUserCanonical holds only the server-derived digest and normalized
// policy fields so raw end-user identifiers never enter persistence, audit
// logs, or idempotency replay storage.
type projectEndUserCanonical struct {
	EndUserDigest string                    `json:"end_user_digest"`
	LimitTemplate *string                   `json:"limit_template"`
	Limits        authority.AdmissionLimits `json:"limits"`
	Blocked       bool                      `json:"blocked"`
}

func resolveEndUserDigest(digestFn func(*string, string) string, projectID string, rawID, digest *string) (string, error) {
	hasRaw := rawID != nil && *rawID != ""
	hasDigest := digest != nil && *digest != ""
	if hasRaw && hasDigest {
		return "", problem.Invalid("end_user_id", "Provide either end_user_id or end_user_digest, not both.")
	}
	if !hasRaw && !hasDigest {
		return "", problem.Invalid("end_user_id", "Provide either end_user_id or end_user_digest.")
	}
	if hasRaw {
		if !authority.ValidEndUserIdentifier(*rawID) {
			return "", problem.Invalid("end_user_id", "Provide a valid end-user identifier.")
		}
		return digestFn(&projectID, *rawID), nil
	}
	if !attribution.ValidEndUserDigest(*digest) {
		return "", problem.Invalid("end_user_digest", "Use a 64-character lowercase SHA-256 hex digest.")
	}
	return *digest, nil
}

func normalizeEndUserUpsert(digest string, template *string, custom *authority.AdmissionLimits, blocked bool) (projectEndUserCanonical, error) {
	var cleanTemplate *string
	if template != nil {
		trimmed := strings.TrimSpace(*template)
		if trimmed != "" {
			cleanTemplate = &trimmed
		}
	}
	if err := authority.ValidateTemplateName(cleanTemplate); err != nil {
		return projectEndUserCanonical{}, err
	}
	var rawLimits authority.AdmissionLimits
	if custom != nil {
		rawLimits = *custom
	}
	normalizedLimits, err := rawLimits.Normalized()
	if err != nil {
		return projectEndUserCanonical{}, err
	}
	return projectEndUserCanonical{
		EndUserDigest: digest,
		LimitTemplate: ptr.Clone(cleanTemplate),
		Limits:        normalizedLimits,
		Blocked:       blocked,
	}, nil
}

func endUserDigestParam(r *http.Request) (string, error) {
	digest := r.PathValue("end_user_digest")
	if !attribution.ValidEndUserDigest(digest) {
		return "", problem.Fail(http.StatusBadRequest, "invalid_identifier", "Use a 64-character lowercase SHA-256 hex digest.")
	}
	return digest, nil
}

func compileEffectiveLimits(templates authority.LimitTemplates, template *string, custom authority.AdmissionLimits, blocked bool) authority.AdmissionLimits {
	compiled, err := authority.CompileProjectEndUserEntry(templates, template, custom, blocked)
	if err != nil || !compiled.HasLimits {
		return authority.AdmissionLimits{}
	}
	return compiled.Limits
}

func (s *Server) listProjectEndUsers(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = principal.Project(&projectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	p, err := httpkit.PageBy(r, "", func(raw string) (string, error) {
		if !attribution.ValidEndUserDigest(raw) {
			return "", errors.New("invalid digest cursor")
		}
		return raw, nil
	})
	if err != nil {
		return httpkit.Reply{}, err
	}

	query := r.URL.Query()
	var matchDigests []string
	if rawQ := strings.TrimSpace(query.Get("q")); rawQ != "" {
		if len(rawQ) > 256 {
			return httpkit.Reply{}, problem.Invalid("q", "Use a search query of at most 256 characters.")
		}
		if attribution.ValidEndUserDigest(rawQ) {
			matchDigests = append(matchDigests, rawQ)
		}
		if authority.ValidEndUserIdentifier(rawQ) {
			hashed := s.access.DigestEndUser(&projectID, rawQ)
			if !slices.Contains(matchDigests, hashed) {
				matchDigests = append(matchDigests, hashed)
			}
		}
	}

	var tierFilter *string
	if rawTier := strings.TrimSpace(query.Get("limit_template")); rawTier != "" {
		if !ids.ValidRouteSlug(rawTier) {
			return httpkit.Reply{}, problem.Invalid("limit_template", "Use a valid template name.")
		}
		tierFilter = &rawTier
	}

	var blockedFilter *bool
	if rawBlocked := strings.TrimSpace(query.Get("blocked")); rawBlocked != "" {
		switch rawBlocked {
		case "true":
			v := true
			blockedFilter = &v
		case "false":
			v := false
			blockedFilter = &v
		default:
			return httpkit.Reply{}, problem.Invalid("blocked", `Use "true" or "false".`)
		}
	}

	var templates authority.LimitTemplates
	if err = s.access.Pool.QueryRow(r.Context(), "SELECT COALESCE(limit_templates,'{}'::jsonb) FROM olp.projects WHERE id=$1", projectID).Scan(&templates); err != nil {
		return httpkit.Reply{}, err
	}

	if strings.TrimSpace(query.Get("q")) != "" && len(matchDigests) == 0 {
		return httpkit.OK(httpkit.ListBody[projectEndUserRecord]{Items: []projectEndUserRecord{}}), nil
	}

	rows, err := s.access.Pool.Query(r.Context(), `SELECT end_user_digest, limit_template, limits, blocked, etag::text, to_json(created_at)#>>'{}', to_json(updated_at)#>>'{}'
		FROM olp.project_end_users
		WHERE project_id = $1
		  AND ($2 = '' OR end_user_digest > $2)
		  AND ($3::text[] IS NULL OR end_user_digest = ANY($3))
		  AND ($4::text IS NULL OR limit_template = $4)
		  AND ($5::boolean IS NULL OR blocked = $5)
		ORDER BY end_user_digest ASC
		LIMIT $6`, projectID, p.Before, matchDigests, tierFilter, blockedFilter, p.Limit+1)
	if err != nil {
		return httpkit.Reply{}, err
	}
	defer rows.Close()

	items := make([]projectEndUserRecord, 0)
	for rows.Next() {
		var rec projectEndUserRecord
		var rawLimits []byte
		if err = rows.Scan(&rec.EndUserDigest, &rec.LimitTemplate, &rawLimits, &rec.Blocked, &rec.ETag, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
			return httpkit.Reply{}, err
		}
		if len(rawLimits) > 0 {
			if err = json.Unmarshal(rawLimits, &rec.Limits); err != nil {
				return httpkit.Reply{}, err
			}
		}
		rec.EffectiveLimits = compileEffectiveLimits(templates, rec.LimitTemplate, rec.Limits, rec.Blocked)
		items = append(items, rec)
	}
	if err = rows.Err(); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, p, func(item projectEndUserRecord) string { return item.EndUserDigest }), nil
}

func (s *Server) getProjectEndUser(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	digest, err := endUserDigestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if err = principal.Project(&projectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	var rec projectEndUserRecord
	var rawLimits []byte
	var templates authority.LimitTemplates
	err = s.access.Pool.QueryRow(r.Context(), `SELECT u.end_user_digest, u.limit_template, u.limits, u.blocked, u.etag::text, to_json(u.created_at)#>>'{}', to_json(u.updated_at)#>>'{}', COALESCE(p.limit_templates,'{}'::jsonb)
		FROM olp.project_end_users u
		JOIN olp.projects p ON p.id = u.project_id
		WHERE u.project_id = $1 AND u.end_user_digest = $2`, projectID, digest).Scan(&rec.EndUserDigest, &rec.LimitTemplate, &rawLimits, &rec.Blocked, &rec.ETag, &rec.CreatedAt, &rec.UpdatedAt, &templates)
	if err != nil {
		return httpkit.Reply{}, err
	}
	if len(rawLimits) > 0 {
		if err = json.Unmarshal(rawLimits, &rec.Limits); err != nil {
			return httpkit.Reply{}, err
		}
	}
	rec.EffectiveLimits = compileEffectiveLimits(templates, rec.LimitTemplate, rec.Limits, rec.Blocked)
	return httpkit.Detail(rec, rec.ETag), nil
}

func (s *Server) upsertProjectEndUser(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input projectEndUserUpsertInput
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	digest, err := resolveEndUserDigest(s.access.DigestEndUser, projectID, input.EndUserID, input.EndUserDigest)
	if err != nil {
		return httpkit.Reply{}, err
	}
	canonical, err := normalizeEndUserUpsert(digest, input.LimitTemplate, input.Limits, input.Blocked)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.applyProjectEndUserUpsert(r, projectID, canonical)
}

func (s *Server) putProjectEndUser(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	digest, err := endUserDigestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input projectEndUserPutInput
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	canonical, err := normalizeEndUserUpsert(digest, input.LimitTemplate, input.Limits, input.Blocked)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.applyProjectEndUserUpsert(r, projectID, canonical)
}

func (s *Server) applyProjectEndUserUpsert(r *http.Request, projectID string, canonical projectEndUserCanonical) (httpkit.Reply, error) {
	return access.Mutate(s.access, r, access.Row("projects", projectID).Authority(), canonical, func(tx pgx.Tx, p authz.Principal) (authority.LimitTemplates, error) {
		if err := p.Project(&projectID, authz.Change); err != nil {
			return nil, err
		}
		var templates authority.LimitTemplates
		if err := tx.QueryRow(r.Context(), "SELECT COALESCE(limit_templates,'{}'::jsonb) FROM olp.projects WHERE id=$1 FOR SHARE", projectID).Scan(&templates); err != nil {
			return nil, err
		}
		return templates, nil
	}, func(tx pgx.Tx, _ authz.Principal, templates authority.LimitTemplates) (httpkit.Reply, access.Event, error) {
		if canonical.LimitTemplate != nil {
			if _, err := templates.Resolve(canonical.LimitTemplate, authority.AdmissionLimits{}); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		existing, found, err := loadLockedProjectEndUser(r.Context(), tx, projectID, canonical.EndUserDigest)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if found {
			if err := httpkit.Match(r, existing.ETag); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		} else {
			if match := strings.TrimSpace(r.Header.Get("If-Match")); match != "" && match != "*" {
				return httpkit.Reply{}, access.Event{}, problem.Fail(http.StatusPreconditionFailed, "etag_mismatch", "This record changed. Reload it before saving.")
			}
		}
		rec, err := writeProjectEndUser(r.Context(), tx, projectID, canonical, templates)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err = release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		status := http.StatusOK
		location := ""
		var before any
		if !found {
			status = http.StatusCreated
			location = "/api/v1/projects/" + projectID + "/end-users/" + canonical.EndUserDigest
		} else {
			before = projectEndUserCanonical{
				EndUserDigest: existing.EndUserDigest,
				LimitTemplate: existing.LimitTemplate,
				Limits:        existing.Limits,
				Blocked:       existing.Blocked,
			}
		}
		reply := httpkit.Reply{Status: status, Location: location, ETag: rec.ETag, Body: rec}
		event := access.Event{
			Action:   "project.end_user.upsert",
			Resource: "project_end_user",
			ID:       canonical.EndUserDigest,
			Project:  &projectID,
			Before:   before,
			After:    canonical,
		}
		return reply, event, nil
	})
}

func (s *Server) deleteProjectEndUser(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	digest, err := endUserDigestParam(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Remove(s.access, r, access.Row("projects", projectID).Authority(), map[string]string{"project_id": projectID, "end_user_digest": digest}, func(tx pgx.Tx, p authz.Principal) (projectEndUserRecord, error) {
		if err := p.Project(&projectID, authz.Change); err != nil {
			return projectEndUserRecord{}, err
		}
		existing, found, err := loadLockedProjectEndUser(r.Context(), tx, projectID, digest)
		if err != nil {
			return projectEndUserRecord{}, err
		}
		if !found {
			return projectEndUserRecord{}, pgx.ErrNoRows
		}
		return existing, nil
	}, func(tx pgx.Tx, _ authz.Principal, existing projectEndUserRecord) (httpkit.Reply, access.Event, error) {
		if err := httpkit.Match(r, existing.ETag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := prepareProjectEndUserAccount(r.Context(), tx, projectID, digest, nil, nil); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := tx.Exec(r.Context(), "DELETE FROM olp.project_end_users WHERE project_id=$1 AND end_user_digest=$2", projectID, digest); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		before := projectEndUserCanonical{
			EndUserDigest: existing.EndUserDigest,
			LimitTemplate: existing.LimitTemplate,
			Limits:        existing.Limits,
			Blocked:       existing.Blocked,
		}
		return httpkit.Reply{Status: http.StatusNoContent}, access.Event{
			Action:   "project.end_user.delete",
			Resource: "project_end_user",
			ID:       digest,
			Project:  &projectID,
			Before:   before,
		}, nil
	})
}

func (s *Server) bulkUpsertProjectEndUsers(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	projectID, err := httpkit.IDParam(r, "project_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var input projectEndUserBulkInput
	if err = httpkit.DecodeUnique(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	canonicalItems, err := normalizeBulkProjectEndUsers(s.access.DigestEndUser, projectID, input.Items)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(s.access, r, access.Row("projects", projectID).Authority(), canonicalItems, func(tx pgx.Tx, p authz.Principal) (authority.LimitTemplates, error) {
		if err := p.Project(&projectID, authz.Change); err != nil {
			return nil, err
		}
		var templates authority.LimitTemplates
		if err := tx.QueryRow(r.Context(), "SELECT COALESCE(limit_templates,'{}'::jsonb) FROM olp.projects WHERE id=$1 FOR SHARE", projectID).Scan(&templates); err != nil {
			return nil, err
		}
		return templates, nil
	}, func(tx pgx.Tx, _ authz.Principal, templates authority.LimitTemplates) (httpkit.Reply, access.Event, error) {
		for _, item := range canonicalItems {
			if item.LimitTemplate != nil {
				if _, err := templates.Resolve(item.LimitTemplate, authority.AdmissionLimits{}); err != nil {
					return httpkit.Reply{}, access.Event{}, err
				}
			}
		}
		results := make([]projectEndUserRecord, 0, len(canonicalItems))
		for _, item := range canonicalItems {
			rec, err := writeProjectEndUser(r.Context(), tx, projectID, item, templates)
			if err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
			results = append(results, rec)
		}
		if _, err := release.AdvanceAuthority(r.Context(), tx); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.OK(map[string]any{"items": results}), access.Event{
			Action:   "project.end_user.bulk_upsert",
			Resource: "project",
			ID:       projectID,
			Project:  &projectID,
			After:    map[string]any{"count": len(results)},
		}, nil
	})
}

func normalizeBulkProjectEndUsers(digestFn func(*string, string) string, projectID string, items []projectEndUserUpsertInput) ([]projectEndUserCanonical, error) {
	if len(items) == 0 || len(items) > maxBulkProjectEndUsers {
		return nil, problem.Invalid("items", "Provide between 1 and 500 end-user records.")
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]projectEndUserCanonical, 0, len(items))
	for _, item := range items {
		digest, err := resolveEndUserDigest(digestFn, projectID, item.EndUserID, item.EndUserDigest)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[digest]; dup {
			return nil, problem.Invalid("items", "Each end user may appear only once per bulk request.")
		}
		seen[digest] = struct{}{}
		canonical, err := normalizeEndUserUpsert(digest, item.LimitTemplate, item.Limits, item.Blocked)
		if err != nil {
			return nil, err
		}
		out = append(out, canonical)
	}
	return out, nil
}

func loadLockedProjectEndUser(ctx context.Context, tx pgx.Tx, projectID, digest string) (projectEndUserRecord, bool, error) {
	var rec projectEndUserRecord
	var rawLimits []byte
	err := tx.QueryRow(ctx, `SELECT end_user_digest, limit_template, limits, blocked, etag::text, to_json(created_at)#>>'{}', to_json(updated_at)#>>'{}'
		FROM olp.project_end_users
		WHERE project_id = $1 AND end_user_digest = $2
		FOR UPDATE`, projectID, digest).Scan(&rec.EndUserDigest, &rec.LimitTemplate, &rawLimits, &rec.Blocked, &rec.ETag, &rec.CreatedAt, &rec.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return projectEndUserRecord{}, false, nil
	}
	if err != nil {
		return projectEndUserRecord{}, false, err
	}
	if len(rawLimits) > 0 {
		if err = json.Unmarshal(rawLimits, &rec.Limits); err != nil {
			return projectEndUserRecord{}, false, err
		}
	}
	return rec, true, nil
}

func writeProjectEndUser(ctx context.Context, tx pgx.Tx, projectID string, canonical projectEndUserCanonical, templates authority.LimitTemplates) (projectEndUserRecord, error) {
	limitsJSON, err := json.Marshal(canonical.Limits)
	if err != nil {
		return projectEndUserRecord{}, err
	}
	if err := prepareProjectEndUserAccount(ctx, tx, projectID, canonical.EndUserDigest, canonical.LimitTemplate, limitsJSON); err != nil {
		return projectEndUserRecord{}, err
	}
	etag := ids.New()
	var rec projectEndUserRecord
	var rawLimits []byte
	err = tx.QueryRow(ctx, `INSERT INTO olp.project_end_users (project_id, end_user_digest, limit_template, limits, blocked, etag)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6)
		ON CONFLICT (project_id, end_user_digest) DO UPDATE
		SET limit_template = EXCLUDED.limit_template,
		    limits = EXCLUDED.limits,
		    blocked = EXCLUDED.blocked,
		    etag = EXCLUDED.etag,
		    updated_at = now()
		RETURNING end_user_digest, limit_template, limits, blocked, etag::text, to_json(created_at)#>>'{}', to_json(updated_at)#>>'{}'`,
		projectID, canonical.EndUserDigest, canonical.LimitTemplate, limitsJSON, canonical.Blocked, etag).
		Scan(&rec.EndUserDigest, &rec.LimitTemplate, &rawLimits, &rec.Blocked, &rec.ETag, &rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		return projectEndUserRecord{}, err
	}
	if len(rawLimits) > 0 {
		if err = json.Unmarshal(rawLimits, &rec.Limits); err != nil {
			return projectEndUserRecord{}, err
		}
	}
	rec.EffectiveLimits = compileEffectiveLimits(templates, rec.LimitTemplate, rec.Limits, rec.Blocked)
	return rec, nil
}

// Provision the owner before its first request. A monetary boundary cannot
// admit a request until reconciliation sees the owner, and ingestion runs
// only after admission. Compare the old and new effective policy before
// changing the registry row, including the fallback used on deletion.
func prepareProjectEndUserAccount(ctx context.Context, tx pgx.Tx, projectID, digest string, tier *string, custom []byte) error {
	_, err := tx.Exec(ctx, `WITH transition AS MATERIALIZED (
        SELECT
          olp.end_user_limits(p.end_user_policy,$3,p.limit_templates,u.limit_template,u.limits)->>'total_cost_limit' IS NOT NULL AS had_total,
          olp.end_user_limits(p.end_user_policy,$3,p.limit_templates,$4,$5::jsonb)->>'total_cost_limit' IS NOT NULL AS has_total
        FROM olp.projects p LEFT JOIN olp.project_end_users u
          ON u.project_id=p.id AND u.end_user_digest=$3
        WHERE p.id=$2
    )
    INSERT INTO olp.end_user_accounts(id,project_id,end_user_digest,total_anchor_at)
    SELECT $1,$2,$3,CASE WHEN has_total THEN now() END FROM transition
    ON CONFLICT (id) DO UPDATE SET total_anchor_at=EXCLUDED.total_anchor_at
    WHERE (SELECT had_total <> has_total FROM transition)`,
		limits.EndUserProjectID(projectID, digest), projectID, digest, tier, custom)
	return err
}
