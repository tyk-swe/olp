package routing

import (
	"bytes"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/limits"
)

// Clone owns all published configuration values. Derived contracts are omitted
// and must be compiled by the new owner before serving.
func (s *Snapshot) Clone() *Snapshot {
	if s == nil {
		return nil
	}
	out := &Snapshot{Commitments: maps.Clone(s.Commitments), Generation: s.Generation, Providers: maps.Clone(s.Providers), Routes: maps.Clone(s.Routes), CodeRoutes: maps.Clone(s.CodeRoutes), CodeConnections: maps.Clone(s.CodeConnections), CodePaidConnections: maps.Clone(s.CodePaidConnections), InstallationPolicy: s.InstallationPolicy.Clone(), InstallationHealthPolicy: ptr.Clone(s.InstallationHealthPolicy), KeyPolicies: maps.Clone(s.KeyPolicies)}
	out.Guardrails = s.Guardrails.Clone()
	out.MCPServers = make([]MCPServer, 0, len(s.MCPServers))
	for _, server := range s.MCPServers {
		tools := make([]MCPTool, 0, len(server.Tools))
		for _, tool := range server.Tools {
			tools = append(tools, MCPTool{Name: tool.Name, Description: tool.Description, InputSchema: slices.Clone(tool.InputSchema)})
		}
		out.MCPServers = append(out.MCPServers, MCPServer{
			ID: server.ID, ProjectID: server.ProjectID, RevisionID: server.RevisionID, Endpoint: server.Endpoint,
			Transport: server.Transport, Protocol: server.Protocol, Digest: server.Digest,
			CredentialID: ptr.Clone(server.CredentialID), UnitPrice: ptr.Clone(server.UnitPrice), ToolPrices: maps.Clone(server.ToolPrices),
			OAuth: server.OAuth.Clone(), Delegation: server.Delegation.Clone(), Stdio: server.Stdio.Clone(), OpenAPI: server.OpenAPI.Clone(),
			CallsPerMinute: server.CallsPerMinute, MaxConcurrency: server.MaxConcurrency,
			PerKeyCallsPerMinute: server.PerKeyCallsPerMinute, PerKeyMaxConcurrency: server.PerKeyMaxConcurrency,
			Tools: tools,
		})
	}
	out.AgentPublications = slices.Clone(s.AgentPublications)
	for i, v := range out.AgentPublications {
		out.AgentPublications[i] = agent.CloneRevision(v)
	}
	for id, values := range out.Commitments {
		values = slices.Clone(values)
		for i := range values {
			values[i].EffectiveAt = ptr.Clone(values[i].EffectiveAt)
			values[i].EndsAt = ptr.Clone(values[i].EndsAt)
		}
		out.Commitments[id] = values
	}
	for id, p := range out.Providers {
		out.Providers[id] = cloneProvider(p)
	}
	for id, r := range out.Routes {
		out.Routes[id] = cloneRoute(r)
	}
	for id, p := range out.KeyPolicies {
		out.KeyPolicies[id] = p.Clone()
	}
	for id, r := range out.CodeRoutes {
		out.CodeRoutes[id] = cloneCodeRoute(r)
	}
	for id, p := range out.CodePaidConnections {
		out.CodePaidConnections[id] = cloneProvider(p)
	}
	for id, c := range out.CodeConnections {
		out.CodeConnections[id] = cloneConfiguration(c)
	}
	return out
}

func (p *Policy) Clone() *Policy {
	if p == nil {
		return nil
	}
	out := *p
	out.AllowedStrategies = slices.Clone(p.AllowedStrategies)
	out.Constraints = clonePreferences(p.Constraints)
	out.Defaults = clonePreferences(p.Defaults)
	return &out
}
func clonePreferences(p Preferences) Preferences {
	p.Strategy = ptr.Clone(p.Strategy)
	p.AllowFallbacks = ptr.Clone(p.AllowFallbacks)
	p.Order = slices.Clone(p.Order)
	p.Ignore = slices.Clone(p.Ignore)
	p.Only = slices.Clone(p.Only)
	p.Quantizations = slices.Clone(p.Quantizations)
	p.Regions = slices.Clone(p.Regions)
	p.PreferredMaxLatencyMS = ptr.Clone(p.PreferredMaxLatencyMS)
	p.PreferredMinThroughput = ptr.Clone(p.PreferredMinThroughput)
	p.DenyDataCollection = ptr.Clone(p.DenyDataCollection)
	p.MaxPrice = bytes.Clone(p.MaxPrice)
	p.MaxCost = ptr.Clone(p.MaxCost)
	p.RequireParameters = ptr.Clone(p.RequireParameters)
	p.RequireZeroDataRetention = ptr.Clone(p.RequireZeroDataRetention)
	p.MaxAttempts = ptr.Clone(p.MaxAttempts)
	p.Priority = ptr.Clone(p.Priority)
	return p
}
func (l Limits) clone() Limits {
	return Limits{
		RequestsPerMinute:     ptr.Clone(l.RequestsPerMinute),
		TokensPerMinute:       ptr.Clone(l.TokensPerMinute),
		InputTokensPerMinute:  ptr.Clone(l.InputTokensPerMinute),
		OutputTokensPerMinute: ptr.Clone(l.OutputTokensPerMinute),
		MaxConcurrency:        ptr.Clone(l.MaxConcurrency),
		Supply: Supply{
			DailyCostLimit:    ptr.Clone(l.DailyCostLimit),
			MonthlyCostLimit:  ptr.Clone(l.MonthlyCostLimit),
			PriorityShares:    ptr.Clone(l.PriorityShares),
			SaturationPercent: ptr.Clone(l.SaturationPercent),
		},
	}
}
func cloneLimits(l *Limits) *Limits {
	if l == nil {
		return nil
	}
	return new(l.clone())
}
func cloneSlot(s Slot) Slot {
	s.idUUID = parsedUUID{}
	s.CredentialID = ptr.Clone(s.CredentialID)
	s.CredentialVersion = ptr.Clone(s.CredentialVersion)
	s.AllowedModels = slices.Clone(s.AllowedModels)
	s.AllowedRoutes = slices.Clone(s.AllowedRoutes)
	s.AllowedAPIKeys = slices.Clone(s.AllowedAPIKeys)
	s.Limits = s.Limits.clone()
	return s
}
func cloneProvider(provider Provider) Provider {
	p := cloneProviderFields(provider)
	p.metadata = nil
	p.capabilitySet = nil
	p.modelOps = nil
	p.compiledProfile = nil
	return p
}

