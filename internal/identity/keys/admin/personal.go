package admin

import (
	"context"
	"encoding/json"
	"fmt"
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
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/release"
)

var personalKeyPatchFields = []string{
	"name",
	"daily_cost_limit",
	"weekly_cost_limit",
	"monthly_cost_limit",
	"allowed_routes",
	"allowed_route_groups",
	"allow_all_routes",
	"expires_at",
	"rotation_interval_days",
	"auto_rotate",
	"auto_rotate_overlap_seconds",
}

var (
	personalKeyPatchNonNullFields = []string{"name", "allowed_routes"}
	personalKeyRotationFields     = []string{"overlap_seconds"}
)

type personalKeyInput struct {
	Name                     string     `json:"name"`
	ProjectID                string     `json:"project_id"`
	DailyCostLimit           *string    `json:"daily_cost_limit"`
	WeeklyCostLimit          *string    `json:"weekly_cost_limit"`
	MonthlyCostLimit         *string    `json:"monthly_cost_limit"`
	AllowedRoutes            []string   `json:"allowed_routes"`
	AllowedRouteGroups       []string   `json:"allowed_route_groups"`
	AllowAllRoutes           bool       `json:"allow_all_routes"`
	ExpiresAt                *time.Time `json:"expires_at"`
	RotationIntervalDays     *int       `json:"rotation_interval_days"`
	AutoRotate               bool       `json:"auto_rotate"`
	AutoRotateOverlapSeconds *int       `json:"auto_rotate_overlap_seconds"`
}

func (a *API) personalAPIKeys(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	return a.listAPIKeys(r, principal, true)
}

func loadSelfServicePolicy(ctx context.Context, q database.Queryer, projectID string) (*authority.SelfServiceKeysPolicy, error) {
	var policy *authority.SelfServiceKeysPolicy
	var org *authority.KeyGuardrailsPolicy
	if err := q.QueryRow(ctx, `SELECT p.self_service_keys_policy,o.key_guardrails_policy
 FROM olp.projects p LEFT JOIN olp.organizations o ON o.id=p.organization_id WHERE p.id=$1`, projectID).Scan(&policy, &org); err != nil {
		return nil, err
	}
	if policy == nil || !policy.Enabled {
		return nil, problem.Fail(403, "self_service_keys_disabled", "Personal self-service API keys are not enabled for this project.")
	}
	// The organization may have tightened its guardrails since this policy was saved.
	return policy, org.ValidateSelfServicePolicy(policy)
}

func checkPersonalKeyQuota(ctx context.Context, q database.Queryer, projectID, userID string, limit *int) error {
	if limit == nil {
		return nil
	}
	var count int
	err := q.QueryRow(ctx, `SELECT count(*) FROM olp.api_keys
 WHERE project_id=$1 AND created_by=$2 AND personal AND workload_issuer_id IS NULL
   AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())`, projectID, userID).Scan(&count)
	if err != nil {
		return err
	}
	if count >= *limit {
		return problem.Invalid("project_id", fmt.Sprintf("You have reached the limit of %d active personal keys in this project.", *limit))
	}
	return nil
}

func resolvePersonalCostLimit(field string, requested, defaultLimit, maxLimit *string, applyDefaults bool) (*string, error) {
	effective := requested
	if effective == nil && applyDefaults {
		if defaultLimit != nil {
			effective = defaultLimit
		} else if maxLimit != nil {
			effective = maxLimit
		}
	}
	if maxLimit != nil {
		if effective == nil {
			return nil, problem.Invalid(field, fmt.Sprintf("Must specify a limit up to the project self-service cap of %s.", *maxLimit))
		}
		if authority.CompareMoney(*effective, *maxLimit) > 0 {
			return nil, problem.Invalid(field, fmt.Sprintf("Exceeds the project self-service maximum of %s.", *maxLimit))
		}
	}
	return effective, nil
}

