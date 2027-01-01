package admin

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/priority"
	"github.com/tyk-swe/olp/internal/domain/problem"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/identity/workload"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type keyInput struct {
	// A write-only acknowledgement. Stored policies already encode all routes
	// as two empty lists, including policies issued before this field existed.
	AllowAllRoutes bool    `json:"allow_all_routes"`
	Name           string  `json:"name"`
	ProjectID      *string `json:"project_id"`
	BudgetGroupID  *string `json:"budget_group_id"`
	authority.KeyPolicy
}

func (input keyInput) checkRouteSelection() error {
	empty := len(input.AllowedRoutes) == 0 && len(input.AllowedRouteGroups) == 0
	if empty && !input.AllowAllRoutes {
		return problem.Invalid("allowed_routes", "Choose a route or group, or set allow_all_routes to true.")
	}
	if !empty && input.AllowAllRoutes {
		return problem.Invalid("allow_all_routes", "Clear both route lists before granting all routes.")
	}
	return nil
}

const maxAttributionKeys = 8

func validateUniqueItems(items []string, field string, minLen, maxLen int, valid func(string) bool, lenDetail, itemDetail string) error {
	if len(items) < minLen || len(items) > maxLen {
		return problem.Invalid(field, lenDetail)
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !valid(item) || seen[item] {
			return problem.Invalid(field, itemDetail)
		}
		seen[item] = true
	}
	return nil
}

