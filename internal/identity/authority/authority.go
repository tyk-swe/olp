package authority

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/domain/attribution"
)

// Sentinel admission errors.
var (
	ErrStaleAuthority = errors.New("key authority is stale")
	ErrInvalidKey     = errors.New("invalid API key")
	ErrPausedKey      = errors.New("api key is paused")
)

// Authority is durable input for the independent runtime authority refresh. Lookup never
// grants one positive scope through the other or applies unenforced limits.
// LookupID is the public lookup segment of the secret, which identifies the key
// in shared state that must never carry the key's internal identifier.
type Authority struct {
	excluded, sharedExcluded       Dimensions
	ID, Issuer, LookupID           string
	LimitLookupID                  string
	SnapshotID                     string
	ExpiresAt, RevokedAt, PausedAt *time.Time
	SecretOverlap                  *SecretOverlap `json:"-"`
	Policy                         KeyPolicy
	allowedGroupRoutes             map[string]struct{}

	WorkloadIssuerID *string
	WorkloadDigest   string
	WorkloadRevision string
	WorkloadMapping  string

	AgentPrincipal        bool
	TaskCapability        *TaskCapability
	DelegationAgentLimits *DelegationAgentLimits
	DelegationAgentID     string
	DelegationMemberID    string
	DelegationPairDigest  string
	DelegationTokenDigest string

	BudgetGroup               BudgetGroupPolicy
	BudgetIncreases           map[string]string
	InstallationID            string
	InstallationBudget        *BudgetPolicy
	OrganizationID            *string
	OrganizationBudget        *BudgetPolicy
	ProjectID                 *string
	ProjectBudget             *BudgetPolicy
	ProjectAttributionBudgets AttributionBudgets
	ProjectAttributionPolicy  attribution.Policy
	ProjectEndUserPolicy      *EndUserPolicy
	ProjectEndUsers           *ProjectEndUsers

	// Attribution is resolved request-local metadata, never cached key authority.
	Attribution map[string]string
	// EndUserDigest is request-local, never part of the cached key authority.
	EndUserDigest string
}

// HasEndUserPolicy reports whether any key-level or project-level end-user
// policy or registry entry is active for this authority.
func (a *Authority) HasEndUserPolicy() bool {
	return a.Policy.EndUserPolicy != nil || a.ProjectEndUserPolicy != nil || a.ProjectEndUsers.Active()
}

type SecretOverlap struct {
	LookupID  string
	ExpiresAt time.Time
}

type TaskCapability struct {
	Digest           string
	RouteRevisions   []string
	ToolsetRevisions []string
}

type TaskDerivation struct {
	Identity         Authority
	SnapshotID       string
	WorkloadRevision string
	ExpiresAt        *time.Time
	EndUserDigest    string
	Capability       *TaskCapability
}

func (a Authority) TaskAuthority(spec TaskDerivation) Authority {
	next := a.WithRequestContext(a.Attribution, spec.EndUserDigest)
	next.SecretOverlap = nil
	next.TaskCapability = spec.Capability
	next.SnapshotID = spec.SnapshotID
	next.WorkloadIssuerID = spec.Identity.WorkloadIssuerID
	next.WorkloadDigest = spec.Identity.WorkloadDigest
	next.WorkloadRevision = spec.WorkloadRevision
	next.WorkloadMapping = spec.Identity.WorkloadMapping
	next.ID = spec.Identity.ID
	next.LookupID = spec.Identity.LookupID
	next.LimitLookupID = spec.Identity.LimitLookupID
	next.ExpiresAt = spec.ExpiresAt
	next.RevokedAt = spec.Identity.RevokedAt
	next.PausedAt = spec.Identity.PausedAt
	return next
}

func (a Authority) WithRequestContext(attribution map[string]string, endUserDigest string) Authority {
	next := a
	next.Attribution = maps.Clone(attribution)
	next.EndUserDigest = endUserDigest
	return next
}

func (a Authority) Allows(scope, route string, projectID *string, now time.Time) bool {
	if (a.ProjectID == nil) != (projectID == nil) || (a.ProjectID != nil && *a.ProjectID != *projectID) {
		return false
	}
	return a.allowsScope(scope, now) && a.allowsRoute(route)
}

// ModelRouteAllowlist checks the key's lifecycle and scope once for a catalog
// lookup. The caller must still restrict the routes to the key's project.
func (a Authority) ModelRouteAllowlist(now time.Time) ([]string, bool) {
	if !a.allowsScope("models_read", now) {
		return nil, false
	}
	return a.RouteAllowlist(), true
}

func (a Authority) allowsScope(scope string, now time.Time) bool {
	if scope != "inference" && scope != "models_read" && scope != "guardrails" {
		return false
	}
	if a.RevokedAt != nil || a.PausedAt != nil || (a.ExpiresAt != nil && !a.ExpiresAt.After(now)) {
		return false
	}
	return slices.Contains(a.Policy.Scopes, scope)
}

// LimitsLookup remains stable across secret rotations, sharing counters with
// requests already in flight and every still-valid secret for this key.
func (a Authority) LimitsLookup() string {
	if a.LimitLookupID != "" {
		return a.LimitLookupID
	}
	return a.LookupID
}

// AllowsResource is deliberately separate from route authorization. A route
// group, inference scope, or installation-wide key cannot grant project tools.
// The caller also checks the resource's current publication and revocation.
func (a Authority) AllowsResource(scope, id, project string, now time.Time) bool {
	if a.ProjectID == nil || *a.ProjectID != project || a.RevokedAt != nil || a.PausedAt != nil || a.ExpiresAt != nil && !a.ExpiresAt.After(now) || !slices.Contains(a.Policy.Scopes, scope) {
		return false
	}
	switch scope {
	case "tools":
		return slices.Contains(a.Policy.AllowedToolsets, id)
	case "agents":
		return slices.Contains(a.Policy.AllowedAgents, id)
	case "traces_write", "logs_write":
		return id == ""
	default:
		return false
	}
}