func enforcePersonalGuardrails(input keyInput, policy *authority.SelfServiceKeysPolicy, now time.Time, applyDefaults bool) (keyInput, error) {
	if policy == nil || !policy.Enabled {
		return keyInput{}, problem.Fail(403, "self_service_keys_disabled", "Personal self-service API keys are not enabled for this project.")
	}
	// Apply route defaults on create when the user omitted route selections.
	if applyDefaults && !input.AllowAllRoutes && len(input.AllowedRoutes) == 0 && len(input.AllowedRouteGroups) == 0 {
		if len(policy.AllowedRoutes) > 0 || len(policy.AllowedRouteGroups) > 0 {
			input.AllowedRoutes = slices.Clone(policy.AllowedRoutes)
			input.AllowedRouteGroups = slices.Clone(policy.AllowedRouteGroups)
		} else if policy.AllowAllRoutes {
			input.AllowAllRoutes = true
		}
	}
	if input.AllowedRoutes == nil {
		input.AllowedRoutes = []string{}
	}

	if input.AllowAllRoutes && !policy.AllowAllRoutes {
		return keyInput{}, problem.Invalid("allow_all_routes", "Personal keys in this project cannot enable access to all routes.")
	}
	if !policy.AllowAllRoutes || len(policy.AllowedRoutes) > 0 || len(policy.AllowedRouteGroups) > 0 {
		for _, route := range input.AllowedRoutes {
			if !slices.Contains(policy.AllowedRoutes, route) {
				return keyInput{}, problem.Invalid("allowed_routes", fmt.Sprintf("Route %q is not allowed by this project's self-service guardrails.", route))
			}
		}
		for _, group := range input.AllowedRouteGroups {
			if !slices.Contains(policy.AllowedRouteGroups, group) {
				return keyInput{}, problem.Invalid("allowed_route_groups", fmt.Sprintf("Route group %q is not allowed by this project's self-service guardrails.", group))
			}
		}
	}

	if policy.MaxExpiryDays != nil {
		if input.ExpiresAt == nil {
			return keyInput{}, problem.Invalid("expires_at", fmt.Sprintf("Personal keys in this project require an expiration date within %d days.", *policy.MaxExpiryDays))
		}
		maxExpiry := now.Add(time.Duration(*policy.MaxExpiryDays) * 24 * time.Hour)
		if input.ExpiresAt.After(maxExpiry) {
			return keyInput{}, problem.Invalid("expires_at", fmt.Sprintf("Expiration cannot exceed %d days from now.", *policy.MaxExpiryDays))
		}
	}

	normalized, err := validateAndNormalizeKey(input, true)
	if err != nil {
		return keyInput{}, err
	}
	if err := normalized.checkRouteSelection(); err != nil {
		return keyInput{}, err
	}

	daily, err := resolvePersonalCostLimit("daily_cost_limit", normalized.DailyCostLimit, policy.DefaultDailyCostLimit, policy.DailyCostLimit, applyDefaults)
	if err != nil {
		return keyInput{}, err
	}
	weekly, err := resolvePersonalCostLimit("weekly_cost_limit", normalized.WeeklyCostLimit, policy.DefaultWeeklyCostLimit, policy.WeeklyCostLimit, applyDefaults)
	if err != nil {
		return keyInput{}, err
	}
	monthly, err := resolvePersonalCostLimit("monthly_cost_limit", normalized.MonthlyCostLimit, policy.DefaultMonthlyCostLimit, policy.MonthlyCostLimit, applyDefaults)
	if err != nil {
		return keyInput{}, err
	}
	normalized.DailyCostLimit = daily
	normalized.WeeklyCostLimit = weekly
	normalized.MonthlyCostLimit = monthly

	if applyDefaults {
		normalized.Scopes = []string{"inference", "models_read"}
		normalized.EnforcementMode = "hard"
		if policy.DefaultLimitTemplate != nil {
			normalized.LimitTemplate = policy.DefaultLimitTemplate
		}
		if policy.DefaultBudgetGroupID != nil {
			normalized.BudgetGroupID = policy.DefaultBudgetGroupID
		}
	}
	return normalized, nil
}

func (a *API) createPersonalAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var raw personalKeyInput
	if err := httpkit.Decode(r, &raw); err != nil {
		return httpkit.Reply{}, err
	}
	projectID := strings.TrimSpace(raw.ProjectID)
	if projectID == "" {
		return httpkit.Reply{}, problem.Invalid("project_id", "Personal keys must belong to a project.")
	}
	parsedProject, err := ids.Parse(projectID)
	if err != nil {
		return httpkit.Reply{}, problem.Invalid("project_id", "Use a valid project UUID.")
	}
	lookup := secrets.Token()
	plan := access.Create("api_keys", nil, lookup).InProject(&parsedProject).Authority()
	return access.Mutate(a.server, r, plan, raw, func(tx pgx.Tx, p authz.Principal) (*authority.SelfServiceKeysPolicy, error) {
		if err := p.Project(&parsedProject, authz.View); err != nil {
			return nil, err
		}
		return loadSelfServicePolicy(r.Context(), tx, parsedProject)
	}, func(tx pgx.Tx, p authz.Principal, policy *authority.SelfServiceKeysPolicy) (httpkit.Reply, access.Event, error) {
		// A replay of the last permitted key must not consume another slot.
		if err := checkPersonalKeyQuota(r.Context(), tx, parsedProject, p.UserID(), policy.MaxActiveKeysPerUser); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		requested := keyInput{
			AllowAllRoutes: raw.AllowAllRoutes,
			Name:           raw.Name,
			ProjectID:      &parsedProject,
			KeyPolicy: authority.KeyPolicy{
				Scopes:                   []string{"inference", "models_read"},
				AllowedRoutes:            raw.AllowedRoutes,
				AllowedRouteGroups:       raw.AllowedRouteGroups,
				AllowedAttributionKeys:   []string{},
				DailyCostLimit:           raw.DailyCostLimit,
				WeeklyCostLimit:          raw.WeeklyCostLimit,
				MonthlyCostLimit:         raw.MonthlyCostLimit,
				ExpiresAt:                raw.ExpiresAt,
				RotationIntervalDays:     raw.RotationIntervalDays,
				AutoRotate:               raw.AutoRotate,
				AutoRotateOverlapSeconds: raw.AutoRotateOverlapSeconds,
			},
		}
		enforced, err := enforcePersonalGuardrails(requested, policy, time.Now(), true)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, _, err := a.insertKey(r, tx, p, enforced, lookup, true)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		body, _ := reply.Body.(map[string]any)
		keyID, _ := body["id"].(string)
		reply.Location = "/api/v1/personal-api-keys/" + keyID
		return reply, keyEvent("api_key.personal.create", keyID), nil
	})
}