func validateAndNormalizeKey(input keyInput, expirationChanged bool) (keyInput, error) {
	if days := input.RotationIntervalDays; days != nil && (*days < 1 || *days > 3650) {
		return keyInput{}, problem.Invalid("rotation_interval_days", "Use a rotation interval of 1–3650 days, or null.")
	}
	if input.AutoRotate && input.RotationIntervalDays == nil {
		return keyInput{}, problem.Invalid("rotation_interval_days", "Automatic rotation requires rotation_interval_days.")
	}
	if overlap := input.AutoRotateOverlapSeconds; overlap != nil && (*overlap < keys.MinAutoRotateOverlapSeconds || *overlap > keys.MaxAutoRotateOverlapSeconds) {
		return keyInput{}, problem.Invalid("auto_rotate_overlap_seconds", "Use an automatic rotation overlap of 60–86400 seconds.")
	}
	if err := validateUniqueItems(input.AllowedRouteGroups, "allowed_route_groups", 0, 64, ids.ValidRouteSlug, "Use at most 64 route groups.", "Use unique valid group names."); err != nil {
		return keyInput{}, err
	}
	policy := input.KeyPolicy.AttributionPolicy()
	if err := attribution.ValidatePolicy(&policy); err != nil {
		return keyInput{}, err
	}
	if err := authority.ValidateTemplateName(input.LimitTemplate); err != nil {
		return keyInput{}, err
	}
	routeLimits, err := input.RouteLimits.Normalized()
	if err != nil {
		return keyInput{}, err
	}
	modelLimits, err := input.ModelLimits.Normalized()
	if err != nil {
		return keyInput{}, err
	}
	budgetFallbacks, err := input.BudgetFallbacks.Normalized()
	if err != nil {
		return keyInput{}, err
	}
	if err := input.RegionalLimits.Validate(); err != nil {
		return keyInput{}, err
	}
	if input.RunLimits != nil && !input.RunLimits.Valid() {
		return keyInput{}, problem.Invalid("run_limits", "Use valid workflow run limits.")
	}
	if err := validateKeyCIDRs(input.AllowedCIDRs); err != nil {
		return keyInput{}, err
	}
	if input.EndUserPolicy != nil && input.EndUserSource == nil {
		return keyInput{}, problem.Invalid("end_user_source", "An end-user policy requires an identifier source.")
	}
	endUserPolicy, err := input.EndUserPolicy.Normalized()
	if err != nil {
		return keyInput{}, err
	}
	if input.EndUserSource != nil && *input.EndUserSource != "header" && *input.EndUserSource != "native" {
		return keyInput{}, problem.Invalid("end_user_source", "Use header, native, or null to disable end-user identification.")
	}
	if err := problem.ValidateText("name", input.Name, 100); err != nil {
		return keyInput{}, err
	}
	scopes := workload.ConsumerScopes()
	if err := validateUniqueItems(input.Scopes, "scopes", 1, len(scopes), func(s string) bool { return slices.Contains(scopes, s) }, "Select at least one unique scope.", "Use unique supported consumer scopes."); err != nil {
		return keyInput{}, err
	}
	if err := validateResourceAllowlist("allowed_toolsets", input.AllowedToolsets); err != nil {
		return keyInput{}, err
	}
	if err := validateResourceAllowlist("allowed_agents", input.AllowedAgents); err != nil {
		return keyInput{}, err
	}
	if input.AllowedRoutes == nil {
		return keyInput{}, problem.Invalid("allowed_routes", "This field cannot be null.")
	}
	if err := validateUniqueItems(input.AllowedRoutes, "allowed_routes", 0, 100, ids.ValidRouteSlug, "Use at most 100 route slugs.", "Use unique valid route slugs."); err != nil {
		return keyInput{}, err
	}
	validAttr := func(key string) bool { return key != attribution.DelegationPairKey && attribution.ValidKey(key) }
	if err := validateUniqueItems(input.AllowedAttributionKeys, "allowed_attribution_keys", 0, maxAttributionKeys, validAttr, "Use at most 8 attribution keys.", "Use unique valid attribution keys."); err != nil {
		return keyInput{}, err
	}
	normalizedLimits, err := input.KeyPolicy.AdmissionLimits().Normalized()
	if err != nil {
		return keyInput{}, err
	}
	if input.Priority != nil && priority.Rank(*input.Priority) < 0 {
		return keyInput{}, problem.Invalid("priority", "Use critical, high, normal or low.")
	}
	if input.MaxPriority != nil && priority.Rank(*input.MaxPriority) < 0 {
		return keyInput{}, problem.Invalid("max_priority", "Use critical, high, normal or low.")
	}
	if priority.Rank(input.DefaultPriority()) < priority.Rank(input.PriorityCeiling()) {
		return keyInput{}, problem.Invalid("priority", "The default priority cannot exceed max_priority.")
	}
	if expirationChanged && input.ExpiresAt != nil && !input.ExpiresAt.After(time.Now()) {
		return keyInput{}, problem.Invalid("expires_at", "Choose a future expiry.")
	}
	out := input
	if out.AutoRotate && out.AutoRotateOverlapSeconds == nil {
		defaultOverlap := keys.DefaultAutoRotateOverlapSeconds
		out.AutoRotateOverlapSeconds = &defaultOverlap
	}
	out.RouteLimits = routeLimits
	out.ModelLimits = modelLimits
	out.BudgetFallbacks = budgetFallbacks
	out.EndUserPolicy = endUserPolicy
	out.DailyCostLimit = normalizedLimits.DailyCostLimit
	out.MonthlyCostLimit = normalizedLimits.MonthlyCostLimit
	out.WeeklyCostLimit = normalizedLimits.WeeklyCostLimit
	out.TotalCostLimit = normalizedLimits.TotalCostLimit
	out.BudgetDuration = normalizedLimits.BudgetDuration
	out.ThrottlePercent = normalizedLimits.ThrottlePercent
	out.ThrottleRequestsPerMinute = normalizedLimits.ThrottleRequestsPerMinute
	out.ThrottleTokensPerMinute = normalizedLimits.ThrottleTokensPerMinute
	out.RolloverOverspend = normalizedLimits.RolloverOverspend
	out.RolloverUnusedCap = normalizedLimits.RolloverUnusedCap
	return out, nil
}

