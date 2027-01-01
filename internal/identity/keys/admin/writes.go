package admin

import (
	"context"
	"encoding/json"
	"maps"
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
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/projects"
	"github.com/tyk-swe/olp/internal/release"
)

var keyPatchFields = []string{"run_limits", "allowed_toolsets", "allowed_agents", "regional_limits", "route_limits", "model_limits", "budget_fallbacks", "limit_template", "name", "scopes", "rotation_interval_days", "allowed_routes", "allowed_route_groups", "allow_all_routes", "allowed_cidrs", "allowed_attribution_keys", "required_attribution_keys", "attribution_defaults", "requests_per_minute", "tokens_per_minute", "max_concurrency", "daily_cost_limit", "monthly_cost_limit", "weekly_cost_limit", "total_cost_limit", "budget_duration", "cost_basis", "enforcement_mode", "throttle_percent", "throttle_requests_per_minute", "throttle_tokens_per_minute", "rollover_overspend", "rollover_unused_cap", "expires_at", "budget_group_id", "allow_provider_state", "response_metadata", "forbid_response_cache", "end_user_source", "end_user_policy", "priority", "max_priority"}

var keyPatchNonNullFields = []string{"name", "scopes", "allowed_routes"}

var keyRotationFields = []string{"cost_basis", "enforcement_mode", "throttle_percent", "throttle_requests_per_minute", "throttle_tokens_per_minute", "rollover_overspend", "rollover_unused_cap", "daily_cost_limit", "monthly_cost_limit", "weekly_cost_limit", "total_cost_limit", "budget_duration", "budget_group_id", "overlap_seconds"}

type storedKey struct {
	id, etag, name   string
	createdBy        string
	policy, document []byte
	revoked          *time.Time
	paused           *time.Time
	expires          *time.Time
	project, group   *string
	managed          bool
}

// lockKey seeds document's expiry from the authoritative column, so an omitted
// patch field preserves it even when the policy JSON has a stale value.
// When personal is true, lockKey verifies project view membership, created_by
// ownership, and the personal flag set only by self-service creation.
func lockKey(r *http.Request, tx pgx.Tx, p authz.Principal, id string, personal bool) (storedKey, error) {
	key := storedKey{id: id}
	var isPersonal bool
	err := tx.QueryRow(r.Context(), `SELECT etag::text,name,created_by::text,policy,policy||jsonb_build_object('name',name,'expires_at',expires_at),revoked_at,project_id::text,budget_group_id::text,workload_issuer_id IS NOT NULL,paused_at,expires_at,personal
 FROM olp.api_keys WHERE id=$1 FOR UPDATE`, id).Scan(&key.etag, &key.name, &key.createdBy, &key.policy, &key.document, &key.revoked, &key.project, &key.group, &key.managed, &key.paused, &key.expires, &isPersonal)
	if err != nil {
		return storedKey{}, err
	}
	if personal {
		if !isPersonal || key.project == nil {
			return storedKey{}, problem.Forbidden()
		}
		if err := p.Project(key.project, authz.View); err != nil {
			return storedKey{}, err
		}
		if key.managed || key.createdBy != p.UserID() {
			return storedKey{}, problem.Forbidden()
		}
		return key, nil
	}
	return key, p.Project(key.project, authz.Change)
}

func (k storedKey) live(r *http.Request, revoked string) error {
	if err := httpkit.Match(r, k.etag); err != nil {
		return err
	}
	if k.revoked != nil {
		return problem.Fail(409, "api_key_revoked", revoked)
	}
	return nil
}

func (k storedKey) regrouped(ctx context.Context, q database.Queryer, patch map[string]json.RawMessage) (*string, error) {
	raw, ok := patch["budget_group_id"]
	if !ok {
		return k.group, nil
	}
	var group *string
	if err := json.Unmarshal(raw, &group); err != nil {
		return nil, problem.Invalid("budget_group_id", "Use a budget group UUID or null.")
	}
	return budgetGroup(ctx, q, group, k.project)
}

func budgetGroup(ctx context.Context, q database.Queryer, group, project *string) (*string, error) {
	if group == nil {
		return nil, checkBudgetGroup(ctx, q, nil, project)
	}
	parsed, err := ids.Parse(*group)
	if err != nil {
		return nil, err
	}
	return &parsed, checkBudgetGroup(ctx, q, &parsed, project)
}