func decodePersonalKeyPatch(r *http.Request) (map[string]json.RawMessage, error) {
	return decodeKeyPatchWithFields(r, personalKeyPatchFields, "This field cannot be edited on a personal key.", personalKeyPatchNonNullFields)
}

func (a *API) updatePersonalAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	patch, err := decodePersonalKeyPatch(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	type lockedPersonal struct {
		key    storedKey
		policy *authority.SelfServiceKeysPolicy
	}
	return access.Transact(a.server, r, access.ProjectRow("api_keys", id).Authority(), func(tx pgx.Tx, p authz.Principal) (lockedPersonal, error) {
		key, err := lockKey(r, tx, p, id, true)
		if err != nil {
			return lockedPersonal{}, err
		}
		if err := key.live(r, "A revoked key cannot be edited."); err != nil {
			return lockedPersonal{}, err
		}
		policy, err := loadSelfServicePolicy(r.Context(), tx, *key.project)
		if err != nil {
			return lockedPersonal{}, err
		}
		return lockedPersonal{key: key, policy: policy}, nil
	}, func(tx pgx.Tx, _ authz.Principal, locked lockedPersonal) (httpkit.Reply, access.Event, error) {
		candidate, previous, err := locked.key.patched(patch)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		// Preserve allow_all_routes acknowledgement when routes are not being changed
		// on a key that already has unrestricted routes.
		if _, hasRoutes := patch["allowed_routes"]; !hasRoutes {
			if _, hasGroups := patch["allowed_route_groups"]; !hasGroups {
				if _, hasAll := patch["allow_all_routes"]; !hasAll && len(candidate.AllowedRoutes) == 0 && len(candidate.AllowedRouteGroups) == 0 {
					candidate.AllowAllRoutes = true
				}
			}
		}
		now := time.Now()
		enforced, err := enforcePersonalGuardrails(candidate, locked.policy, now, false)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if expired := locked.key.expires; expired != nil && !expired.After(now) {
			if err := checkPersonalKeyQuota(r.Context(), tx, *locked.key.project, locked.key.createdBy, locked.policy.MaxActiveKeysPerUser); err != nil {
				return httpkit.Reply{}, access.Event{}, err
			}
		}
		if err := checkKeyReferences(r, tx, enforced.KeyPolicy, addedKeyAgentResources(enforced.KeyPolicy, previous), locked.key.project); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		encoded, err := json.Marshal(enforced.KeyPolicy)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag := ids.New()
		if _, err := tx.Exec(r.Context(), "UPDATE olp.api_keys SET name=$1,policy=$2,expires_at=$3,etag=$4 WHERE id=$5", strings.TrimSpace(enforced.Name), encoded, enforced.ExpiresAt, etag, locked.key.id); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.AdvanceKeyAuthority(r.Context(), tx, locked.key.id)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return httpkit.Detail(map[string]any{"etag": etag, "runtime_generation": generation}, etag), keyEvent("api_key.personal.update", locked.key.id), nil
	})
}

func decodePersonalRotation(r *http.Request) (int, error) {
	_, overlap, err := decodeRotationWithFields(r, personalKeyRotationFields, "Only overlap_seconds may accompany personal key rotation.")
	return overlap, err
}

func (a *API) rotatePersonalAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	overlap, err := decodePersonalRotation(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.ProjectRow("api_keys", id).Authority(), map[string]int{"overlap_seconds": overlap}, func(tx pgx.Tx, p authz.Principal) (storedKey, error) {
		return lockKey(r, tx, p, id, true)
	}, func(tx pgx.Tx, _ authz.Principal, key storedKey) (httpkit.Reply, access.Event, error) {
		if err := key.live(r, "This key is already revoked."); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		reply, _, err := a.rotateKey(r, tx, key, nil, overlap)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return reply, keyEvent("api_key.personal.rotate", key.id), nil
	})
}

func (a *API) pausePersonalAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return a.changePause(r, pauseKey, true)
}

func (a *API) resumePersonalAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return a.changePause(r, resumeKey, true)
}

func (a *API) revokePersonalAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return a.revokeKey(r, true)
}
