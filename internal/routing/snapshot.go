// Package routing owns immutable serving configuration, pure validation and
// selection. Runtime owns publication, installation and live authority.
package routing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/agent"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/guardrails"
)

// Generation identifies one published runtime configuration.
type Generation struct {
	ID          string    `json:"id"`
	Ordinal     int64     `json:"ordinal"`
	ActivatedAt time.Time `json:"activated_at"`
}

// Capability is one published (model, operation, surface, mode) tuple.
type Capability struct {
	Model     string `json:"model"`
	Operation string `json:"operation"`
	Surface   string `json:"surface"`
	Mode      string `json:"mode"`
	ToolCalls bool   `json:"tool_calls,omitempty"`
}

// Slot is a credential slot pinned to an exact credential version.
type Slot struct {
	idUUID            parsedUUID
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Enabled           bool     `json:"enabled"`
	Priority          int      `json:"priority"`
	Weight            int64    `json:"weight"`
	CredentialID      *string  `json:"credential_id"`
	CredentialVersion *int     `json:"credential_version"`
	AllowedModels     []string `json:"allowed_models,omitempty"`
	AllowedRoutes     []string `json:"allowed_routes,omitempty"`
	AllowedAPIKeys    []string `json:"allowed_api_keys,omitempty"`
	Limits
}

// Allows applies the published slot restrictions shared by live requests and
// simulation. Credential authority and transient health are checked by callers.
func (s *Slot) Allows(model, route, keyID string) bool {
	return s.AllowsModelRoute(model, route) &&
		(len(s.AllowedAPIKeys) == 0 || (keyID != "" && slices.Contains(s.AllowedAPIKeys, keyID)))
}

func (s *Slot) AllowsModelRoute(model, route string) bool {
	return s.Enabled &&
		(len(s.AllowedModels) == 0 || slices.Contains(s.AllowedModels, model)) &&
		(len(s.AllowedRoutes) == 0 || slices.Contains(s.AllowedRoutes, route))
}

type Limits struct {
	MaxConcurrency        *int64 `json:"max_concurrency,omitempty"`
	RequestsPerMinute     *int64 `json:"requests_per_minute,omitempty"`
	TokensPerMinute       *int64 `json:"tokens_per_minute,omitempty"`
	InputTokensPerMinute  *int64 `json:"input_tokens_per_minute,omitempty"`
	OutputTokensPerMinute *int64 `json:"output_tokens_per_minute,omitempty"`
	Supply
}

// Configured returns nil for a quota that declares no bounds.
func (l *Limits) Configured() *Limits {
	if l == nil || (l.RequestsPerMinute == nil && !l.TokenLimited() && l.MaxConcurrency == nil && l.Costs() == nil) {
		return nil
	}
	return l
}

func (l *Limits) TokenLimited() bool {
	return l != nil && (l.TokensPerMinute != nil || l.InputTokensPerMinute != nil || l.OutputTokensPerMinute != nil)
}

func (s *Slot) TokenLimited() bool {
	return s != nil && s.Limits.TokenLimited()
}

func ValidCommitmentPeriod(period string) bool {
	return period == "hour" || period == "day" || period == "month"
}

// Commitment is a provider's provisioned-capacity agreement: an amount owed
// each UTC calendar period, allocated across priced attempts in proportion to
// their list cost.
type Commitment struct {
	ID          string     `json:"id,omitempty"`
	EffectiveAt *time.Time `json:"effective_at,omitempty"`
	EndsAt      *time.Time `json:"ends_at,omitempty"`
	Amount      string     `json:"amount"`
	Period      string     `json:"period"`
}

// Bounds of a connection's active health probe interval, in seconds.
const (
	MinProbeIntervalSeconds = 60
	MaxProbeIntervalSeconds = 86400
)

// HealthProbe opts a connection into active health probing: one bounded
// synthetic request per probed model each interval, across the whole fleet.
// Probes cost money, so a connection without one is never probed.
type HealthProbe struct {
	IntervalSeconds int64 `json:"interval_seconds"`
}

// Validate checks the probe interval.
func (p *HealthProbe) Validate(field string) error {
	if p.IntervalSeconds < MinProbeIntervalSeconds || p.IntervalSeconds > MaxProbeIntervalSeconds {
		return invalidValue(field+".interval_seconds", "Probe at most once a minute and at least once a day.")
	}
	return nil
}

// Interval is the time between two probes of one model.
func (p *HealthProbe) Interval() time.Duration {
	return time.Duration(p.IntervalSeconds) * time.Second
}