func checkKeyReferences(r *http.Request, q database.Queryer, policy, agentResources authority.KeyPolicy, project *string) error {
	if err := projects.CheckLimitTemplates(r.Context(), q, project, policy.LimitTemplate, endUserTemplate(policy.EndUserPolicy)); err != nil {
		return err
	}
	if err := checkKeyRouteGroups(r, q, policy.AllowedRouteGroups, project); err != nil {
		return err
	}
	if err := checkKeyAgentResources(r.Context(), q, agentResources, project); err != nil {
		return err
	}
	if err := projects.ValidateRouteReferences(r.Context(), q, policy.AllowedRoutes, project); err != nil {
		return err
	}
	return checkBudgetFallbackRoutes(r.Context(), q, policy.BudgetFallbacks, project)
}

func keyEvent(action, id string) access.Event {
	return access.Event{Action: action, Resource: "api_key", ID: id}
}

func (a *API) createAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	input := keyInput{KeyPolicy: authority.KeyPolicy{Scopes: []string{"inference", "models_read"}, AllowedRoutes: []string{}, AllowedAttributionKeys: []string{}}}
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	project, err := ids.ParseProject(input.ProjectID)
	if err != nil {
		return httpkit.Reply{}, err
	}
	input.ProjectID = project
	lookup := secrets.Token()
	plan := access.Create("api_keys", nil, lookup).InProject(project).Authority()
	return access.Mutate(a.server, r, plan, input, func(tx pgx.Tx, p authz.Principal) (struct{}, error) {
		return struct{}{}, a.server.RequireProject(r.Context(), tx, p, project)
	}, func(tx pgx.Tx, p authz.Principal, _ struct{}) (httpkit.Reply, access.Event, error) {
		return a.insertKey(r, tx, p, input, lookup, false)
	})
}

func (a *API) insertKey(r *http.Request, tx pgx.Tx, p authz.Principal, requested keyInput, lookup string, personal bool) (httpkit.Reply, access.Event, error) {
	var orgGuardrails *authority.KeyGuardrailsPolicy
	now := time.Now()
	if !personal {
		var err error
		orgGuardrails, err = loadOrgKeyGuardrails(r.Context(), tx, requested.ProjectID)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		requested = applyOrgKeyDefaults(requested, orgGuardrails, now)
	}
	input, err := validateAndNormalizeKey(requested, true)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := input.checkRouteSelection(); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := enforceOrgKeyGuardrails(r.Context(), tx, input.ProjectID, &input, orgGuardrails, now); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	group, err := budgetGroup(r.Context(), tx, input.BudgetGroupID, input.ProjectID)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := checkKeyReferences(r, tx, input.KeyPolicy, input.KeyPolicy, input.ProjectID); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	id, etag := ids.New(), ids.New()
	secret := "olp_" + lookup + "_" + secrets.Token()
	policy, err := json.Marshal(input.KeyPolicy)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if _, err := tx.Exec(r.Context(), "INSERT INTO olp.api_keys(id,lookup_id,digest,name,created_by,project_id,budget_group_id,policy,etag,expires_at,personal) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)", id, lookup, a.auth.Digest(secrets.APIKeyDigest, secret), strings.TrimSpace(input.Name), p.UserID(), input.ProjectID, group, policy, etag, input.ExpiresAt, personal); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := ensureRouteBudgetAccounts(r.Context(), tx, id, input.RouteLimits); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := ensureModelBudgetAccounts(r.Context(), tx, id, input.ModelLimits); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := ensureOverrideAccounts(r.Context(), tx, id, input.EndUserPolicy); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	generation, err := release.AdvanceKeyAuthority(r.Context(), tx, id)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	body := map[string]any{"id": id, "lookup_id": lookup, "secret": secret, "runtime_generation": generation}
	event := keyEvent("api_key.create", id)
	event.After = map[string]any{
		"name":            strings.TrimSpace(input.Name),
		"lookup_id":       lookup,
		"project_id":      input.ProjectID,
		"budget_group_id": group,
		"expires_at":      input.ExpiresAt,
		"personal":        personal,
		"policy":          input.KeyPolicy,
	}
	return httpkit.Reply{Status: 201, ETag: etag, Location: "/api/v1/api-keys/" + id, Body: body}, event, nil
}