const keyFields = `'run_limits',k.policy->'run_limits','allowed_toolsets',COALESCE(NULLIF(k.policy->'allowed_toolsets','null'::jsonb),'[]'::jsonb),
 'allowed_agents',COALESCE(NULLIF(k.policy->'allowed_agents','null'::jsonb),'[]'::jsonb),
 'workload_issuer_id',k.workload_issuer_id,'workload_digest',k.workload_digest,'workload_mapping',k.workload_mapping,'rotation_interval_days',k.policy->'rotation_interval_days',
 'rotation_due_at',CASE WHEN k.policy->>'rotation_interval_days' IS NOT NULL THEN COALESCE(k.rotated_at,k.created_at)+make_interval(secs=>86400.0*(k.policy->>'rotation_interval_days')::int) END,
 'id',k.id,'lookup_id',k.lookup_id,'name',k.name,'project_id',k.project_id,'project_name',pr.name,'budget_group_id',k.budget_group_id,'created_by',k.created_by,'created_by_email',u.email,'etag',k.etag,'created_at',k.created_at,'expires_at',k.expires_at,'revoked_at',k.revoked_at,'paused_at',k.paused_at,'rotated_at',k.rotated_at,'scopes',k.policy->'scopes','allowed_routes',k.policy->'allowed_routes',
 'regional_limits',COALESCE(NULLIF(k.policy->'regional_limits','null'::jsonb),'{}'::jsonb),'limit_template',k.policy->'limit_template','route_limits',COALESCE(NULLIF(k.policy->'route_limits','null'::jsonb),'{}'::jsonb),'allowed_route_groups',COALESCE(NULLIF(k.policy->'allowed_route_groups','null'::jsonb),'[]'::jsonb),'allowed_cidrs',COALESCE(NULLIF(k.policy->'allowed_cidrs','null'::jsonb),'[]'::jsonb),'requests_per_minute',k.policy->'requests_per_minute','tokens_per_minute',k.policy->'tokens_per_minute','max_concurrency',k.policy->'max_concurrency','allowed_attribution_keys',COALESCE(NULLIF(k.policy->'allowed_attribution_keys','null'::jsonb),'[]'::jsonb),'allow_provider_state',COALESCE(k.policy->'allow_provider_state','false'::jsonb),'forbid_response_cache',COALESCE(k.policy->'forbid_response_cache','false'::jsonb),'response_metadata',COALESCE(k.policy->'response_metadata','false'::jsonb),'required_attribution_keys',COALESCE(NULLIF(k.policy->'required_attribution_keys','null'::jsonb),'[]'::jsonb),'attribution_defaults',COALESCE(NULLIF(k.policy->'attribution_defaults','null'::jsonb),'{}'::jsonb),'end_user_policy',k.policy->'end_user_policy','end_user_source',k.policy->'end_user_source','priority',k.policy->'priority','max_priority',k.policy->'max_priority','effective_limits',k.effective_limits,'cost_basis',COALESCE(k.policy->>'cost_basis','cost'),'enforcement_mode',COALESCE(k.policy->>'enforcement_mode','hard')`
const rotatedSecretClaimExpiresSQL = `(SELECT s.expires_at FROM olp.secrets s WHERE s.id=k.id AND s.purpose='rotated_api_key_secret' AND s.expires_at>now() AND k.revoked_at IS NULL)`

const keyExtraFields = `'personal',k.personal,'spend_reset_at',k.spend_reset_at,'auto_rotate',COALESCE(k.policy->'auto_rotate','false'::jsonb),'auto_rotate_overlap_seconds',k.policy->'auto_rotate_overlap_seconds','rotated_secret_claim_expires_at',` + rotatedSecretClaimExpiresSQL + `,'model_limits',COALESCE(NULLIF(k.policy->'model_limits','null'::jsonb),'{}'::jsonb),'budget_fallbacks',COALESCE(NULLIF(k.policy->'budget_fallbacks','null'::jsonb),'{}'::jsonb),'total_cost_limit',k.policy->'total_cost_limit','budget_duration',k.policy->'budget_duration','throttle_percent',k.policy->'throttle_percent','throttle_requests_per_minute',k.policy->'throttle_requests_per_minute','throttle_tokens_per_minute',k.policy->'throttle_tokens_per_minute','rollover_overspend',COALESCE(k.policy->'rollover_overspend','false'::jsonb),'rollover_unused_cap',k.policy->'rollover_unused_cap'`
const keyFrom = " FROM olp.api_keys_with_limits k JOIN olp.users u ON u.id=k.created_by LEFT JOIN olp.projects pr ON pr.id=k.project_id"

const overlapErrorAt = `GREATEST(o.last_recording_error_at, ($2::jsonb->>o.lookup_id)::timestamptz)`
const overlapDetailFields = `,'last_observed_use',o.last_observed_use,
 'last_recording_error_at',` + overlapErrorAt + `,
 'observation_status',CASE WHEN ` + overlapErrorAt + ` IS NULL THEN 'ok' ELSE 'degraded' END`

func keyOverlapsSQL(detailFields string) string {
	return `COALESCE((SELECT jsonb_agg(jsonb_build_object(
 'lookup_id',o.lookup_id,'expires_at',LEAST(o.expires_at,k.expires_at)` + detailFields + `) ORDER BY o.expires_at)
 FROM olp.api_key_overlaps o WHERE o.api_key_id=k.id AND LEAST(o.expires_at,k.expires_at)>now() AND k.revoked_at IS NULL),'[]'::jsonb)`
}

func (a *API) keyJSON(overlapFields string) string {
	return `jsonb_build_object(` + keyFields + `)||jsonb_build_object(` + keyExtraFields + `,'active_overlaps',` + keyOverlapsSQL(overlapFields) + `,'budget',` + a.keyBudgetSQL() + `)`
}

