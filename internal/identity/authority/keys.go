package authority

import (
	"net/netip"
	"time"

	"github.com/tyk-swe/olp/internal/limits"
)

type KeyPolicy struct {
	RunLimits                 *limits.WorkflowBounds `json:"run_limits,omitempty"`
	AllowedToolsets           []string               `json:"allowed_toolsets,omitempty"`
	AllowedAgents             []string               `json:"allowed_agents,omitempty"`
	ForbidResponseCache       bool                   `json:"forbid_response_cache"`
	LimitTemplate             *string                `json:"limit_template"`
	RouteLimits               RouteLimits            `json:"route_limits"`
	ModelLimits               ModelLimits            `json:"model_limits,omitempty"`
	BudgetFallbacks           BudgetFallbacks        `json:"budget_fallbacks,omitempty"`
	RegionalLimits            RegionalLimits         `json:"regional_limits"`
	RotationIntervalDays      *int                   `json:"rotation_interval_days"`
	AutoRotate                bool                   `json:"auto_rotate,omitempty"`
	AutoRotateOverlapSeconds  *int                   `json:"auto_rotate_overlap_seconds,omitempty"`
	AllowedRouteGroups        []string               `json:"allowed_route_groups"`
	RequiredAttributionKeys   []string               `json:"required_attribution_keys"`
	AttributionDefaults       map[string]string      `json:"attribution_defaults"`
	Scopes                    []string               `json:"scopes"`
	AllowedRoutes             []string               `json:"allowed_routes"`
	AllowedCIDRs              []string               `json:"allowed_cidrs"`
	AllowedAttributionKeys    []string               `json:"allowed_attribution_keys"`
	RequestsPerMinute         *int64                 `json:"requests_per_minute"`
	TokensPerMinute           *int64                 `json:"tokens_per_minute"`
	MaxConcurrency            *int64                 `json:"max_concurrency"`
	DailyCostLimit            *string                `json:"daily_cost_limit"`
	MonthlyCostLimit          *string                `json:"monthly_cost_limit"`
	WeeklyCostLimit           *string                `json:"weekly_cost_limit"`
	TotalCostLimit            *string                `json:"total_cost_limit,omitempty"`
	BudgetDuration            *string                `json:"budget_duration,omitempty"`
	ExpiresAt                 *time.Time             `json:"expires_at"`
	CostBasis                 string                 `json:"cost_basis,omitempty"`
	EnforcementMode           string                 `json:"enforcement_mode,omitempty"`
	ThrottlePercent           *int                   `json:"throttle_percent,omitempty"`
	ThrottleRequestsPerMinute *int64                 `json:"throttle_requests_per_minute,omitempty"`
	ThrottleTokensPerMinute   *int64                 `json:"throttle_tokens_per_minute,omitempty"`
	RolloverOverspend         bool                   `json:"rollover_overspend,omitempty"`
	RolloverUnusedCap         *string                `json:"rollover_unused_cap,omitempty"`
	AllowProviderState        bool                   `json:"allow_provider_state"`
	ResponseMetadata          bool                   `json:"response_metadata"`
	EndUserSource             *string                `json:"end_user_source"`
	EndUserPolicy             *EndUserPolicy         `json:"end_user_policy"`
	// Priority is the admission class the key's requests queue in, normal
	// when unset; MaxPriority is the highest class a request may choose
	// through the routing header, the key's own priority when unset.
	Priority    *string `json:"priority,omitempty"`
	MaxPriority *string `json:"max_priority,omitempty"`
}

func (p KeyPolicy) DefaultPriority() string {
	if p.Priority != nil {
		return *p.Priority
	}
	return "normal"
}

func (p KeyPolicy) PriorityCeiling() string {
	if p.MaxPriority != nil {
		return *p.MaxPriority
	}
	return p.DefaultPriority()
}

const MaxKeyCIDRs = 64

// AllowsClientIP evaluates the address resolved by the gateway's trusted-proxy
// policy. Empty ranges impose no network restriction. Invalid persisted policy
// or an unparseable client address fails closed for restricted keys.
func (a Authority) AllowsClientIP(clientIP string) bool {
	if len(a.Policy.AllowedCIDRs) == 0 {
		return true
	}
	addr, err := netip.ParseAddr(clientIP)
	if err != nil || addr.Zone() != "" || len(a.Policy.AllowedCIDRs) > MaxKeyCIDRs {
		return false
	}
	allowed := false
	for _, value := range a.Policy.AllowedCIDRs {
		prefix, err := netip.ParsePrefix(value)
		if err != nil || prefix.Addr().Is4In6() {
			return false
		}
		allowed = allowed || prefix.Contains(addr.Unmap())
	}
	return allowed
}
