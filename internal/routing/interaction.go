package routing

import (
	"fmt"
	"slices"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/vendors"

	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/connectors/contracts/media"
	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/operations/registry"
	"github.com/tyk-swe/olp/internal/domain/retained"
)

const defaultWildcardTemplateCacheLimit = 1024

type wildcardTemplateKey struct {
	slug          string
	target        string
	operation     string
	providerModel string
}

type wildcardTemplateCache[T any] struct {
	mu      sync.RWMutex
	limit   int
	entries map[wildcardTemplateKey]*T
	ring    []wildcardTemplateKey
	next    int
}

func newWildcardTemplateCache[T any](limit int) *wildcardTemplateCache[T] {
	return &wildcardTemplateCache[T]{limit: limit}
}

func (c *wildcardTemplateCache[T]) get(key wildcardTemplateKey) (*T, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.RLock()
	tmpl, ok := c.entries[key]
	c.mu.RUnlock()
	return tmpl, ok
}

func (c *wildcardTemplateCache[T]) put(key wildcardTemplateKey, tmpl *T) {
	if c == nil || tmpl == nil || c.limit <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; exists {
		return
	}
	if c.entries == nil {
		c.entries = make(map[wildcardTemplateKey]*T)
	}
	if len(c.entries) >= c.limit {
		evict := c.ring[c.next]
		delete(c.entries, evict)
		c.ring[c.next] = key
		c.next = (c.next + 1) % c.limit
	} else {
		c.ring = append(c.ring, key)
	}
	c.entries[key] = tmpl
}

func (c *wildcardTemplateCache[T]) len() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	n := len(c.entries)
	c.mu.RUnlock()
	return n
}

type compiledContracts struct {
	interactions       map[string]map[string]*interaction.Template
	operations         map[string]map[string]*unary.Template
	media              map[string]map[string]*media.Template
	durable            map[string]map[string]*DurableTemplate
	realtime           map[string]map[string]*RealtimeTemplate
	webrtc             map[string]map[string]*RealtimeTemplate
	duplex             map[string]map[string]*duplex.Template
	wildcardOperations *wildcardTemplateCache[unary.Template]
	wildcardMedia      *wildcardTemplateCache[media.Template]
	wildcardDurable    *wildcardTemplateCache[DurableTemplate]
	wildcardRealtime   *wildcardTemplateCache[RealtimeTemplate]
	wildcardWebRTC     *wildcardTemplateCache[RealtimeTemplate]
	wildcardDuplex     *wildcardTemplateCache[duplex.Template]
}

func (c *compiledContracts) initWildcardCaches() {
	c.wildcardOperations = newWildcardTemplateCache[unary.Template](defaultWildcardTemplateCacheLimit)
	c.wildcardMedia = newWildcardTemplateCache[media.Template](defaultWildcardTemplateCacheLimit)
	c.wildcardDurable = newWildcardTemplateCache[DurableTemplate](defaultWildcardTemplateCacheLimit)
	c.wildcardRealtime = newWildcardTemplateCache[RealtimeTemplate](defaultWildcardTemplateCacheLimit)
	c.wildcardWebRTC = newWildcardTemplateCache[RealtimeTemplate](defaultWildcardTemplateCacheLimit)
	c.wildcardDuplex = newWildcardTemplateCache[duplex.Template](defaultWildcardTemplateCacheLimit)
}

type routeContracts struct {
	interactions map[string]*interaction.Template
	operations   map[string]*unary.Template
	media        map[string]*media.Template
	durable      map[string]*DurableTemplate
	realtime     map[string]*RealtimeTemplate
	webrtc       map[string]*RealtimeTemplate
	duplex       map[string]*duplex.Template
}

func (s *Snapshot) compileRouteContracts(route Route, retained bool) (routeContracts, error) {
	var rc routeContracts
	var err error
	if rc.interactions, err = s.compileRouteExecution(route, retained); err != nil {
		return routeContracts{}, fmt.Errorf("route %q interaction: %w", route.Slug, err)
	}
	if rc.operations, err = s.compileOperations(route); err != nil {
		return routeContracts{}, err
	}
	if rc.media, err = s.compileMedia(route); err != nil {
		return routeContracts{}, fmt.Errorf("route %q media: %w", route.Slug, err)
	}
	if rc.durable, err = s.compileDurable(route); err != nil {
		return routeContracts{}, fmt.Errorf("route %q durable: %w", route.Slug, err)
	}
	if rc.realtime, err = s.compileRealtime(route); err != nil {
		return routeContracts{}, fmt.Errorf("route %q realtime: %w", route.Slug, err)
	}
	if rc.webrtc, err = s.compileWebRTC(route); err != nil {
		return routeContracts{}, fmt.Errorf("route %q webrtc: %w", route.Slug, err)
	}
	if rc.duplex, err = s.compileDuplex(route); err != nil {
		return routeContracts{}, fmt.Errorf("route %q duplex: %w", route.Slug, err)
	}
	return rc, nil
}