type Provider struct {
	metadata        map[string]decodedMetadata
	capabilitySet   map[capabilityKey]bool
	modelOps        map[string]map[string]struct{}
	compiledProfile *connectors.CompiledProfile
	config.Identity[string]
	config.Options[string]
	Plugin            *connectors.PluginProfile `json:"plugin,omitempty"`
	ID                string                    `json:"id"`
	Name              string                    `json:"name"`
	Enabled           bool                      `json:"enabled"`
	DefaultSlotID     string                    `json:"default_slot_id,omitempty"`
	ActiveCredential  *string                   `json:"active_credential"`
	Capabilities      []Capability              `json:"capabilities"`
	RevisionID        string                    `json:"revision_id"`
	ProjectID         *string                   `json:"project_id,omitempty"`
	Limits            *Limits                   `json:"limits,omitempty"`
	Commitment        *Commitment               `json:"commitment,omitempty"`
	PendingCommitment *Commitment               `json:"pending_commitment,omitempty"`
	HealthProbe       *HealthProbe              `json:"health_probe,omitempty"`
	HealthPolicy      *HealthPolicyOverride     `json:"health_policy,omitempty"`
	SharedTokenQuotas []SharedTokenQuota        `json:"shared_token_quotas,omitempty"`
	Slots             []Slot                    `json:"slots,omitempty"`
	ObservedPrincipal string                    `json:"observed_principal,omitempty"`
}

// Target is one route attempt candidate.
type Target struct {
	routingUUID   parsedUUID
	ID            string `json:"id"`
	ProviderID    string `json:"provider_id"`
	ProviderModel string `json:"provider_model"`
	Priority      int    `json:"priority"`
	Weight        int64  `json:"weight"`
	Timeout       int64  `json:"timeout"`
	RoutingID     string `json:"routing_id"`
	// Tags name the target for route selectors.
	Tags []string `json:"tags,omitempty"`
	// Shadow marks a target that only receives mirrored traffic.
	Shadow *Shadow `json:"shadow,omitempty"`
}

// Route is the latest published revision of one slug.
type Route struct {
	routingUUID          parsedUUID
	ID                   string        `json:"id"`
	Slug                 string        `json:"slug"`
	Operations           []string      `json:"operations"`
	OverallTimeout       int64         `json:"overall_timeout"`
	MaxAttempts          int           `json:"max_attempts"`
	Targets              []Target      `json:"targets"`
	RoutingID            string        `json:"routing_id"`
	RevisionID           string        `json:"revision_id,omitempty"`
	Revision             int           `json:"revision,omitempty"`
	PublishedAt          time.Time     `json:"published_at"`
	Policy               *Policy       `json:"policy,omitempty"`
	ProjectID            *string       `json:"project_id,omitempty"`
	Fidelity             RouteFidelity `json:"fidelity"`
	ExposeUpstreamModels bool          `json:"expose_upstream_models,omitempty"`
	Behavior
}

// Snapshot is mutable construction data. ReadOnly detaches the published view.
type Snapshot struct {
	AgentPublications        []agent.Revision         `json:"agent_publications,omitempty"`
	MCPServers               []MCPServer              `json:"mcp_servers,omitempty"`
	Commitments              map[string][]Commitment  `json:"commitments,omitempty"`
	Guardrails               *guardrails.Registry     `json:"guardrails,omitempty"`
	CodeRoutes               map[string]code.Route    `json:"code_routes,omitempty"`
	CodePaidConnections      map[string]Provider      `json:"code_paid_connections,omitempty"`
	CodeConnections          map[string]Configuration `json:"code_connections,omitempty"`
	Generation               Generation               `json:"generation"`
	Providers                map[string]Provider      `json:"providers"`
	Routes                   map[string]Route         `json:"routes"`
	InstallationPolicy       *Policy                  `json:"installation_policy,omitempty"`
	InstallationHealthPolicy *HealthPolicy            `json:"installation_health_policy,omitempty"`
	KeyPolicies              map[string]*Policy       `json:"key_policies,omitempty"`
	contracts                compiledContracts
	artifacts                compiledArtifacts
	policies                 *policyCache
}

type compiledArtifacts struct {
	agentPublications    *agentPublicationIndex
	guardrailIndex       *guardrails.Index
	mcpTools             map[string]compiledMCPToolset
	guardrailEngines     map[string]guardrails.Engines
	toolGuardrailEngines map[string]guardrails.Engines
	hasBodyLimits        bool
	codeRevisions        map[string]codeRevision
	routeSlugs           []string
	routesByScope        map[routeScope][]string
	wildcardByPrefix     map[string]string
	routeCapabilities    map[string]RouteCapabilities
}