func decodeKeyPatchWithFields(r *http.Request, allowedFields []string, disallowedDetail string, nonNullFields []string) (map[string]json.RawMessage, error) {
	var patch map[string]json.RawMessage
	if err := httpkit.Decode(r, &patch); err != nil {
		return nil, err
	}
	if patch == nil {
		return nil, problem.Invalid("policy", "Send a policy object.")
	}
	for field, value := range patch {
		if !slices.Contains(allowedFields, field) {
			return nil, problem.Invalid(field, disallowedDetail)
		}
		if string(value) == "null" && slices.Contains(nonNullFields, field) {
			return nil, problem.Invalid(field, "This field cannot be null.")
		}
	}
	return patch, nil
}

func decodeKeyPatch(r *http.Request) (map[string]json.RawMessage, error) {
	return decodeKeyPatchWithFields(r, keyPatchFields, "Unknown policy field.", keyPatchNonNullFields)
}

func (a *API) updateAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	patch, err := decodeKeyPatch(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.ProjectRow("api_keys", id).Authority(), func(tx pgx.Tx, p authz.Principal) (storedKey, error) {
		key, err := lockKey(r, tx, p, id, false)
		if err != nil {
			return storedKey{}, err
		}
		if key.managed {
			return storedKey{}, problem.Fail(409, "workload_managed", "Edit this principal's workload issuer mapping instead.")
		}
		return key, key.live(r, "A revoked key cannot be edited.")
	}, func(tx pgx.Tx, _ authz.Principal, key storedKey) (httpkit.Reply, access.Event, error) {
		return patchKey(r, tx, key, patch)
	})
}

func (k storedKey) patched(patch map[string]json.RawMessage) (keyInput, authority.KeyPolicy, error) {
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(k.document, &merged); err != nil {
		return keyInput{}, authority.KeyPolicy{}, err
	}
	var previous authority.KeyPolicy
	if err := json.Unmarshal(k.document, &previous); err != nil {
		return keyInput{}, authority.KeyPolicy{}, err
	}
	maps.Copy(merged, patch)
	document, err := json.Marshal(merged)
	if err != nil {
		return keyInput{}, authority.KeyPolicy{}, err
	}
	var input keyInput
	if err := json.Unmarshal(document, &input); err != nil {
		return keyInput{}, authority.KeyPolicy{}, problem.Invalid("policy", "Invalid policy value.")
	}
	for _, field := range []string{"allowed_routes", "allowed_route_groups", "allow_all_routes"} {
		if _, changed := patch[field]; changed {
			if err := input.checkRouteSelection(); err != nil {
				return keyInput{}, authority.KeyPolicy{}, err
			}
			break
		}
	}
	_, expirationChanged := patch["expires_at"]
	normalizedInput, err := validateAndNormalizeKey(input, expirationChanged)
	return normalizedInput, previous, err
}

func patchKey(r *http.Request, tx pgx.Tx, key storedKey, patch map[string]json.RawMessage) (httpkit.Reply, access.Event, error) {
	input, previous, err := key.patched(patch)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if key.project != nil {
		orgGuardrails, err := loadOrgKeyGuardrails(r.Context(), tx, key.project)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := enforceOrgKeyGuardrails(r.Context(), tx, key.project, &input, orgGuardrails, time.Now()); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
	}
	group, err := key.regrouped(r.Context(), tx, patch)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := checkKeyReferences(r, tx, input.KeyPolicy, addedKeyAgentResources(input.KeyPolicy, previous), key.project); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	policy, err := json.Marshal(input.KeyPolicy)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	etag := ids.New()
	if _, err := tx.Exec(r.Context(), "UPDATE olp.api_keys SET name=$1,policy=$2,expires_at=$3,budget_group_id=$4,etag=$5 WHERE id=$6", strings.TrimSpace(input.Name), policy, input.ExpiresAt, group, etag, key.id); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := ensureRouteBudgetAccounts(r.Context(), tx, key.id, input.RouteLimits); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if err := ensureModelBudgetAccounts(r.Context(), tx, key.id, input.ModelLimits); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if _, changed := patch["end_user_policy"]; changed {
		if err := ensureOverrideAccounts(r.Context(), tx, key.id, input.EndUserPolicy); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		// Compare each digest's effective policy, including its template. One
		// user gaining a total must not restart another user's active window.
		if _, err := tx.Exec(r.Context(), `WITH changed AS (
		 SELECT a.id,
		  olp.end_user_limits($2::jsonb->'end_user_policy', a.end_user_digest, p.limit_templates, NULL, NULL)->>'total_cost_limit' IS NOT NULL had_total,
		  olp.end_user_limits(k.policy->'end_user_policy', a.end_user_digest, p.limit_templates, NULL, NULL)->>'total_cost_limit' IS NOT NULL has_total
		 FROM olp.end_user_accounts a JOIN olp.api_keys k ON k.id=a.api_key_id
		 LEFT JOIN olp.projects p ON p.id=k.project_id WHERE k.id=$1
		)
		UPDATE olp.end_user_accounts a SET total_anchor_at=CASE WHEN c.has_total THEN now() END
		FROM changed c WHERE c.id=a.id AND c.had_total<>c.has_total`, key.id, key.policy); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
	}
	generation, err := release.AdvanceKeyAuthority(r.Context(), tx, key.id)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	event := keyEvent("api_key.update", key.id)
	event.Before = json.RawMessage(key.document)
	event.After = map[string]any{
		"name":            strings.TrimSpace(input.Name),
		"budget_group_id": group,
		"expires_at":      input.ExpiresAt,
		"policy":          input.KeyPolicy,
	}
	return httpkit.Detail(map[string]any{"etag": etag, "runtime_generation": generation}, etag), event, nil
}