func cloneServingProvider(provider Provider) Provider {
	return cloneProviderFields(provider)
}

func cloneProviderFields(provider Provider) Provider {
	p := provider
	p.Options = p.Options.Clone()
	p.BatchStorage = ptr.Clone(p.BatchStorage)
	p.Plugin = ptr.Clone(p.Plugin)
	p.ActiveCredential = ptr.Clone(p.ActiveCredential)
	p.Capabilities = slices.Clone(p.Capabilities)
	p.ProjectID = ptr.Clone(p.ProjectID)
	p.Limits = cloneLimits(p.Limits)
	p.Commitment = cloneCommitment(p.Commitment)
	p.PendingCommitment = cloneCommitment(p.PendingCommitment)
	p.HealthProbe = ptr.Clone(p.HealthProbe)
	p.HealthPolicy = p.HealthPolicy.Clone()
	p.SharedTokenQuotas = slices.Clone(p.SharedTokenQuotas)
	p.Slots = slices.Clone(p.Slots)
	for i := range p.Slots {
		p.Slots[i] = cloneSlot(p.Slots[i])
	}
	return p
}

func cloneCommitment(c *Commitment) *Commitment {
	if c == nil {
		return nil
	}
	copied := *c
	copied.EffectiveAt = ptr.Clone(c.EffectiveAt)
	copied.EndsAt = ptr.Clone(c.EndsAt)
	return &copied
}
func cloneRoute(r Route) Route {
	r.routingUUID = parsedUUID{}
	r.Operations = slices.Clone(r.Operations)
	r.Targets = slices.Clone(r.Targets)
	for i := range r.Targets {
		r.Targets[i] = cloneTarget(r.Targets[i])
	}
	r.Policy = r.Policy.Clone()
	r.ProjectID = ptr.Clone(r.ProjectID)
	r.Behavior = cloneBehavior(r.Behavior)
	return r
}
func cloneBehavior(behavior Behavior) Behavior {
	b := behavior
	b.RunLimits = cloneRunLimits(behavior.RunLimits)
	b.Toolsets = slices.Clone(behavior.Toolsets)
	b.Cache = ptr.Clone(b.Cache)
	if b.Cache != nil {
		b.Cache.Operations = slices.Clone(b.Cache.Operations)
		b.Cache.CountHitsAgainst = slices.Clone(b.Cache.CountHitsAgainst)
	}
	b.PromptCache = ptr.Clone(b.PromptCache)
	if b.PromptCache != nil {
		b.PromptCache.Positions = slices.Clone(b.PromptCache.Positions)
	}
	b.MaxBodyBytes = ptr.Clone(b.MaxBodyBytes)
	b.Fallbacks = slices.Clone(b.Fallbacks)
	for i := range b.Fallbacks {
		b.Fallbacks[i].On = slices.Clone(b.Fallbacks[i].On)
	}
	b.Selectors = slices.Clone(b.Selectors)
	for i := range b.Selectors {
		b.Selectors[i] = cloneSelector(b.Selectors[i])
	}
	b.Retry = maps.Clone(b.Retry)
	b.Affinity = ptr.Clone(b.Affinity)
	b.Passthrough = ptr.Clone(b.Passthrough)
	if b.Passthrough != nil {
		b.Passthrough.Methods = slices.Clone(b.Passthrough.Methods)
		b.Passthrough.Paths = slices.Clone(b.Passthrough.Paths)
		b.Passthrough.Query = slices.Clone(b.Passthrough.Query)
		b.Passthrough.Headers = slices.Clone(b.Passthrough.Headers)
	}
	b.Budget = ptr.Clone(b.Budget)
	if b.Budget != nil {
		b.Budget.DailyCostLimit = ptr.Clone(b.Budget.DailyCostLimit)
		b.Budget.MonthlyCostLimit = ptr.Clone(b.Budget.MonthlyCostLimit)
	}
	return b
}
func cloneRunLimits(bounds *limits.WorkflowBounds) *limits.WorkflowBounds {
	if bounds == nil {
		return nil
	}
	return &limits.WorkflowBounds{
		MaxIterations:      ptr.Clone(bounds.MaxIterations),
		MaxToolCalls:       ptr.Clone(bounds.MaxToolCalls),
		MaxDurationSeconds: ptr.Clone(bounds.MaxDurationSeconds),
		MaxConcurrentRuns:  ptr.Clone(bounds.MaxConcurrentRuns),
		MaxRunCost:         ptr.Clone(bounds.MaxRunCost),
	}
}

