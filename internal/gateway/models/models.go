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

func (h *Handler) capabilities(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, surface string) capabilities {
	caps, ok := rel.Snapshot().RouteCapabilities(route.Slug)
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

func (h *Handler) object(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route *routing.Route) openAIModel {
	return h.objectWithID(ctx, rel, authority, route, route.Slug)
}

func (h *Handler) objectWithID(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route *routing.Route, id string) openAIModel {
	return openAIModel{
		ID:           id,
		Object:       "model",
		Created:      route.PublishedAt.Unix(),
		OwnedBy:      "openllmproxy",
		Capabilities: h.capabilities(ctx, rel, authority, *route, "openai"),
	}
}

func extractPatternSuffix(pattern, upstreamModel string) (string, bool) {
	if pattern == "*" {
		return upstreamModel, ids.ValidModelSuffix(upstreamModel)
	}
	before, after, ok := strings.Cut(pattern, "*")
	if !ok || strings.Contains(after, "*") {
		return "", false
	}
	if !strings.HasPrefix(upstreamModel, before) || !strings.HasSuffix(upstreamModel, after) {
		return "", false
	}
	if len(upstreamModel) < len(before)+len(after) {
		return "", false
	}
	suffix := upstreamModel[len(before) : len(upstreamModel)-len(after)]
	if !ids.ValidModelSuffix(suffix) {
		return "", false
	}
	return suffix, true
}

func resolvePatternModel(pattern, suffix string) (string, bool) {
	if !strings.Contains(pattern, "*") {
		return pattern, pattern != ""
	}
	if !ids.ValidModelSuffix(suffix) {
		return "", false
	}
	resolved := strings.Replace(pattern, "*", suffix, 1)
	if strings.Contains(resolved, "*") || !ids.ValidModelSuffix(resolved) {
		return "", false
	}
	return resolved, true
}

func bindWildcardRoute(route routing.Route, suffix string) routing.Route {
	if suffix == "" {
		return route
	}
	bound := route
	targets := make([]routing.Target, 0, len(route.Targets))
	for _, t := range route.Targets {
		if resolved, ok := resolvePatternModel(t.ProviderModel, suffix); ok {
			t.ProviderModel = resolved
			targets = append(targets, t)
		}
	}
	bound.Targets = targets
	return bound
}

func wildcardModelCataloged(snapshot *routing.View, route routing.Route, suffix string) bool {
	for _, target := range route.Targets {
		if target.Shadow != nil {
			continue
		}
		model, ok := resolvePatternModel(target.ProviderModel, suffix)
		if !ok {
			continue
		}
		provider, ok := snapshot.FindProvider(target.ProviderID)
		if !ok || !provider.Enabled {
			continue
		}
		if provider.Cataloged(model) {
			return true
		}
	}
	return false
}

func expandedWildcardModels(snapshot *routing.View, route routing.Route) []struct {
	id     string
	suffix string
} {
	if !route.ExposeUpstreamModels {
		return nil
	}
	prefix, ok := ids.WildcardRoutePrefix(route.Slug)
	if !ok {
		return nil
	}
	exactSlugs := make(map[string]struct{})
	for _, existing := range snapshot.RouteSlugs() {
		exactSlugs[existing] = struct{}{}
	}
	seen := make(map[string]string)
	for _, target := range route.Targets {
		if target.Shadow != nil {
			continue
		}
		provider, ok := snapshot.FindProvider(target.ProviderID)
		if !ok || !provider.Enabled {
			continue
		}
		for _, cap := range provider.Capabilities {
			if !slices.Contains(route.Operations, cap.Operation) {
				continue
			}
			suffix, matched := extractPatternSuffix(target.ProviderModel, cap.Model)
			if !matched {
				continue
			}
			expandedID := prefix + suffix
			if _, exists := exactSlugs[expandedID]; exists || !ids.ValidRouteSlug(expandedID) {
				continue
			}
			seen[expandedID] = suffix
		}
	}
	if len(seen) == 0 {
		return nil
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]struct {
		id     string
		suffix string
	}, 0, len(keys))
	for _, k := range keys {
		out = append(out, struct {
			id     string
			suffix string
		}{id: k, suffix: seen[k]})
	}
	return out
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
	data := []openAIModel{}
	for _, slug := range snapshot.RouteSlugs() {
		rv, ok := snapshot.LookupRoute(slug)
		if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
			continue
		}
		route := rv.Clone()
		data = append(data, h.object(r.Context(), rel, authority, &route))
		for _, expanded := range expandedWildcardModels(snapshot, route) {
			bound := bindWildcardRoute(route, expanded.suffix)
			data = append(data, openAIModel{
				ID:      expanded.id,
				Object:  "model",
				Created: route.PublishedAt.Unix(),
				OwnedBy: "openllmproxy",
				Capabilities: capabilities{
					RouteCapabilities: routing.EffectiveCapabilities(snapshot, bound),
					GatewayExecution:  h.workflow(r.Context(), rel, authority, bound, "openai"),
				},
			})
		}
	}
	slices.SortFunc(data, func(a, b openAIModel) int { return strings.Compare(a.ID, b.ID) })
	fault.WriteJSON(w, openAIModelList{Object: "list", Data: data})
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	rel := h.begin(w, r)
	authority, e := h.gate.Authenticate(r, "models_read")
	if e != nil {
		fault.WriteError(w, e)
		return
	}
	slug := r.PathValue("model")
	snapshot := rel.Snapshot()
	route, suffix, ok := snapshot.MatchRoute(slug)
	if !ok || !authority.Allows("models_read", route.Slug, route.ProjectID, h.now()) {
		fault.WriteError(w, fault.ModelNotFound(slug))
		return
	}
	if suffix != "" {
		if !route.AllowsUncatalogedModels() && !wildcardModelCataloged(snapshot, route, suffix) {
			fault.WriteError(w, fault.ModelNotFound(slug))
			return
		}
		bound := bindWildcardRoute(route, suffix)
		fault.WriteJSON(w, openAIModel{
			ID:      slug,
			Object:  "model",
			Created: route.PublishedAt.Unix(),
			OwnedBy: "openllmproxy",
			Capabilities: capabilities{
				RouteCapabilities: routing.EffectiveCapabilities(snapshot, bound),
				GatewayExecution:  h.workflow(r.Context(), rel, authority, bound, "openai"),
			},
		})
		return
	}
	fault.WriteJSON(w, h.object(r.Context(), rel, authority, &route))
}