func compileTargetTemplates[T any](s *Snapshot, route Route, op string, build func(Target, Provider) (T, bool, error)) (map[string]T, error) {
	if !route.Fidelity.Strict() || !slices.Contains(route.Operations, op) {
		return nil, nil
	}
	templates := make(map[string]T, len(route.Targets))
	for _, target := range route.Targets {
		if IsWildcardTargetPattern(target.ProviderModel) {
			continue
		}
		provider, ok := s.Providers[target.ProviderID]
		if !ok {
			return nil, fmt.Errorf("route target references an unavailable provider")
		}
		tmpl, keep, err := build(target, provider)
		if err != nil {
			return nil, err
		}
		if keep {
			templates[target.ID] = tmpl
		}
	}
	return templates, nil
}

func (s *Snapshot) compileContracts(retained bool) (compiledContracts, error) {
	compiled := compiledContracts{
		interactions: make(map[string]map[string]*interaction.Template, len(s.Routes)),
		operations:   make(map[string]map[string]*unary.Template, len(s.Routes)),
		media:        make(map[string]map[string]*media.Template, len(s.Routes)),
		durable:      make(map[string]map[string]*DurableTemplate, len(s.Routes)),
		realtime:     make(map[string]map[string]*RealtimeTemplate, len(s.Routes)),
		webrtc:       make(map[string]map[string]*RealtimeTemplate, len(s.Routes)),
		duplex:       make(map[string]map[string]*duplex.Template, len(s.Routes)),
	}
	compiled.initWildcardCaches()
	for slug, r := range s.Routes {
		rc, err := s.compileRouteContracts(r, retained)
		if err != nil {
			return compiledContracts{}, err
		}
		compiled.interactions[slug] = rc.interactions
		compiled.operations[slug] = rc.operations
		compiled.media[slug] = rc.media
		compiled.durable[slug] = rc.durable
		compiled.realtime[slug] = rc.realtime
		compiled.webrtc[slug] = rc.webrtc
		compiled.duplex[slug] = rc.duplex
	}
	return compiled, nil
}

// ValidateRouteContracts validates the complete configured links of a route.
// Request values are bound later; no provider request or discovery runs here.
func (s *Snapshot) ValidateRouteContracts(route Route) error {
	if err := route.ValidatePassthrough(); err != nil {
		return err
	}
	if s.Guardrails != nil {
		view := *s
		view.Routes = map[string]Route{route.Slug: route}
		if err := view.compileGuardrails(); err != nil {
			return err
		}
		if route.IsPassthrough() && view.GuardrailEngine(route.Slug, "") != nil {
			return &Refusal{Code: "passthrough_conflict", Message: "A pass-through route cannot carry guardrails."}
		}
	}
	if route.IsPassthrough() {
		return nil
	}
	_, err := s.compileRouteContracts(route, false)
	return err
}

func (s *Snapshot) compileRouteExecution(route Route, retained bool) (map[string]*interaction.Template, error) {
	if !retained && route.Cache != nil && route.Cache.Mode == "semantic" {
		embedding, ok := s.Routes[route.Cache.EmbeddingRoute]
		if !ok || !slices.Contains(embedding.Operations, "embeddings") {
			return nil, fmt.Errorf("semantic cache requires a published embeddings route")
		}
	}
	if err := route.ValidateCaching(); err != nil {
		return nil, err
	}
	if err := validateFidelity(route.Fidelity); err != nil {
		return nil, err
	}
	return compileTargetTemplates(s, route, "generation", func(target Target, provider Provider) (*interaction.Template, bool, error) {
		// Interactions has its own step and resource contract. Its public runner
		// compiles that contract at admission and never uses GenerateContent.
		if provider.ProfileID == "gemini-interactions" {
			return nil, false, nil
		}
		template, err := interaction.Compile(interaction.Config{Provider: provider.Connector(), ProviderID: provider.ID, RevisionID: provider.RevisionID, Model: target.ProviderModel})
		return template, err == nil, err
	})
}

// Shadowed reports whether any of the route's targets mirrors traffic.
func (r *Route) Shadowed() bool {
	for _, target := range r.Targets {
		if target.Shadow != nil {
			return true
		}
	}
	return false
}

