package routing

import (
	"encoding/json"
	"math/big"
	"slices"
	"sync"

	"github.com/google/uuid"
)

type parsedUUID struct {
	value uuid.UUID
	valid bool
}

func parseUUID(raw string) parsedUUID {
	id, err := uuid.Parse(raw)
	if err != nil {
		return parsedUUID{}
	}
	return parsedUUID{value: id, valid: true}
}

func (u parsedUUID) resolve(raw string) (uuid.UUID, error) {
	if u.valid {
		return u.value, nil
	}
	return uuid.Parse(raw)
}

type capabilityKey struct {
	model     string
	operation string
	surface   string
	mode      string
}

func (p *Provider) Supports(model, operation, surface, mode string) bool {
	if p.capabilitySet != nil {
		_, ok := p.capabilitySet[capabilityKey{model: model, operation: operation, surface: surface, mode: mode}]
		return ok
	}
	for _, c := range p.Capabilities {
		if c.Model == model && c.Operation == operation && c.Surface == surface && c.Mode == mode {
			return true
		}
	}
	return false
}

// HasModel reports whether model appears in the provider's published model
// capabilities (i.e. is cataloged in provider_models).
func (p *Provider) HasModel(model string) bool {
	if p.modelOps != nil {
		_, ok := p.modelOps[model]
		return ok
	}
	for _, c := range p.Capabilities {
		if c.Model == model {
			return true
		}
	}
	return false
}

// ModelsForOperations returns the sorted distinct upstream model names that
// advertise at least one of ops.
func (p *Provider) ModelsForOperations(ops []string) []string {
	if len(ops) == 0 {
		return nil
	}
	var models []string
	if p.modelOps != nil {
		for model, supported := range p.modelOps {
			for _, op := range ops {
				if _, ok := supported[op]; ok {
					models = append(models, model)
					break
				}
			}
		}
		slices.Sort(models)
		return models
	}
	seen := map[string]struct{}{}
	for _, c := range p.Capabilities {
		if slices.Contains(ops, c.Operation) {
			if _, ok := seen[c.Model]; !ok {
				seen[c.Model] = struct{}{}
				models = append(models, c.Model)
			}
		}
	}
	slices.Sort(models)
	return models
}

type parsedRat struct {
	value *big.Rat
	set   bool
	valid bool
}

type parsedPriceCeiling struct {
	active  bool
	invalid bool
	input   parsedRat
	output  parsedRat
	unit    parsedRat
}

func parsePriceCeiling(raw json.RawMessage) parsedPriceCeiling {
	if len(raw) == 0 || string(raw) == "null" {
		return parsedPriceCeiling{}
	}
	var ceiling PriceCeiling
	if json.Unmarshal(raw, &ceiling) != nil {
		return parsedPriceCeiling{active: true, invalid: true}
	}
	return parsedPriceCeiling{
		active: true,
		input:  parseRat(ceiling.Input),
		output: parseRat(ceiling.Output),
		unit:   parseRat(ceiling.Unit),
	}
}

func parseRat(s *string) parsedRat {
	if s == nil {
		return parsedRat{}
	}
	r, ok := new(big.Rat).SetString(*s)
	return parsedRat{value: r, set: true, valid: ok}
}

func lessOrEqualRat(value *string, ceiling parsedRat) bool {
	if !ceiling.set {
		return true
	}
	if !ceiling.valid || value == nil {
		return false
	}
	a, ok := new(big.Rat).SetString(*value)
	return ok && a.Cmp(ceiling.value) <= 0
}

