package models

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

// Dependencies are the collaborators the catalog serves through. Begin
// assigns the request identity and headers every inference response carries
// and returns the release the request is pinned to.
type Dependencies struct {
	Gate     *ingress.Gate
	Begin    func(http.ResponseWriter, *http.Request) *release.Release
	Now      func() time.Time
	Workflow func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability
}

// Handler serves the model catalog surfaces.
type Handler struct {
	gate     *ingress.Gate
	begin    func(http.ResponseWriter, *http.Request) *release.Release
	now      func() time.Time
	workflow func(context.Context, *release.Release, keyauthority.Authority, routing.Route, string) *routing.WorkflowCapability
}

func New(deps Dependencies) *Handler {
	return &Handler{gate: deps.Gate, begin: deps.Begin, now: deps.Now, workflow: deps.Workflow}
}

type capabilities struct {
	routing.RouteCapabilities
	GatewayExecution *routing.WorkflowCapability `json:"gateway_execution,omitempty"`
}

func (h *Handler) capabilities(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, surface string, dynamic bool) capabilities {
	var caps routing.RouteCapabilities
	var ok bool
	if !dynamic {
		caps, ok = rel.Snapshot().RouteCapabilities(route.Slug)
	}
	if !ok {
		caps = routing.EffectiveCapabilities(rel.Snapshot(), route)
	}
	return capabilities{
		RouteCapabilities: caps,
		GatewayExecution:  h.workflow(ctx, rel, authority, route, surface),
	}
}

type openAIModel struct {
	ID           string       `json:"id"`
	Object       string       `json:"object"`
	Created      int64        `json:"created"`
	OwnedBy      string       `json:"owned_by"`
	Capabilities capabilities `json:"capabilities"`
}

type openAIModelList struct {
	Object string        `json:"object"`
	Data   []openAIModel `json:"data"`
}

type anthropicModel struct {
	ID           string       `json:"id"`
	Type         string       `json:"type"`
	DisplayName  string       `json:"display_name"`
	CreatedAt    string       `json:"created_at"`
	Capabilities capabilities `json:"capabilities"`
}

type anthropicModelList struct {
	Data    []anthropicModel `json:"data"`
	HasMore bool             `json:"has_more"`
	FirstID *string          `json:"first_id"`
	LastID  *string          `json:"last_id"`
}

type geminiModel struct {
	Name                       string       `json:"name"`
	DisplayName                string       `json:"displayName"`
	SupportedGenerationMethods []string     `json:"supportedGenerationMethods"`
	Capabilities               capabilities `json:"capabilities"`
}

type geminiModelList struct {
	Models []geminiModel `json:"models"`
}

type expandedWildcardModel struct {
	id     string
	suffix string
}

