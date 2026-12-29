package routing

import (
	"iter"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/contracts/duplex"
	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/connectors/contracts/media"
	"github.com/tyk-swe/olp/internal/connectors/contracts/unary"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type View struct{ snapshot *Snapshot }

func (s *Snapshot) ReadOnly() *View {
	if s == nil {
		return nil
	}
	owned := s.Clone()
	owned.attachCompiled(s)
	return &View{snapshot: owned}
}

func (v *View) Clone() *Snapshot       { return v.snapshot.Clone() }
func (v *View) Generation() Generation { return v.snapshot.Generation }
func (v *View) ProviderCount() int     { return len(v.snapshot.Providers) }
func (v *View) RouteCount() int        { return len(v.snapshot.Routes) }
func (v *View) RouteSlugs() []string {
	if v == nil || v.snapshot == nil {
		return nil
	}
	if v.snapshot.artifacts.routeSlugs != nil {
		return slices.Clone(v.snapshot.artifacts.routeSlugs)
	}
	return slices.Sorted(maps.Keys(v.snapshot.Routes))
}

// ProjectRouteSlugs iterates exact published slugs in one project or the
// installation scope. A non-nil allowlist restricts iteration to its entries
// in the supplied order. Never expand allowlisted slugs via wildcard matching.
func (v *View) ProjectRouteSlugs(project *string, allowlist []string) iter.Seq[string] {
	scope := scopeForProject(project)
	return func(yield func(string) bool) {
		if v == nil || v.snapshot == nil {
			return
		}
		if allowlist == nil && v.snapshot.artifacts.routesByScope != nil {
			for _, slug := range v.snapshot.artifacts.routesByScope[scope] {
				if !yield(slug) {
					return
				}
			}
			return
		}
		slugs := allowlist
		if slugs == nil {
			// Derived and uncompiled views have no catalog index.
			slugs = slices.Sorted(maps.Keys(v.snapshot.Routes))
		}
		for _, slug := range slugs {
			route, ok := v.snapshot.Routes[slug]
			if ok && scopeForProject(route.ProjectID) == scope && !yield(slug) {
				return
			}
		}
	}
}

func (v *View) RouteCapabilities(slug string) (RouteCapabilities, bool) {
	if v == nil || v.snapshot == nil {
		return RouteCapabilities{}, false
	}
	if v.snapshot.artifacts.routeCapabilities != nil {
		caps, ok := v.snapshot.artifacts.routeCapabilities[slug]
		if !ok {
			return RouteCapabilities{}, false
		}
		return caps.clone(), true
	}
	route, ok := v.snapshot.Routes[slug]
	if !ok {
		return RouteCapabilities{}, false
	}
	return EffectiveCapabilities(v.snapshot, route), true
}
func (v *View) HasBodyLimits() bool { return v != nil && v.snapshot.HasBodyLimits() }

type RouteView struct{ route Route }

func (r RouteView) Clone() Route       { return cloneRoute(r.route) }
func (r RouteView) Slug() string       { return r.route.Slug }
func (r RouteView) ProjectID() *string { return ptr.Clone(r.route.ProjectID) }
func (r RouteView) Strict() bool       { return r.route.Fidelity.Strict() }
func (r RouteView) ExceedsBodyLimit(size int64) bool {
	return r.route.MaxBodyBytes != nil && size > *r.route.MaxBodyBytes
}
func (r RouteView) CallerCostExempt() bool { return r.route.CallerCostExempt }

type ProviderView struct{ provider Provider }

func (p ProviderView) Clone() Provider               { return cloneServingProvider(p.provider) }
func (p ProviderView) ID() string                    { return p.provider.ID }
func (p ProviderView) Enabled() bool                 { return p.provider.Enabled }
func (p ProviderView) Kind() connectors.Kind         { return p.provider.Kind }
func (p ProviderView) CredentialSource() string      { return p.provider.CredentialSource }
func (p ProviderView) VendorID() string              { return p.provider.VendorID }
func (p ProviderView) RevisionID() string            { return p.provider.RevisionID }
func (p ProviderView) ProjectID() *string            { return ptr.Clone(p.provider.ProjectID) }
func (p ProviderView) CommittedAt(at time.Time) bool { return p.provider.CommitmentAt(at) != nil }
func (p ProviderView) Supports(model, operation, surface, mode string) bool {
	return p.provider.Supports(model, operation, surface, mode)
}
func (p ProviderView) SupportsToolCalls(model, surface, mode string) bool {
	return p.provider.SupportsToolCalls(model, surface, mode)
}
func (p ProviderView) Metadata(model string) (ModelMetadata, bool) {
	return p.provider.Metadata(model)
}
func (p ProviderView) Connector() connectors.Config {
	return p.provider.Connector().Clone().WithCompiledProfile(p.provider.compiledProfile)
}
func (p ProviderView) ModelsForOperations(ops []string) []string {
	return p.provider.ModelsForOperations(ops)
}

// LookupRoute performs an exact snapshot lookup first (matching stored route
// metadata such as wildcard RouteSlugs), then falls back to ResolveRoute.
func (v *View) LookupRoute(slug string) (RouteView, bool) {
	route, ok := v.lookupRoute(slug)
	return RouteView{route}, ok
}

// FindRoute returns a cloned Route for exact non-request metadata lookups (such
// as resource ownership re-checks by stored RouteSlug) and falls back to
// prefix matching without binding wildcard target patterns. Request entry points
// must use ResolveBoundRoute or ResolveRoute instead.
func (v *View) FindRoute(slug string) (Route, bool) {
	route, ok := v.LookupRoute(slug)
	return route.Clone(), ok
}
func (v *View) ResolveRoute(slug string) (Route, string, bool) {
	route, suffix, ok := v.resolveRoute(slug)
	if !ok {
		return Route{}, "", false
	}
	return cloneRoute(route), suffix, true
}

// ResolveBoundRoute resolves a request route slug like ResolveRoute, rejects
// wildcard routes without a concrete model suffix, and binds any wildcard
// target patterns on the returned cloned Route.
func (v *View) ResolveBoundRoute(slug string) (Route, string, bool) {
	return v.snapshot.ResolveBoundRoute(slug)
}
func (v *View) Route(slug string) Route { route, _ := v.FindRoute(slug); return route }

func (v *View) LookupProvider(id string) (ProviderView, bool) {
	provider, ok := v.lookupProvider(id)
	return ProviderView{provider}, ok
}
func (v *View) FindProvider(id string) (Provider, bool) {
	provider, ok := v.LookupProvider(id)
	return provider.Clone(), ok
}
func (v *View) Provider(id string) Provider { provider, _ := v.FindProvider(id); return provider }

func (v *View) RequiresParameters(keyID string) bool {
	if v == nil {
		return false
	}
	requires := func(p *Policy) bool {
		return p != nil && (required(p.Constraints.RequireParameters) || required(p.Defaults.RequireParameters))
	}
	return requires(v.snapshot.InstallationPolicy) || requires(v.snapshot.KeyPolicies[keyID])
}
func (v *View) Routes() iter.Seq2[string, Route] {
	return func(yield func(string, Route) bool) {
		for slug := range v.snapshot.Routes {
			if !yield(slug, v.Route(slug)) {
				return
			}
		}
	}
}
func (v *View) Providers() iter.Seq2[string, Provider] {
	return func(yield func(string, Provider) bool) {
		for id := range v.snapshot.Providers {
			if !yield(id, v.Provider(id)) {
				return
			}
		}
	}
}
func (v *View) InstallationPolicy() *Policy { return v.snapshot.InstallationPolicy.Clone() }
func (v *View) InstallationHealthPolicy() HealthPolicy {
	if v == nil || v.snapshot == nil || v.snapshot.InstallationHealthPolicy == nil {
		return DefaultHealthPolicy()
	}
	return v.snapshot.InstallationHealthPolicy.Normalized()
}
func (v *View) EffectiveHealthPolicy(providerID string) HealthPolicy {
	base := v.InstallationHealthPolicy()
	if v == nil || v.snapshot == nil {
		return base
	}
	provider, ok := v.snapshot.Providers[providerID]
	if !ok {
		return base
	}
	return base.WithOverride(provider.HealthPolicy)
}
func (v *View) KeyPolicy(id string) *Policy { return v.snapshot.KeyPolicies[id].Clone() }
func (v *View) AgentPublications() []agent.Revision {
	return slices.Collect(func(yield func(agent.Revision) bool) {
		for _, revision := range v.snapshot.AgentPublications {
			if !yield(agent.CloneRevision(revision)) {
				return
			}
		}
	})
}
func (v *View) FindCodeRoute(slug string) (code.Route, bool) {
	route, ok := v.snapshot.CodeRoutes[slug]
	return cloneCodeRoute(route), ok
}
func (v *View) CodeRoutes() iter.Seq2[string, code.Route] {
	return func(yield func(string, code.Route) bool) {
		for slug, route := range v.snapshot.CodeRoutes {
			if !yield(slug, cloneCodeRoute(route)) {
				return
			}
		}
	}
}
func (v *View) FindCodePaidConnection(id string) (Provider, bool) {
	provider, ok := v.snapshot.CodePaidConnections[id]
	return cloneServingProvider(provider), ok
}
func (v *View) CodeConnection(route code.Route, providerID string) (Configuration, bool) {
	configuration, ok := v.snapshot.CodeConnection(route, providerID)
	return configuration.Clone(), ok
}
func (v *View) CommitmentAt(providerID string, at time.Time) *Commitment {
	commitment := v.snapshot.commitmentAt(providerID, at)
	if commitment == nil {
		return nil
	}
	return &Commitment{ID: commitment.ID, Amount: commitment.Amount, Period: commitment.Period, EffectiveAt: ptr.Clone(commitment.EffectiveAt), EndsAt: ptr.Clone(commitment.EndsAt)}
}
func (v *View) GuardrailEngine(slug, key string) *guardrails.Engine {
	return v.snapshot.GuardrailEngine(slug, key)
}
func (v *View) ToolGuardrailEngine(toolsetID, key string) *guardrails.Engine {
	return v.snapshot.ToolGuardrailEngine(toolsetID, key)
}
func (v *View) MCPToolset(revisionID string) (MCPToolsetResolution, bool) {
	return v.snapshot.MCPToolset(revisionID)
}
func (v *View) MCPToolsetSummary(revisionID string) (MCPToolsetSummary, bool) {
	if v == nil {
		return MCPToolsetSummary{}, false
	}
	return v.snapshot.MCPToolsetSummary(revisionID)
}
func (v *View) MCPToolsetLookup(revisionID, alias string) (MCPToolsetTool, MCPToolsetLookupStatus, bool) {
	if v == nil {
		return MCPToolsetTool{}, MCPToolsetLookupNotFound, false
	}
	return v.snapshot.MCPToolsetLookup(revisionID, alias)
}
func (v *View) HasCodeAdapters(route code.Route) bool { return v.snapshot.HasCodeAdapters(route) }
func (v *View) CodeProviders(route code.Route, path string, transport adapter.Transport) []string {
	return v.snapshot.CodeProviders(route, path, transport)
}
func (v *View) HasCodeProviders(route code.Route, path string, transport adapter.Transport) bool {
	return v.snapshot.HasCodeProviders(route, path, transport)
}
func (v *View) CodeModelProviders(route code.Route, path, model string, transport adapter.Transport) []string {
	return v.snapshot.CodeModelProviders(route, path, model, transport)
}

func (v *View) PinnedCurrent(route Route, provider Provider, target Target, slot Slot, keyID, surface, mode string) (*View, Slot, bool) {
	pinned, selected, ok := v.snapshot.pinnedCurrent(route, provider, target, slot, keyID, surface, mode)
	if !ok {
		return nil, Slot{}, false
	}
	return &View{snapshot: pinned}, cloneSlot(selected), true
}
func (v *View) Historical(provider Provider, route Route) (*View, error) {
	snapshot := &Snapshot{
		Generation:               v.snapshot.Generation,
		Providers:                map[string]Provider{provider.ID: cloneProvider(provider)},
		Routes:                   map[string]Route{route.Slug: cloneRoute(route)},
		InstallationPolicy:       v.snapshot.InstallationPolicy,
		InstallationHealthPolicy: ptr.Clone(v.snapshot.InstallationHealthPolicy),
		KeyPolicies:              v.snapshot.KeyPolicies,
		Guardrails:               v.snapshot.Guardrails,
	}
	if err := snapshot.compile(true); err != nil {
		return nil, err
	}
	return &View{snapshot: snapshot}, nil
}

func (v *View) commitmentAt(providerID string, at time.Time) *Commitment {
	return v.snapshot.commitmentAt(providerID, at)
}

type selectionSource interface {
	commitmentAt(string, time.Time) *Commitment
	lookupRoute(string) (Route, bool)
	resolveRoute(string) (Route, string, bool)
	lookupProvider(string) (Provider, bool)
	resolvePolicy(Route, string, *Preferences) (EffectivePolicy, error)
}

// ResolveRoute resolves an exact route slug first, then falls back to the
// longest matching wildcard prefix route and returns the captured model suffix.
// Literal wildcard slugs (such as "gemini/*") are rejected.
func (s *Snapshot) ResolveRoute(slug string) (Route, string, bool) {
	route, suffix, ok := s.resolveRoute(slug)
	if !ok {
		return Route{}, "", false
	}
	return cloneRoute(route), suffix, true
}

// ResolveBoundRoute resolves a request route slug like ResolveRoute, rejects
// wildcard routes without a concrete model suffix, and binds any wildcard
// target patterns on the returned cloned Route.
func (s *Snapshot) ResolveBoundRoute(slug string) (Route, string, bool) {
	route, suffix, ok := s.resolveRoute(slug)
	if !ok || (ids.IsWildcardRouteSlug(route.Slug) && suffix == "") {
		return Route{}, "", false
	}
	if suffix != "" {
		return BindRouteTargets(route, suffix), suffix, true
	}
	return cloneRoute(route), "", true
}

func (s *Snapshot) resolveRoute(slug string) (Route, string, bool) {
	if ids.IsWildcardRouteSlug(slug) {
		return Route{}, "", false
	}
	if route, ok := s.Routes[slug]; ok {
		return route, "", true
	}
	if s.artifacts.wildcardByPrefix != nil {
		if len(s.artifacts.wildcardByPrefix) == 0 {
			return Route{}, "", false
		}
		for end := len(slug); end > 0; {
			slash := strings.LastIndexByte(slug[:end], '/')
			if slash < 0 {
				break
			}
			if routeSlug, ok := s.artifacts.wildcardByPrefix[slug[:slash+1]]; ok {
				suffix := slug[slash+1:]
				if !ids.ValidWildcardModelSuffix(suffix) {
					return Route{}, "", false
				}
				return s.Routes[routeSlug], suffix, true
			}
			end = slash
		}
		return Route{}, "", false
	}
	var best wildcardRoute
	matched := false
	for routeSlug := range s.Routes {
		prefix, ok := ids.WildcardRoutePrefix(routeSlug)
		if !ok || !strings.HasPrefix(slug, prefix) {
			continue
		}
		if !matched || len(prefix) > len(best.prefix) || (len(prefix) == len(best.prefix) && routeSlug < best.slug) {
			best = wildcardRoute{prefix: prefix, slug: routeSlug}
			matched = true
		}
	}
	if !matched {
		return Route{}, "", false
	}
	suffix := strings.TrimPrefix(slug, best.prefix)
	if !ids.ValidWildcardModelSuffix(suffix) {
		return Route{}, "", false
	}
	return s.Routes[best.slug], suffix, true
}

func (s *Snapshot) lookupRoute(slug string) (Route, bool) {
	if route, ok := s.Routes[slug]; ok {
		return route, true
	}
	route, _, ok := s.resolveRoute(slug)
	return route, ok
}
func (s *Snapshot) lookupProvider(id string) (Provider, bool) {
	provider, ok := s.Providers[id]
	return provider, ok
}
func (v *View) lookupRoute(slug string) (Route, bool)          { return v.snapshot.lookupRoute(slug) }
func (v *View) resolveRoute(slug string) (Route, string, bool) { return v.snapshot.resolveRoute(slug) }
func (v *View) lookupProvider(id string) (Provider, bool)      { return v.snapshot.lookupProvider(id) }
func (v *View) resolvePolicy(route Route, keyID string, requested *Preferences) (EffectivePolicy, error) {
	return v.snapshot.resolvePolicy(route, keyID, requested)
}

func (v *View) InteractionTemplate(slug, target string) (*interaction.Template, bool) {
	template, ok := v.snapshot.contracts.interactions[slug][target]
	return ptr.Clone(template), ok
}

// targetTemplate uses the published contract for fixed models. Wildcard
// targets have no contract until a request binds a concrete model. Compile
// only that target and operation, caching the result per snapshot.
func targetTemplate[T any](route *Route, target, operation, key string, published map[string]map[string]*T, cache *wildcardTemplateCache[T], compile func(Route) (map[string]*T, error)) (*T, bool) {
	if template, ok := published[route.Slug][key]; ok {
		return ptr.Clone(template), true
	}
	if !ids.IsWildcardRouteSlug(route.Slug) || !slices.Contains(route.Operations, operation) {
		return nil, false
	}
	for _, candidate := range route.Targets {
		if candidate.ID != target || !ids.ValidWildcardModelSuffix(candidate.ProviderModel) {
			continue
		}
		cacheKey := wildcardTemplateKey{
			slug:          route.Slug,
			target:        target,
			operation:     operation,
			providerModel: candidate.ProviderModel,
		}
		if template, ok := cache.get(cacheKey); ok {
			return ptr.Clone(template), true
		}
		bound := *route
		bound.Targets = []Target{candidate}
		bound.Operations = []string{operation}
		templates, err := compile(bound)
		if err != nil {
			return nil, false
		}
		template, ok := templates[key]
		if !ok || template == nil {
			return nil, false
		}
		cache.put(cacheKey, template)
		return ptr.Clone(template), true
	}
	return nil, false
}

func (v *View) RealtimeTemplate(route *Route, target string) (*RealtimeTemplate, bool) {
	return targetTemplate(route, target, "realtime", target, v.snapshot.contracts.realtime, v.snapshot.contracts.wildcardRealtime, v.snapshot.compileRealtime)
}

func (v *View) WebRTCTemplate(route *Route, target string) (*RealtimeTemplate, bool) {
	return targetTemplate(route, target, "realtime", target, v.snapshot.contracts.webrtc, v.snapshot.contracts.wildcardWebRTC, v.snapshot.compileWebRTC)
}

func (v *View) DuplexTemplate(route *Route, target string) (*duplex.Template, bool) {
	return targetTemplate(route, target, "realtime", target, v.snapshot.contracts.duplex, v.snapshot.contracts.wildcardDuplex, v.snapshot.compileDuplex)
}

func (v *View) MediaTemplate(route *Route, target, operation string) (*media.Template, bool) {
	return targetTemplate(route, target, operation, operation+"/"+target, v.snapshot.contracts.media, v.snapshot.contracts.wildcardMedia, v.snapshot.compileMedia)
}

func (v *View) DurableTemplate(route *Route, target string) (*DurableTemplate, bool) {
	return targetTemplate(route, target, "batch", target, v.snapshot.contracts.durable, v.snapshot.contracts.wildcardDurable, v.snapshot.compileDurable)
}

// PinnedDurableTemplate binds a batch to the revision that owns its input
// file. A later publication may have changed the provider's model mapping.
func (v *View) PinnedDurableTemplate(route *Route, target Target, provider Provider) (*DurableTemplate, bool) {
	if current, ok := v.snapshot.Routes[route.Slug]; ok && current.RevisionID == route.RevisionID {
		if live, ok := v.lookupProvider(provider.ID); ok && live.RevisionID == provider.RevisionID {
			return v.DurableTemplate(route, target.ID)
		}
	}
	if !route.Fidelity.Strict() || !slices.Contains(route.Operations, "batch") || target.ProviderID != provider.ID {
		return nil, false
	}
	template, ok, err := compileDurableTarget(target, provider)
	return template, ok && err == nil
}

func (v *View) OperationTemplate(route *Route, target, operation string) (*unary.Template, bool) {
	return targetTemplate(route, target, operation, operation+"/"+target, v.snapshot.contracts.operations, v.snapshot.contracts.wildcardOperations, v.snapshot.compileOperations)
}

func (v *View) WithRoute(route Route) *View {
	snapshot := *v.snapshot
	snapshot.Routes = map[string]Route{route.Slug: cloneRoute(route)}
	snapshot.policies = nil
	snapshot.contracts.initWildcardCaches()
	snapshot.artifacts.routeSlugs = nil
	snapshot.artifacts.routesByScope = nil
	snapshot.artifacts.wildcardByPrefix = nil
	snapshot.artifacts.routeCapabilities = nil
	return &View{snapshot: &snapshot}
}

func (v *View) GuardrailWindow() int { return v.snapshot.Guardrails.Window() }
func (v *View) GuardrailEntries(b guardrails.Boundary) ([]guardrails.Entry, error) {
	if v.snapshot.artifacts.guardrailIndex == nil {
		return v.snapshot.Guardrails.Entries(b)
	}
	return v.snapshot.artifacts.guardrailIndex.Entries(b)
}
func (v *View) CompileGuardrailPolicy(id string) (guardrails.PolicyRevision, *guardrails.Engine, error) {
	engine, ok := v.snapshot.artifacts.guardrailIndex.Policy(id)
	if !ok {
		return guardrails.PolicyRevision{}, nil, guardrails.ErrSurface
	}
	p := v.snapshot.Guardrails.Policies[id]
	p.Entries = slices.Clone(p.Entries)
	return p, engine, nil
}

func (s *Snapshot) CompiledView() (*View, error) {
	owned := s.Clone()
	if err := owned.Compile(); err != nil {
		return nil, err
	}
	return &View{snapshot: owned}, nil
}

func (v *View) Digest() (string, error) { return v.snapshot.Digest() }