func (s *Snapshot) compileOperations(route Route) (map[string]*unary.Template, error) {
	templates := map[string]*unary.Template{}
	for _, op := range route.Operations {
		if op == PassthroughOperation {
			continue
		}
		if op == "agent_resource" {
			if !route.Fidelity.Strict() {
				return nil, fmt.Errorf("agent resources require a strict route")
			}
			for _, target := range route.Targets {
				provider, ok := s.Providers[target.ProviderID]
				if !ok || !provider.Connector().Supports(op, "gemini", "unary") {
					return nil, fmt.Errorf("route target cannot serve the agent resource contract")
				}
			}
			continue
		}
		if retained.Operation(op) {
			// Retained families serve through their own pinned
			// handlers, not an operationplan dialect. Compilation
			// only proves every target can serve the contract.
			for _, target := range route.Targets {
				provider, ok := s.Providers[target.ProviderID]
				if !ok {
					return nil, fmt.Errorf("route target references an unavailable provider")
				}
				served := op == "retrieval" && provider.Connector().Supports(op, "openai", "unary")
				for _, family := range retained.Families() {
					if family.Operation == op && provider.Connector().Supports(op, family.Surface, "unary") {
						served = true
					}
				}
				if !served {
					return nil, fmt.Errorf("route target cannot serve the %s contract", op)
				}
			}
			continue
		}
		if !route.Fidelity.Strict() && !registry.PolicyFor(op).TransformedUnary {
			continue
		}
		if op == "generation" || op == "batch" || op == "realtime" || vendors.IsMediaOperation(op) {
			continue
		}
		for _, target := range route.Targets {
			if IsWildcardTargetPattern(target.ProviderModel) {
				continue
			}
			provider, ok := s.Providers[target.ProviderID]
			if !ok {
				return nil, fmt.Errorf("route target references an unavailable provider")
			}
			template, err := unary.Compile(unary.Config{Provider: provider.Connector(), ProviderID: provider.ID, RevisionID: provider.RevisionID, Model: target.ProviderModel, Operation: op, AllowProviderFetchedDocuments: route.ProviderFetchedDocuments})
			if err != nil {
				return nil, err
			}
			templates[op+"/"+target.ID] = template
		}
	}
	return templates, nil
}

func (s *Snapshot) compileRealtime(route Route) (map[string]*RealtimeTemplate, error) {
	return compileTargetTemplates(s, route, "realtime", func(target Target, provider Provider) (*RealtimeTemplate, bool, error) {
		// Gemini Live has its own setup-first contract on a distinct ingress.
		if provider.ProfileID == "gemini-live" || duplex.IsProfile(provider.ProfileID) {
			return nil, false, nil
		}
		if !provider.Supports(target.ProviderModel, "realtime", "openai", "realtime") {
			if provider.Supports(target.ProviderModel, "realtime", "openai", "webrtc") {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("target %s has no certified OpenAI realtime capability", target.ID)
		}
		template, err := compileRealtimeContract(realtimeContractConfig{Provider: provider.Connector(), Model: target.ProviderModel})
		return template, err == nil, err
	})
}

func (s *Snapshot) compileWebRTC(route Route) (map[string]*RealtimeTemplate, error) {
	return compileTargetTemplates(s, route, "realtime", func(target Target, provider Provider) (*RealtimeTemplate, bool, error) {
		if provider.ProfileID == "gemini-live" || !provider.Supports(target.ProviderModel, "realtime", "openai", "webrtc") {
			return nil, false, nil
		}
		template, err := compileWebRTCContract(realtimeContractConfig{Provider: provider.Connector(), Model: target.ProviderModel})
		return template, err == nil, err
	})
}

func (s *Snapshot) compileDuplex(route Route) (map[string]*duplex.Template, error) {
	return compileTargetTemplates(s, route, "realtime", func(target Target, provider Provider) (*duplex.Template, bool, error) {
		if !duplex.IsProfile(provider.ProfileID) {
			return nil, false, nil
		}
		if !provider.Supports(target.ProviderModel, "realtime", "native", "realtime") {
			return nil, false, fmt.Errorf("target %s has no certified native duplex capability", target.ID)
		}
		template, err := duplex.Compile(duplex.Config{Provider: provider.Connector(), Model: target.ProviderModel})
		return template, err == nil, err
	})
}

func (s *Snapshot) compileMedia(route Route) (map[string]*media.Template, error) {
	if !route.Fidelity.Strict() {
		return nil, nil
	}
	templates := map[string]*media.Template{}
	for _, op := range route.Operations {
		if !vendors.IsMediaOperation(op) {
			continue
		}
		for _, target := range route.Targets {
			if IsWildcardTargetPattern(target.ProviderModel) {
				continue
			}
			provider, ok := s.Providers[target.ProviderID]
			if !ok {
				return nil, fmt.Errorf("route target references an unavailable provider")
			}
			template, err := media.Compile(media.Config{Provider: provider.Connector(), ProviderID: provider.ID, RevisionID: provider.RevisionID, Model: target.ProviderModel, Operation: op})
			if err != nil {
				return nil, err
			}
			templates[op+"/"+target.ID] = template
		}
	}
	return templates, nil
}

func (s *Snapshot) compileDurable(route Route) (map[string]*DurableTemplate, error) {
	return compileTargetTemplates(s, route, "batch", compileDurableTarget)
}

func compileDurableTarget(target Target, provider Provider) (*DurableTemplate, bool, error) {
	// The durable contract binds OpenAI batch requests only, and strict
	// files/batches serve only OpenAI and Azure targets. Any other
	// target (Anthropic, Gemini, native cloud, compatible vendors) has
	// no template: its own handler refuses strict batch at request
	// time, so activation must not fail here.
	if provider.Kind != "openai" && provider.Kind != "azure_openai" {
		return nil, false, nil
	}
	if !provider.Supports(target.ProviderModel, "batch", "openai", "unary") {
		return nil, false, nil
	}
	template, err := compileDurableContract(durableContractConfig{Provider: provider.Connector(), ProviderID: provider.ID, RevisionID: provider.RevisionID, Model: target.ProviderModel})
	return template, err == nil, err
}