func (a *API) keyBudgetSQL() string {
	enforcement := "false"
	if a.server.LimitsEnforced() {
		enforcement = "true"
	}
	totalField := `CASE WHEN k.effective_limits->>'total_cost_limit' IS NULL THEN NULL ELSE jsonb_set(` + ledger.KeyTotalBudgetSQL("k") + `,'{limit}',COALESCE(k.effective_limits->'total_cost_limit','null'::jsonb)) END`
	return `olp.budget_allowances(k.id,k.effective_limits,jsonb_set(jsonb_set(jsonb_set(` + ledger.KeyBudgetSQL("k") +
		`||jsonb_build_object('enforcement_active',` + enforcement + `,'total',` + totalField +
		`),'{daily,limit}',COALESCE(k.policy->'daily_cost_limit','null'::jsonb)),'{monthly,limit}',COALESCE(k.policy->'monthly_cost_limit','null'::jsonb)),'{weekly,limit}',COALESCE(k.policy->'weekly_cost_limit','null'::jsonb)))`
}

type apiKeyListItem struct {
	ActiveOverlaps              json.RawMessage `json:"active_overlaps"`
	AllowProviderState          json.RawMessage `json:"allow_provider_state"`
	AllowedAgents               json.RawMessage `json:"allowed_agents"`
	AllowedAttributionKeys      json.RawMessage `json:"allowed_attribution_keys"`
	AllowedCIDRs                json.RawMessage `json:"allowed_cidrs"`
	AllowedRouteGroups          json.RawMessage `json:"allowed_route_groups"`
	AllowedRoutes               json.RawMessage `json:"allowed_routes"`
	AllowedToolsets             json.RawMessage `json:"allowed_toolsets"`
	AttributionDefaults         json.RawMessage `json:"attribution_defaults"`
	AutoRotate                  json.RawMessage `json:"auto_rotate"`
	AutoRotateOverlapSeconds    json.RawMessage `json:"auto_rotate_overlap_seconds"`
	Budget                      json.RawMessage `json:"budget"`
	BudgetDuration              json.RawMessage `json:"budget_duration"`
	BudgetFallbacks             json.RawMessage `json:"budget_fallbacks"`
	BudgetGroupID               *string         `json:"budget_group_id"`
	CostBasis                   string          `json:"cost_basis"`
	CreatedAt                   string          `json:"created_at"`
	CreatedBy                   string          `json:"created_by"`
	CreatedByEmail              string          `json:"created_by_email"`
	EffectiveLimits             json.RawMessage `json:"effective_limits"`
	EndUserPolicy               json.RawMessage `json:"end_user_policy"`
	EndUserSource               json.RawMessage `json:"end_user_source"`
	EnforcementMode             string          `json:"enforcement_mode"`
	ETag                        string          `json:"etag"`
	ExpiresAt                   *string         `json:"expires_at"`
	ForbidResponseCache         json.RawMessage `json:"forbid_response_cache"`
	ID                          string          `json:"id"`
	LimitTemplate               json.RawMessage `json:"limit_template"`
	LookupID                    string          `json:"lookup_id"`
	MaxConcurrency              json.RawMessage `json:"max_concurrency"`
	MaxPriority                 json.RawMessage `json:"max_priority"`
	ModelLimits                 json.RawMessage `json:"model_limits"`
	Name                        string          `json:"name"`
	PausedAt                    *string         `json:"paused_at"`
	Personal                    bool            `json:"personal"`
	Priority                    json.RawMessage `json:"priority"`
	ProjectID                   *string         `json:"project_id"`
	ProjectName                 *string         `json:"project_name"`
	RegionalLimits              json.RawMessage `json:"regional_limits"`
	RequestsPerMinute           json.RawMessage `json:"requests_per_minute"`
	RequiredAttributionKeys     json.RawMessage `json:"required_attribution_keys"`
	ResponseMetadata            json.RawMessage `json:"response_metadata"`
	RevokedAt                   *string         `json:"revoked_at"`
	RolloverOverspend           json.RawMessage `json:"rollover_overspend"`
	RolloverUnusedCap           json.RawMessage `json:"rollover_unused_cap"`
	RotatedAt                   *string         `json:"rotated_at"`
	RotatedSecretClaimExpiresAt *string         `json:"rotated_secret_claim_expires_at"`
	RotationDueAt               *string         `json:"rotation_due_at"`
	RotationIntervalDays        json.RawMessage `json:"rotation_interval_days"`
	RouteLimits                 json.RawMessage `json:"route_limits"`
	RunLimits                   json.RawMessage `json:"run_limits"`
	Scopes                      json.RawMessage `json:"scopes"`
	SpendResetAt                *string         `json:"spend_reset_at"`
	ThrottlePercent             json.RawMessage `json:"throttle_percent"`
	ThrottleRequestsPerMinute   json.RawMessage `json:"throttle_requests_per_minute"`
	ThrottleTokensPerMinute     json.RawMessage `json:"throttle_tokens_per_minute"`
	TokensPerMinute             json.RawMessage `json:"tokens_per_minute"`
	TotalCostLimit              json.RawMessage `json:"total_cost_limit"`
	WorkloadDigest              *string         `json:"workload_digest"`
	WorkloadIssuerID            *string         `json:"workload_issuer_id"`
	WorkloadMapping             *string         `json:"workload_mapping"`
}