func (e *EffectivePolicy) compileCeilings() {
	if e.MaxCost != nil {
		e.maxCostRat = parseRat(e.MaxCost)
	}
	hasAny := false
	for _, c := range e.Constraints {
		if len(c.MaxPrice) > 0 && string(c.MaxPrice) != "null" {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return
	}
	e.ceilings = make([]parsedPriceCeiling, len(e.Constraints))
	for i, c := range e.Constraints {
		e.ceilings[i] = parsePriceCeiling(c.MaxPrice)
	}
}

type policyCacheKey struct {
	slug  string
	keyID string
}

type cachedPolicyResult struct {
	policy EffectivePolicy
	err    error
}

type policyCache struct {
	routes map[string]cachedPolicyResult
	keyed  sync.Map
}

func compileProvidersFast(providers map[string]Provider) map[string]Provider {
	if providers == nil {
		return nil
	}
	for id, provider := range providers {
		caps := make(map[capabilityKey]bool, len(provider.Capabilities))
		modelOps := make(map[string]map[string]struct{})
		for _, c := range provider.Capabilities {
			key := capabilityKey{model: c.Model, operation: c.Operation, surface: c.Surface, mode: c.Mode}
			caps[key] = caps[key] || c.ToolCalls
			ops := modelOps[c.Model]
			if ops == nil {
				ops = make(map[string]struct{})
				modelOps[c.Model] = ops
			}
			ops[c.Operation] = struct{}{}
		}
		provider.capabilitySet = caps
		provider.modelOps = modelOps
		if len(provider.Slots) > 0 {
			slots := make([]Slot, len(provider.Slots))
			copy(slots, provider.Slots)
			for i := range slots {
				slots[i].idUUID = parseUUID(slots[i].ID)
			}
			provider.Slots = slots
		}
		providers[id] = provider
	}
	return providers
}

func (s *Snapshot) compileRoutingCache() {
	s.Providers = compileProvidersFast(s.Providers)
	s.CodePaidConnections = compileProvidersFast(s.CodePaidConnections)
	routes := make(map[string]Route, len(s.Routes))
	for slug, r := range s.Routes {
		r.routingUUID = parseUUID(r.RoutingID)
		if len(r.Targets) > 0 {
			targets := make([]Target, len(r.Targets))
			copy(targets, r.Targets)
			for i := range targets {
				targets[i].routingUUID = parseUUID(targets[i].RoutingID)
			}
			r.Targets = targets
		}
		routes[slug] = r
	}
	s.Routes = routes
	s.policies = s.policyIndex()
}

func (s *Snapshot) attachCompiled(src *Snapshot) {
	s.contracts = src.contracts
	s.artifacts = src.artifacts
	if src.policies != nil {
		s.policies = s.policyIndex()
	}
	for id, provider := range s.Providers {
		orig := src.Providers[id]
		provider.metadata = orig.metadata
		provider.capabilitySet = orig.capabilitySet
		provider.modelOps = orig.modelOps
		provider.compiledProfile = orig.compiledProfile
		for i := range provider.Slots {
			if i < len(orig.Slots) && provider.Slots[i].ID == orig.Slots[i].ID {
				provider.Slots[i].idUUID = orig.Slots[i].idUUID
			}
		}
		s.Providers[id] = provider
	}
	for id, provider := range s.CodePaidConnections {
		orig := src.CodePaidConnections[id]
		provider.metadata = orig.metadata
		provider.capabilitySet = orig.capabilitySet
		provider.modelOps = orig.modelOps
		provider.compiledProfile = orig.compiledProfile
		for i := range provider.Slots {
			if i < len(orig.Slots) && provider.Slots[i].ID == orig.Slots[i].ID {
				provider.Slots[i].idUUID = orig.Slots[i].idUUID
			}
		}
		s.CodePaidConnections[id] = provider
	}
	for slug, route := range s.Routes {
		orig := src.Routes[slug]
		route.routingUUID = orig.routingUUID
		for i := range route.Targets {
			if i < len(orig.Targets) && route.Targets[i].ID == orig.Targets[i].ID {
				route.Targets[i].routingUUID = orig.Targets[i].routingUUID
			}
		}
		s.Routes[slug] = route
	}
}

func (s *Snapshot) resolvePolicy(route Route, keyID string, requested *Preferences) (EffectivePolicy, error) {
	if requested == nil && s.policies != nil {
		keyPolicy := s.KeyPolicies[keyID]
		if keyPolicy == nil {
			if cached, ok := s.policies.routes[route.Slug]; ok {
				return cached.policy, cached.err
			}
		} else {
			k := policyCacheKey{slug: route.Slug, keyID: keyID}
			if raw, ok := s.policies.keyed.Load(k); ok {
				if cached, valid := raw.(cachedPolicyResult); valid {
					return cached.policy, cached.err
				}
			}
			policy, err := resolvePolicy(s.InstallationPolicy, route.Policy, keyPolicy, nil)
			s.policies.keyed.Store(k, cachedPolicyResult{policy: policy, err: err})
			return policy, err
		}
	}
	return resolvePolicy(s.InstallationPolicy, route.Policy, s.KeyPolicies[keyID], requested)
}

func (s *Snapshot) policyIndex() *policyCache {
	cache := &policyCache{routes: make(map[string]cachedPolicyResult, len(s.Routes))}
	for slug, route := range s.Routes {
		policy, err := resolvePolicy(s.InstallationPolicy, route.Policy, nil, nil)
		cache.routes[slug] = cachedPolicyResult{policy: policy, err: err}
	}
	return cache
}