func (a *API) revokeAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	return a.revokeKey(r, false)
}

func (a *API) revokeKey(r *http.Request, personal bool) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.ProjectRow("api_keys", id).Authority(), nil, func(tx pgx.Tx, p authz.Principal) (storedKey, error) {
		return lockKey(r, tx, p, id, personal)
	}, func(tx pgx.Tx, _ authz.Principal, key storedKey) (httpkit.Reply, access.Event, error) {
		if err := key.live(r, "This key is already revoked."); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		etag := ids.New()
		if _, err := revokeKeyRow(r.Context(), tx, id, etag); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		generation, err := release.AdvanceKeyAuthority(r.Context(), tx, id)
		eventAction := auditActionRevoke
		if personal {
			eventAction = "api_key.personal.revoke"
		}
		event := keyEvent(eventAction, id)
		event.Before = map[string]any{"revoked": false}
		event.After = map[string]any{"revoked": true}
		return httpkit.Detail(generation, etag), event, err
	})
}

func decodeRotationWithFields(r *http.Request, allowedFields []string, disallowedDetail string) (map[string]json.RawMessage, int, error) {
	if r.ContentLength == 0 {
		return nil, 0, nil
	}
	var input map[string]json.RawMessage
	if err := httpkit.Decode(r, &input); err != nil {
		return nil, 0, err
	}
	for field := range input {
		if !slices.Contains(allowedFields, field) {
			return nil, 0, problem.Invalid(field, disallowedDetail)
		}
	}
	raw, ok := input["overlap_seconds"]
	if !ok {
		return input, 0, nil
	}
	var overlap int
	if string(raw) == "null" || json.Unmarshal(raw, &overlap) != nil || overlap < 0 || overlap > 86400 {
		return nil, 0, problem.Invalid("overlap_seconds", "Use 0–86400 seconds of overlap.")
	}
	return input, overlap, nil
}

func decodeRotation(r *http.Request) (map[string]json.RawMessage, int, error) {
	return decodeRotationWithFields(r, keyRotationFields, "Only cost budgets and overlap_seconds may accompany rotation.")
}