type keyListFilter struct {
	createdBy        any
	searchPattern    any
	status           string
	projectFilter    any
	installationOnly bool
}

func parseKeyListFilter(r *http.Request) (keyListFilter, error) {
	query := r.URL.Query()
	var filter keyListFilter
	if raw := strings.TrimSpace(query.Get("created_by")); raw != "" {
		issuer, err := ids.Parse(raw)
		if err != nil {
			return keyListFilter{}, err
		}
		filter.createdBy = issuer
	}
	searchPattern, err := httpkit.OptionalSearchPattern(query.Get("q"), "q")
	if err != nil {
		return keyListFilter{}, err
	}
	if searchPattern != nil {
		filter.searchPattern = *searchPattern
	}
	if raw := strings.TrimSpace(query.Get("status")); raw != "" {
		switch raw {
		case "active", "paused", "expired", "revoked":
			filter.status = raw
		default:
			return keyListFilter{}, problem.Invalid("status", "Use active, paused, expired, or revoked.")
		}
	}
	projectScope, err := httpkit.OptionalProjectScope(query.Get("project_id"), "project_id")
	if err != nil {
		return keyListFilter{}, err
	}
	filter.installationOnly = projectScope.InstallationOnly
	if projectScope.ProjectID != nil {
		filter.projectFilter = *projectScope.ProjectID
	}
	return filter, nil
}

func (a *API) apiKeys(r *http.Request, principal authz.Principal) (httpkit.Reply, error) {
	return a.listAPIKeys(r, principal, false)
}