func clonePredicate(p Predicate) Predicate {
	p.Operations = slices.Clone(p.Operations)
	p.MinInputTokens = ptr.Clone(p.MinInputTokens)
	p.MaxInputTokens = ptr.Clone(p.MaxInputTokens)
	p.MinOutputTokens = ptr.Clone(p.MinOutputTokens)
	p.MaxOutputTokens = ptr.Clone(p.MaxOutputTokens)
	p.Streaming = ptr.Clone(p.Streaming)
	p.Tools = ptr.Clone(p.Tools)
	p.Modalities = slices.Clone(p.Modalities)
	p.StructuredOutput = ptr.Clone(p.StructuredOutput)
	p.ReasoningEffort = slices.Clone(p.ReasoningEffort)
	if p.Attribution != nil {
		cloned := make(map[string][]string, len(p.Attribution))
		for key, values := range p.Attribution {
			cloned[key] = slices.Clone(values)
		}
		p.Attribution = cloned
	}
	p.Plugin = ptr.Clone(p.Plugin)
	p.Classifier = ptr.Clone(p.Classifier)
	if p.Classifier != nil {
		p.Classifier.Labels = slices.Clone(p.Classifier.Labels)
		p.Classifier.MinScore = ptr.Clone(p.Classifier.MinScore)
	}
	return p
}
func cloneCodeRoute(route code.Route) code.Route {
	return code.Route{
		ID: route.ID, ProjectID: route.ProjectID, Slug: route.Slug, PoolID: route.PoolID, PaidParticipation: route.PaidParticipation, PaidTargets: maps.Clone(route.PaidTargets), PaidFallbackTargets: maps.Clone(route.PaidFallbackTargets),
		ModelPools: maps.Collect(func(yield func(string, []string) bool) {
			for public, targets := range route.ModelPools {
				if !yield(public, slices.Clone(targets)) {
					return
				}
			}
		}),
		Models: slices.Clone(route.Models), Aliases: maps.Clone(route.Aliases), ModelRewriting: route.ModelRewriting,
		CodexCLIIdentity: route.CodexCLIIdentity, Translation: route.Translation, InitialRecoveryAttempts: route.InitialRecoveryAttempts,
		Tools: func() *code.ResearchTools {
			if route.Tools == nil {
				return nil
			}
			return &code.ResearchTools{AccountID: route.Tools.AccountID, Services: slices.Clone(route.Tools.Services)}
		}(),
		MaxBodyBytes: ptr.Clone(route.MaxBodyBytes), Enabled: route.Enabled, ETag: route.ETag,
		RevisionID: route.RevisionID, Revision: route.Revision, PublishedAt: ptr.Clone(route.PublishedAt),
	}
}
func cloneConfiguration(c Configuration) Configuration {
	out := c
	out.BatchStorage = ptr.Clone(c.BatchStorage)
	out.Options = ConfigurationOptions{
		Options:           c.Options.Options.Clone(),
		Limits:            cloneLimits(c.Options.Limits),
		Commitment:        cloneCommitment(c.Options.Commitment),
		HealthProbe:       ptr.Clone(c.Options.HealthProbe),
		HealthPolicy:      c.Options.HealthPolicy.Clone(),
		SharedTokenQuotas: slices.Clone(c.Options.SharedTokenQuotas),
	}
	return out
}

func (c Configuration) Clone() Configuration { return cloneConfiguration(c) }

func cloneTarget(target Target) Target {
	copy := target
	copy.routingUUID = parsedUUID{}
	copy.Tags = slices.Clone(target.Tags)
	copy.Shadow = ptr.Clone(target.Shadow)
	return copy
}

func cloneSelector(selector Selector) Selector {
	return Selector{ID: selector.ID, Route: selector.Route, Tags: slices.Clone(selector.Tags), When: clonePredicate(selector.When)}
}

func (e EffectivePolicy) clone() EffectivePolicy {
	constraints := slices.Clone(e.Constraints)
	for i, p := range constraints {
		constraints[i] = clonePreferences(p)
	}
	return EffectivePolicy{Strategy: e.Strategy, Preferences: clonePreferences(e.Preferences), Constraints: constraints, Allowed: slices.Clone(e.Allowed), Digest: e.Digest, MaxCost: ptr.Clone(e.MaxCost), maxCostRat: e.maxCostRat, ceilings: e.ceilings}
}