func expandWildcardModels(snapshot *routing.View, route routing.Route) []expandedWildcardModel {
	if !route.ExposeUpstreamModels || !ids.IsWildcardRouteSlug(route.Slug) {
		return nil
	}
	prefix, ok := ids.WildcardRoutePrefix(route.Slug)
	if !ok {
		return nil
	}
	seen := map[string]string{}
	for _, target := range route.Targets {
		if target.Shadow != nil {
			continue
		}
		provider, ok := snapshot.LookupProvider(target.ProviderID)
		if !ok || !provider.Enabled() {
			continue
		}
		for _, model := range provider.ModelsForOperations(route.Operations) {
			suffix, matched := routing.ExpandWildcardModelSuffix(target.ProviderModel, model)
			if !matched {
				continue
			}
			expandedID := prefix + suffix
			// Only the winning route may advertise an ID. Exact and more
			// specific wildcard routes have their own authorization checks.
			if winner, ok := snapshot.LookupRoute(expandedID); !ok || winner.Slug() != route.Slug {
				continue
			}
			if _, dup := seen[expandedID]; !dup {
				seen[expandedID] = suffix
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	expanded := make([]expandedWildcardModel, 0, len(seen))
	for id, suffix := range seen {
		expanded = append(expanded, expandedWildcardModel{id: id, suffix: suffix})
	}
	slices.SortFunc(expanded, func(a, b expandedWildcardModel) int { return strings.Compare(a.id, b.id) })
	return expanded
}

func (h *Handler) object(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route *routing.Route, id string, dynamic bool) openAIModel {
	return openAIModel{
		ID:           id,
		Object:       "model",
		Created:      route.PublishedAt.Unix(),
		OwnedBy:      "openllmproxy",
		Capabilities: h.capabilities(ctx, rel, authority, *route, "openai", dynamic),
	}
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	rel := h.begin(w, r)
	authority, e := h.gate.Authenticate(r, "models_read")
	if e != nil {
		fault.WriteError(w, e)
		return
	}
	now := h.now()
	snapshot := rel.Snapshot()
	slugs := snapshot.RouteSlugs()
	data := []openAIModel{}
	for _, slug := range slugs {
		rv, ok := snapshot.LookupRoute(slug)
		if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
			continue
		}
		route := rv.Clone()
		data = append(data, h.object(r.Context(), rel, authority, &route, route.Slug, false))
		if route.ExposeUpstreamModels && ids.IsWildcardRouteSlug(route.Slug) {
			for _, item := range expandWildcardModels(snapshot, route) {
				bound := routing.BindRouteTargets(route, item.suffix)
				data = append(data, h.object(r.Context(), rel, authority, &bound, item.id, true))
			}
		}
	}
	fault.WriteJSON(w, openAIModelList{Object: "list", Data: data})
}

func resolveCatalogRoute(snapshot *routing.View, slug string) (routing.Route, string, bool) {
	if ids.IsWildcardRouteSlug(slug) {
		rv, ok := snapshot.LookupRoute(slug)
		if !ok {
			return routing.Route{}, "", false
		}
		return rv.Clone(), "", true
	}
	return snapshot.ResolveRoute(slug)
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	rel := h.begin(w, r)
	authority, e := h.gate.Authenticate(r, "models_read")
	if e != nil {
		fault.WriteError(w, e)
		return
	}
	slug := r.PathValue("model")
	route, suffix, ok := resolveCatalogRoute(rel.Snapshot(), slug)
	if !ok || !authority.Allows("models_read", route.Slug, route.ProjectID, h.now()) {
		fault.WriteError(w, fault.ModelNotFound(slug))
		return
	}
	id := route.Slug
	dynamic := false
	if suffix != "" {
		route = routing.BindRouteTargets(route, suffix)
		id = slug
		dynamic = true
	}
	fault.WriteJSON(w, h.object(r.Context(), rel, authority, &route, id, dynamic))
}

func (h *Handler) anthropic(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, id string, dynamic bool) anthropicModel {
	return anthropicModel{
		ID:           id,
		Type:         "model",
		DisplayName:  id,
		CreatedAt:    route.PublishedAt.UTC().Format("2006-01-02T15:04:05Z"),
		Capabilities: h.capabilities(ctx, rel, authority, route, "anthropic", dynamic),
	}
}

func geminiSupports(view *routing.View, route routing.Route, operation, mode string) bool {
	if !slices.Contains(route.Operations, operation) {
		return false
	}
	supports := func(tags []string) bool {
		for _, target := range route.Targets {
			if target.Shadow != nil || !target.MatchesTags(tags) {
				continue
			}
			provider, ok := view.LookupProvider(target.ProviderID)
			if ok && provider.Enabled() && provider.Supports(target.ProviderModel, operation, "gemini", mode) {
				return true
			}
		}
		return false
	}
	for _, selector := range route.Selectors {
		if !selector.When.MatchesMode(operation, mode == "streaming") {
			continue
		}
		if selector.Route != "" {
			next, ok := view.FindRoute(selector.Route)
			if !ok || !slices.Contains(next.Operations, operation) {
				continue
			}
			if geminiSupports(view, next, operation, mode) {
				return true
			}
		} else if supports(selector.Tags) {
			return true
		}
		if selector.When.MatchesEveryInput() {
			return false
		}
	}
	return supports(nil)
}

func geminiEmbeddingSupport(view *routing.View, route routing.Route) (single, batch bool) {
	if !route.Fidelity.Strict() || !slices.Contains(route.Operations, "embeddings") {
		return false, false
	}
	for _, target := range route.Targets {
		if target.Shadow != nil {
			continue
		}
		provider, ok := view.LookupProvider(target.ProviderID)
		if !ok || !provider.Enabled() || !provider.Supports(target.ProviderModel, "embeddings", "gemini", "unary") {
			continue
		}
		if template, ok := view.OperationTemplate(&route, target.ID, "embeddings"); ok {
			single = single || template.SupportsSourceDialect("gemini-embeddings")
			batch = batch || template.SupportsSourceDialect("gemini-batch-embeddings")
		}
	}
	return single, batch
}

func (h *Handler) gemini(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, surface, id string, dynamic bool) geminiModel {
	methods := []string{}
	if geminiSupports(rel.Snapshot(), route, "generation", "unary") {
		methods = append(methods, "generateContent")
	}
	if geminiSupports(rel.Snapshot(), route, "generation", "streaming") {
		methods = append(methods, "streamGenerateContent")
	}
	if geminiSupports(rel.Snapshot(), route, "token_count", "unary") {
		methods = append(methods, "countTokens")
	}
	single, batch := geminiEmbeddingSupport(rel.Snapshot(), route)
	if single {
		methods = append(methods, "embedContent")
	}
	if batch {
		methods = append(methods, "batchEmbedContents")
	}
	return geminiModel{
		Name:                       "models/" + id,
		DisplayName:                id,
		SupportedGenerationMethods: methods,
		Capabilities:               h.capabilities(ctx, rel, authority, route, surface, dynamic),
	}
}

func (h *Handler) Native(w http.ResponseWriter, r *http.Request) {
	rel := h.begin(w, r)
	surface := fault.RequestSurface(r)
	authority, e := h.gate.Authenticate(r, "models_read")
	if e != nil {
		fault.WriteSurfaceError(w, e, surface)
		return
	}
	if slug := r.PathValue("model"); slug != "" {
		route, suffix, ok := resolveCatalogRoute(rel.Snapshot(), slug)
		if !ok || !authority.Allows("models_read", route.Slug, route.ProjectID, h.now()) {
			fault.WriteSurfaceError(w, fault.ModelNotFound(slug), surface)
			return
		}
		id := route.Slug
		dynamic := false
		if suffix != "" {
			route = routing.BindRouteTargets(route, suffix)
			id = slug
			dynamic = true
		}
		if surface == "anthropic" {
			fault.WriteJSON(w, h.anthropic(r.Context(), rel, authority, route, id, dynamic))
			return
		}
		fault.WriteJSON(w, h.gemini(r.Context(), rel, authority, route, surface, id, dynamic))
		return
	}
	now := h.now()
	snapshot := rel.Snapshot()
	slugs := snapshot.RouteSlugs()
	if surface == "anthropic" {
		rows := []anthropicModel{}
		for _, slug := range slugs {
			rv, ok := snapshot.LookupRoute(slug)
			if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
				continue
			}
			route := rv.Clone()
			rows = append(rows, h.anthropic(r.Context(), rel, authority, route, route.Slug, false))
			if route.ExposeUpstreamModels && ids.IsWildcardRouteSlug(route.Slug) {
				for _, item := range expandWildcardModels(snapshot, route) {
					bound := routing.BindRouteTargets(route, item.suffix)
					rows = append(rows, h.anthropic(r.Context(), rel, authority, bound, item.id, true))
				}
			}
		}
		var first, last *string
		if len(rows) > 0 {
			first = &rows[0].ID
			last = &rows[len(rows)-1].ID
		}
		fault.WriteJSON(w, anthropicModelList{Data: rows, HasMore: false, FirstID: first, LastID: last})
		return
	}
	rows := []geminiModel{}
	for _, slug := range slugs {
		rv, ok := snapshot.LookupRoute(slug)
		if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
			continue
		}
		route := rv.Clone()
		rows = append(rows, h.gemini(r.Context(), rel, authority, route, surface, route.Slug, false))
		if route.ExposeUpstreamModels && ids.IsWildcardRouteSlug(route.Slug) {
			for _, item := range expandWildcardModels(snapshot, route) {
				bound := routing.BindRouteTargets(route, item.suffix)
				rows = append(rows, h.gemini(r.Context(), rel, authority, bound, surface, item.id, true))
			}
		}
	}
	fault.WriteJSON(w, geminiModelList{Models: rows})
}