func (a *API) listAPIKeys(r *http.Request, principal authz.Principal, personal bool) (httpkit.Reply, error) {
	p, err := httpkit.Page(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	filter, err := parseKeyListFilter(r)
	if err != nil {
		return httpkit.Reply{}, err
	}
	const commonFilters = `
 AND ($3 OR k.project_id=ANY($4::uuid[]))
 AND ($5::text IS NULL OR k.name ILIKE $5 ESCAPE '\' OR k.lookup_id ILIKE $5 ESCAPE '\')
 AND ($6::text = '' OR CASE $6::text
  WHEN 'revoked' THEN k.revoked_at IS NOT NULL
  WHEN 'expired' THEN k.revoked_at IS NULL AND k.expires_at IS NOT NULL AND k.expires_at <= now()
  WHEN 'paused' THEN k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now()) AND k.paused_at IS NOT NULL
  WHEN 'active' THEN k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now()) AND k.paused_at IS NULL
  ELSE false
 END)`
	var whereClause string
	var args []any
	if personal {
		whereClause = ` WHERE k.id<$1
 AND k.created_by=$2 AND k.personal
 AND k.project_id IS NOT NULL
 AND k.workload_issuer_id IS NULL` + commonFilters + `
 AND ($7::uuid IS NULL OR k.project_id=$7)
 ORDER BY k.id DESC LIMIT $8`
		args = []any{p.Before, principal.UserID(), principal.AllProjects, principal.ProjectIDs(), filter.searchPattern, filter.status, filter.projectFilter, p.Limit + 1}
	} else {
		whereClause = ` WHERE k.id<$1
 AND ($2::uuid IS NULL OR k.created_by=$2)` + commonFilters + `
 AND ((NOT $7 AND $8::uuid IS NULL) OR ($7 AND k.project_id IS NULL) OR ($8::uuid IS NOT NULL AND k.project_id=$8))
 ORDER BY k.id DESC LIMIT $9`
		args = []any{p.Before, filter.createdBy, principal.AllProjects, principal.ProjectIDs(), filter.searchPattern, filter.status, filter.installationOnly, filter.projectFilter, p.Limit + 1}
	}
	items, err := database.QueryRows[apiKeyListItem](r.Context(), a.server.Pool, `SELECT `+keyOverlapsSQL("")+`,COALESCE(k.policy->'allow_provider_state','false'::jsonb),COALESCE(NULLIF(k.policy->'allowed_agents','null'::jsonb),'[]'::jsonb),
	COALESCE(NULLIF(k.policy->'allowed_attribution_keys','null'::jsonb),'[]'::jsonb),COALESCE(NULLIF(k.policy->'allowed_cidrs','null'::jsonb),'[]'::jsonb),COALESCE(NULLIF(k.policy->'allowed_route_groups','null'::jsonb),'[]'::jsonb),
	k.policy->'allowed_routes',COALESCE(NULLIF(k.policy->'allowed_toolsets','null'::jsonb),'[]'::jsonb),COALESCE(NULLIF(k.policy->'attribution_defaults','null'::jsonb),'{}'::jsonb),
	COALESCE(k.policy->'auto_rotate','false'::jsonb),k.policy->'auto_rotate_overlap_seconds',
	`+a.keyBudgetSQL()+`,k.policy->'budget_duration',COALESCE(NULLIF(k.policy->'budget_fallbacks','null'::jsonb),'{}'::jsonb),k.budget_group_id::text,COALESCE(k.policy->>'cost_basis','cost'),
	to_json(k.created_at)#>>'{}',k.created_by::text,u.email,
	k.effective_limits,k.policy->'end_user_policy',k.policy->'end_user_source',
	COALESCE(k.policy->>'enforcement_mode','hard'),k.etag::text,to_json(k.expires_at)#>>'{}',COALESCE(k.policy->'forbid_response_cache','false'::jsonb),
	k.id::text,k.policy->'limit_template',k.lookup_id,
	k.policy->'max_concurrency',k.policy->'max_priority',COALESCE(NULLIF(k.policy->'model_limits','null'::jsonb),'{}'::jsonb),k.name,
	to_json(k.paused_at)#>>'{}',k.personal,k.policy->'priority',k.project_id::text,
	pr.name,COALESCE(NULLIF(k.policy->'regional_limits','null'::jsonb),'{}'::jsonb),k.policy->'requests_per_minute',
	COALESCE(NULLIF(k.policy->'required_attribution_keys','null'::jsonb),'[]'::jsonb),COALESCE(k.policy->'response_metadata','false'::jsonb),to_json(k.revoked_at)#>>'{}',
	COALESCE(k.policy->'rollover_overspend','false'::jsonb),k.policy->'rollover_unused_cap',
	to_json(k.rotated_at)#>>'{}',to_json(`+rotatedSecretClaimExpiresSQL+`)#>>'{}',to_json(CASE WHEN k.policy->>'rotation_interval_days' IS NOT NULL THEN COALESCE(k.rotated_at,k.created_at)+make_interval(secs=>86400.0*(k.policy->>'rotation_interval_days')::int) END)#>>'{}',k.policy->'rotation_interval_days',
	COALESCE(NULLIF(k.policy->'route_limits','null'::jsonb),'{}'::jsonb),k.policy->'run_limits',k.policy->'scopes',
	to_json(k.spend_reset_at)#>>'{}',k.policy->'throttle_percent',k.policy->'throttle_requests_per_minute',k.policy->'throttle_tokens_per_minute',k.policy->'tokens_per_minute',k.policy->'total_cost_limit',k.workload_digest,k.workload_issuer_id::text,
	k.workload_mapping`+keyFrom+whereClause, args...)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.ListReplyBy(items, p, func(item apiKeyListItem) string { return item.ID }), nil
}
func (a *API) apiKey(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	id, err := httpkit.IDParam(r, "api_key_id")
	if err != nil {
		return httpkit.Reply{}, err
	}
	var data []byte
	var etag string
	var projectID *string
	failures := a.overlaps.PendingFailures(id)
	if err = a.server.Pool.QueryRow(r.Context(), "SELECT "+a.keyJSON(overlapDetailFields)+",k.etag::text,k.project_id::text"+keyFrom+" WHERE k.id=$1", id, failures).Scan(&data, &etag, &projectID); err != nil {
		return httpkit.Reply{}, err
	}
	if err := p.Project(projectID, authz.View); err != nil {
		return httpkit.Reply{}, err
	}
	return httpkit.Detail(json.RawMessage(data), etag), nil
}