func (h *Handler) anthropic(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route) anthropicModel {
	return anthropicModel{
		ID:           route.Slug,
		Type:         "model",
		DisplayName:  route.Slug,
		CreatedAt:    route.PublishedAt.UTC().Format("2006-01-02T15:04:05Z"),
		Capabilities: h.capabilities(ctx, rel, authority, route, "anthropic"),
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
		if template, ok := view.OperationTemplate(route.Slug, target.ID, "embeddings"); ok {
			single = single || template.SupportsSourceDialect("gemini-embeddings")
			batch = batch || template.SupportsSourceDialect("gemini-batch-embeddings")
		}
	}
	return single, batch
}

func (h *Handler) gemini(ctx context.Context, rel *release.Release, authority keyauthority.Authority, route routing.Route, surface string) geminiModel {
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
		Name:                       "models/" + route.Slug,
		DisplayName:                route.Slug,
		SupportedGenerationMethods: methods,
		Capabilities:               h.capabilities(ctx, rel, authority, route, surface),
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
		snapshot := rel.Snapshot()
		route, suffix, ok := snapshot.MatchRoute(slug)
		if !ok || !authority.Allows("models_read", route.Slug, route.ProjectID, h.now()) {
			fault.WriteSurfaceError(w, fault.ModelNotFound(slug), surface)
			return
		}
		if suffix != "" {
			if !route.AllowsUncatalogedModels() && !wildcardModelCataloged(snapshot, route, suffix) {
				fault.WriteSurfaceError(w, fault.ModelNotFound(slug), surface)
				return
			}
			bound := bindWildcardRoute(route, suffix)
			if surface == "anthropic" {
				fault.WriteJSON(w, anthropicModel{
					ID:          slug,
					Type:        "model",
					DisplayName: slug,
					CreatedAt:   route.PublishedAt.UTC().Format("2006-01-02T15:04:05Z"),
					Capabilities: capabilities{
						RouteCapabilities: routing.EffectiveCapabilities(snapshot, bound),
						GatewayExecution:  h.workflow(r.Context(), rel, authority, bound, "anthropic"),
					},
				})
				return
			}
			item := h.gemini(r.Context(), rel, authority, bound, surface)
			item.Name = "models/" + slug
			item.DisplayName = slug
			item.Capabilities = capabilities{
				RouteCapabilities: routing.EffectiveCapabilities(snapshot, bound),
				GatewayExecution:  h.workflow(r.Context(), rel, authority, bound, surface),
			}
			fault.WriteJSON(w, item)
			return
		}
		if surface == "anthropic" {
			fault.WriteJSON(w, h.anthropic(r.Context(), rel, authority, route))
			return
		}
		fault.WriteJSON(w, h.gemini(r.Context(), rel, authority, route, surface))
		return
	}
	now := h.now()
	snapshot := rel.Snapshot()
	if surface == "anthropic" {
		rows := []anthropicModel{}
		for _, slug := range snapshot.RouteSlugs() {
			rv, ok := snapshot.LookupRoute(slug)
			if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
				continue
			}
			route := rv.Clone()
			rows = append(rows, h.anthropic(r.Context(), rel, authority, route))
			for _, expanded := range expandedWildcardModels(snapshot, route) {
				bound := bindWildcardRoute(route, expanded.suffix)
				rows = append(rows, anthropicModel{
					ID:          expanded.id,
					Type:        "model",
					DisplayName: expanded.id,
					CreatedAt:   route.PublishedAt.UTC().Format("2006-01-02T15:04:05Z"),
					Capabilities: capabilities{
						RouteCapabilities: routing.EffectiveCapabilities(snapshot, bound),
						GatewayExecution:  h.workflow(r.Context(), rel, authority, bound, "anthropic"),
					},
				})
			}
		}
		slices.SortFunc(rows, func(a, b anthropicModel) int { return strings.Compare(a.ID, b.ID) })
		var first, last *string
		if len(rows) > 0 {
			first = &rows[0].ID
			last = &rows[len(rows)-1].ID
		}
		fault.WriteJSON(w, anthropicModelList{Data: rows, HasMore: false, FirstID: first, LastID: last})
		return
	}
	rows := []geminiModel{}
	for _, slug := range snapshot.RouteSlugs() {
		rv, ok := snapshot.LookupRoute(slug)
		if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
			continue
		}
		route := rv.Clone()
		rows = append(rows, h.gemini(r.Context(), rel, authority, route, surface))
		for _, expanded := range expandedWildcardModels(snapshot, route) {
			bound := bindWildcardRoute(route, expanded.suffix)
			item := h.gemini(r.Context(), rel, authority, bound, surface)
			item.Name = "models/" + expanded.id
			item.DisplayName = expanded.id
			item.Capabilities = capabilities{
				RouteCapabilities: routing.EffectiveCapabilities(snapshot, bound),
				GatewayExecution:  h.workflow(r.Context(), rel, authority, bound, surface),
			}
			rows = append(rows, item)
		}
	}
	slices.SortFunc(rows, func(a, b geminiModel) int { return strings.Compare(a.Name, b.Name) })
	fault.WriteJSON(w, geminiModelList{Models: rows})
}