func (a *API) rotateAPIKey(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	input, overlap, err := decodeRotation(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Mutate(a.server, r, access.ProjectRow("api_keys", id).Authority(), input, func(tx pgx.Tx, p authz.Principal) (storedKey, error) {
		key, err := lockKey(r, tx, p, id, false)
		if err == nil && key.managed {
			return storedKey{}, problem.Fail(409, "workload_managed", "Workload principals do not have API secrets to rotate.")
		}
		return key, err
	}, func(tx pgx.Tx, _ authz.Principal, key storedKey) (httpkit.Reply, access.Event, error) {
		if err := key.live(r, "This key is already revoked."); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		return a.rotateKey(r, tx, key, input, overlap)
	})
}

func (a *API) rotateKey(r *http.Request, tx pgx.Tx, key storedKey, input map[string]json.RawMessage, overlap int) (httpkit.Reply, access.Event, error) {
	group, err := key.regrouped(r.Context(), tx, input)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	rebudgetedPolicy, err := key.rebudgetedPolicy(input)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	if key.project != nil {
		orgGuardrails, err := loadOrgKeyGuardrails(r.Context(), tx, key.project)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		if err := enforceOrgRotationGuardrails(r.Context(), tx, key.project, &rebudgetedPolicy, orgGuardrails, input); err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
	}
	policy, err := json.Marshal(rebudgetedPolicy)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	overlapUntil, err := overlapPreviousSecret(r.Context(), tx, key.id, overlap)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	etag, lookup := ids.New(), secrets.Token()
	secret := "olp_" + lookup + "_" + secrets.Token()
	if _, err := tx.Exec(r.Context(), "UPDATE olp.api_keys SET limit_lookup_id=COALESCE(limit_lookup_id,lookup_id),lookup_id=$1,digest=$2,etag=$3,rotated_at=now(),policy=$4,budget_group_id=$5 WHERE id=$6", lookup, a.auth.Digest(secrets.APIKeyDigest, secret), etag, policy, group, key.id); err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	generation, err := release.AdvanceKeyAuthority(r.Context(), tx, key.id)
	if err != nil {
		return httpkit.Reply{}, access.Event{}, err
	}
	body := map[string]any{"id": key.id, "etag": etag, "lookup_id": lookup, "secret": secret, "runtime_generation": generation, "overlap_expires_at": overlapUntil}
	return httpkit.Detail(body, etag), keyEvent("api_key.rotate", key.id), nil
}

func overlapPreviousSecret(ctx context.Context, tx pgx.Tx, id string, seconds int) (*time.Time, error) {
	if _, err := tx.Exec(ctx, "DELETE FROM olp.api_key_overlaps WHERE api_key_id=$1 AND (expires_at<=now() OR $2=0)", id, seconds); err != nil {
		return nil, err
	}
	if seconds == 0 {
		return nil, nil
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM olp.api_key_overlaps WHERE api_key_id=$1", id).Scan(&count); err != nil {
		return nil, err
	}
	if count >= 8 {
		return nil, problem.Fail(409, "key_overlap_limit", "Eight previous secrets are still active. Wait for an overlap to end, or rotate with zero overlap.")
	}
	var until *time.Time
	err := tx.QueryRow(ctx, `INSERT INTO olp.api_key_overlaps(lookup_id,api_key_id,digest,expires_at)
     SELECT lookup_id,id,digest,LEAST(now()+make_interval(secs=>$2),expires_at) FROM olp.api_keys WHERE id=$1 RETURNING expires_at`, id, seconds).Scan(&until)
	return until, err
}

func (k storedKey) rebudgetedPolicy(input map[string]json.RawMessage) (authority.KeyPolicy, error) {
	var policy map[string]json.RawMessage
	if err := json.Unmarshal(k.policy, &policy); err != nil {
		return authority.KeyPolicy{}, err
	}
	for field, value := range input {
		if field != "budget_group_id" && field != "overlap_seconds" {
			policy[field] = value
		}
	}
	merged, err := json.Marshal(policy)
	if err != nil {
		return authority.KeyPolicy{}, err
	}
	var normalized authority.KeyPolicy
	if err := json.Unmarshal(merged, &normalized); err != nil {
		return authority.KeyPolicy{}, problem.Invalid("policy", "Invalid cost budget.")
	}
	validated, err := validateAndNormalizeKey(keyInput{Name: k.name, KeyPolicy: normalized}, false)
	if err != nil {
		return authority.KeyPolicy{}, err
	}
	return validated.KeyPolicy, nil
}

func endUserTemplate(p *authority.EndUserPolicy) *string {
	if p == nil {
		return nil
	}
	return p.LimitTemplate
}

func ensureOverrideAccounts(ctx context.Context, tx pgx.Tx, id string, policy *authority.EndUserPolicy) error {
	if policy == nil {
		return nil
	}
	// A predefined cost owner needs a balance before its first request.
	for digest, custom := range policy.Overrides {
		if !custom.CostBudgeted() && policy.LimitTemplate == nil {
			continue
		}
		if err := ledger.EnsureEndUserAccounts(ctx, tx, id, nil, digest); err != nil {
			return err
		}
	}
	return nil
}
