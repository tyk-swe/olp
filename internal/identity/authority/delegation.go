package authority

import (
	"slices"
	"time"
)

type DelegationAgentLimits struct {
	ID               string
	LookupID         string
	WorkloadIssuerID *string
	WorkloadDigest   string
	WorkloadRevision string
	WorkloadMapping  string
	Limits           AdmissionLimits
}

type DelegationDerivation struct {
	Scopes      []string
	Routes      []string
	Toolsets    []string
	Agents      []string
	Agent       Authority
	MemberID    string
	PairDigest  string
	TokenDigest string
	ExpiresAt   time.Time
}

func (a Authority) Delegated(spec DelegationDerivation) *Authority {
	next := a
	next.SecretOverlap = nil
	next.TaskCapability = nil
	next.allowedGroupRoutes = nil
	next.DelegationAgentID = spec.Agent.ID
	next.DelegationMemberID = spec.MemberID
	next.DelegationPairDigest = spec.PairDigest
	next.DelegationTokenDigest = spec.TokenDigest
	next.DelegationAgentLimits = &DelegationAgentLimits{
		ID:               spec.Agent.ID,
		LookupID:         spec.Agent.LimitsLookup(),
		WorkloadIssuerID: spec.Agent.WorkloadIssuerID,
		WorkloadDigest:   spec.Agent.WorkloadDigest,
		WorkloadRevision: spec.Agent.WorkloadRevision,
		WorkloadMapping:  spec.Agent.WorkloadMapping,
		Limits:           spec.Agent.Policy.AdmissionLimits(),
	}
	next.Policy.Scopes = slices.Clone(spec.Scopes)
	next.Policy.AllowedRoutes = slices.Clone(spec.Routes)
	next.Policy.AllowedRouteGroups = nil
	next.Policy.AllowedToolsets = slices.Clone(spec.Toolsets)
	next.Policy.AllowedAgents = slices.Clone(spec.Agents)
	next.Policy.ForbidResponseCache = a.Policy.ForbidResponseCache || spec.Agent.Policy.ForbidResponseCache
	next.Policy.AllowProviderState = a.Policy.AllowProviderState && spec.Agent.Policy.AllowProviderState
	expiresAt := spec.ExpiresAt
	next.ExpiresAt = &expiresAt
	return &next
}

func CanConsentToDelegation(role, scope, projectRole string) bool {
	switch role {
	case "owner", "operator", "developer":
		return scope == "global" || projectRole == "manager"
	default:
		return false
	}
}