// Digest returns the SHA-256 of the canonical JSON encoding of the serving
// content. The generation identity is excluded so republishing unchanged
// configuration yields the same digest.
func (s *Snapshot) Digest() (string, error) {
	encoded, err := json.Marshal(struct {
		AgentPublications        []agent.Revision         `json:"agent_publications,omitempty"`
		MCPServers               []MCPServer              `json:"mcp_servers,omitempty"`
		Commitments              map[string][]Commitment  `json:"commitments,omitempty"`
		Guardrails               *guardrails.Registry     `json:"guardrails,omitempty"`
		CodeRoutes               map[string]code.Route    `json:"code_routes,omitempty"`
		CodePaidConnections      map[string]Provider      `json:"code_paid_connections,omitempty"`
		CodeConnections          map[string]Configuration `json:"code_connections,omitempty"`
		Providers                map[string]Provider      `json:"providers"`
		Routes                   map[string]Route         `json:"routes"`
		InstallationPolicy       *Policy                  `json:"installation_policy,omitempty"`
		InstallationHealthPolicy *HealthPolicy            `json:"installation_health_policy,omitempty"`
		KeyPolicies              map[string]*Policy       `json:"key_policies,omitempty"`
	}{s.AgentPublications, s.MCPServers, s.Commitments, s.Guardrails, s.CodeRoutes, s.CodePaidConnections, s.CodeConnections, s.Providers, s.Routes, s.InstallationPolicy, s.InstallationHealthPolicy, s.KeyPolicies})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func (p *Provider) SupportsToolCalls(model, surface, mode string) bool {
	if p.capabilitySet != nil {
		return p.capabilitySet[capabilityKey{model: model, operation: "generation", surface: surface, mode: mode}]
	}
	return slices.ContainsFunc(p.Capabilities, func(c Capability) bool {
		return c.Model == model && c.Operation == "generation" && c.Surface == surface && c.Mode == mode && c.ToolCalls
	})
}

// validate rejects snapshots that could not serve safely: dangling references,
// non-positive budgets, malformed identifiers.
func (s *Snapshot) validate() (map[string]*connectors.CompiledProfile, error) {
	if err := agent.ValidateRevisions(s.AgentPublications); err != nil {
		return nil, err
	}
	if err := s.validateMCPServers(); err != nil {
		return nil, err
	}
	if err := s.validateSharedTokenQuotas(); err != nil {
		return nil, err
	}
	if err := s.validateCodeMode(); err != nil {
		return nil, err
	}
	if _, err := uuid.Parse(s.Generation.ID); err != nil || s.Generation.Ordinal < 0 {
		return nil, errors.New("generation identity is malformed")
	}
	compiledProfiles := make(map[string]*connectors.CompiledProfile, len(s.Providers))
	if s.InstallationHealthPolicy != nil {
		if err := s.InstallationHealthPolicy.Validate("installation_health_policy"); err != nil {
			return nil, err
		}
	}
	for id, p := range s.Providers {
		if id != p.ID || !validUUID(p.ID) || p.RevisionID == "" || p.Name == "" || p.Kind == "" {
			return nil, fmt.Errorf("provider %q is malformed", id)
		}
		if err := p.HealthPolicy.Validate(fmt.Sprintf("providers[%s].health_policy", id)); err != nil {
			return nil, err
		}
		if err := connectors.ValidateCredentialSource(p.CredentialSource, p.Kind, p.Connector().AuthMode); err != nil {
			return nil, err
		}
		compiled, err := p.Connector().CompileProfile()
		if err != nil {
			return nil, fmt.Errorf("provider %q profile: %w", id, err)
		}
		compiledProfiles[id] = compiled
		if p.Network != nil && p.Network.CredentialID != "" && !validUUID(p.Network.CredentialID) {
			return nil, fmt.Errorf("provider %q network credential reference is malformed", id)
		}
		if p.ActiveCredential != nil && !validUUID(*p.ActiveCredential) {
			return nil, fmt.Errorf("provider %q credential reference is malformed", id)
		}
		seen := map[string]bool{}
		for _, slot := range p.Slots {
			if !validUUID(slot.ID) || seen[slot.ID] || slot.Weight < 1 {
				return nil, fmt.Errorf("provider %q slot is malformed", id)
			}
			seen[slot.ID] = true
			if slot.CredentialID != nil && !validUUID(*slot.CredentialID) {
				return nil, fmt.Errorf("provider %q slot credential reference is malformed", id)
			}
		}
	}
	for slug, r := range s.Routes {
		if slug != r.Slug || !ids.ValidRouteSlug(slug) || !validUUID(r.ID) || !validUUID(r.RoutingID) {
			return nil, fmt.Errorf("route %q is malformed", slug)
		}
		if r.OverallTimeout < 1 || r.MaxAttempts < 1 || len(r.Operations) == 0 || len(r.Targets) == 0 {
			return nil, fmt.Errorf("route %q has no serving budget or targets", slug)
		}
		if err := validateFidelity(r.Fidelity); err != nil {
			return nil, fmt.Errorf("route %q fidelity: %w", slug, err)
		}
		if err := r.ValidatePassthrough(); err != nil {
			return nil, fmt.Errorf("route %q: %w", slug, err)
		}
		seen := map[string]bool{}
		wildcardRoute := ids.IsWildcardRouteSlug(slug)
		for _, t := range r.Targets {
			if !validUUID(t.ID) || !validUUID(t.RoutingID) || seen[t.ID] || t.Weight < 1 || t.Timeout < 1 || t.ProviderModel == "" {
				return nil, fmt.Errorf("route %q target is malformed", slug)
			}
			if IsWildcardTargetPattern(t.ProviderModel) {
				if !wildcardRoute || !ValidWildcardTargetPattern(t.ProviderModel) {
					return nil, fmt.Errorf("route %q target model pattern is malformed", slug)
				}
			}
			seen[t.ID] = true
			if _, ok := s.Providers[t.ProviderID]; !ok {
				return nil, fmt.Errorf("route %q references unknown provider %s", slug, t.ProviderID)
			}
		}
		if err := s.validateCallerCostPolicy(r); err != nil {
			return nil, err
		}

	}
	if err := checkRouteGraph(s.Routes); err != nil {
		return nil, err
	}
	return compiledProfiles, nil
}

// Compile installs all derived contracts atomically. A failed compilation leaves
// the previous compiled snapshot untouched.
func (s *Snapshot) Compile() error {
	return s.compile(false)
}

func (s *Snapshot) compile(retained bool) error {
	providerProfiles, err := s.validate()
	if err != nil {
		return err
	}
	next := *s
	next.Providers = compileProviderMetadata(s.Providers)
	for id, provider := range next.Providers {
		provider.compiledProfile = providerProfiles[id]
		next.Providers[id] = provider
	}
	next.CodePaidConnections = compileProviderMetadata(s.CodePaidConnections)
	for id, provider := range next.CodePaidConnections {
		if compiled, err := provider.Connector().CompileProfile(); err == nil {
			provider.compiledProfile = compiled
			next.CodePaidConnections[id] = provider
		}
	}
	next.compileRoutingCache()
	next.Guardrails = s.Guardrails.Clone()
	next.artifacts = compiledArtifacts{}
	next.compileRouteArtifacts()
	if err := next.compileGuardrails(); err != nil {
		return err
	}
	if err := next.compileCodeMode(); err != nil {
		return err
	}
	next.compileAgentPublications()
	next.compileMCP()
	for _, route := range next.Routes {
		if route.MaxBodyBytes != nil {
			next.artifacts.hasBodyLimits = true
			break
		}
	}
	contracts, err := next.compileContracts(retained)
	if err != nil {
		return err
	}
	next.contracts = contracts
	*s = next
	return nil
}

func validUUID(value string) bool {
	_, err := uuid.Parse(value)
	return err == nil && len(value) == 36
}

func (p *Provider) Connector() connectors.Config {
	identity := p.Identity
	if identity.AuthMode == "" {
		identity.AuthMode = connectors.AuthAPIKey
	}
	return identity.Connector(p.Options, p.Plugin, p.CredentialSource, p.ObservedPrincipal).WithCompiledProfile(p.compiledProfile)
}

// HasBodyLimits reports whether ingress needs byte measurements for ordinary routes.
func (s *Snapshot) HasBodyLimits() bool { return s != nil && s.artifacts.hasBodyLimits }

// commitmentAt resolves published effective and pending obligations without IO.
func (p Provider) CommitmentAt(at time.Time) *Commitment {
	for _, c := range []*Commitment{p.PendingCommitment, p.Commitment} {
		if c != nil && (c.EffectiveAt == nil || !at.Before(*c.EffectiveAt)) && (c.EndsAt == nil || at.Before(*c.EndsAt)) {
			return c
		}
	}
	return nil
}

// commitmentAt also resolves obligations of removed connections, which can
// remain payable after their serving configuration has disappeared.
func (s *Snapshot) commitmentAt(providerID string, at time.Time) *Commitment {
	if s == nil {
		return nil
	}
	if s.Commitments != nil {
		for i := range s.Commitments[providerID] {
			c := &s.Commitments[providerID][i]
			if (c.EffectiveAt == nil || !at.Before(*c.EffectiveAt)) && (c.EndsAt == nil || at.Before(*c.EndsAt)) {
				return c
			}
		}
		return nil
	}
	return s.Providers[providerID].CommitmentAt(at)
}
