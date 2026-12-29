package models

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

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
	Version                    string       `json:"version,omitempty"`
	DisplayName                string       `json:"displayName"`
	InputTokenLimit            *int64       `json:"inputTokenLimit,omitempty"`
	OutputTokenLimit           *int64       `json:"outputTokenLimit,omitempty"`
	SupportedGenerationMethods []string     `json:"supportedGenerationMethods"`
	Capabilities               capabilities `json:"capabilities"`
}

type geminiModelList struct {
	Models        []geminiModel `json:"models"`
	NextPageToken string        `json:"nextPageToken,omitempty"`
}

const (
	defaultAnthropicListLimit = 20
	defaultGeminiPageSize     = 50
	maxCatalogPageSize        = 1000
)

type catalogEntry struct {
	id      string
	route   routing.RouteView
	cloned  *routing.Route
	suffix  string
	dynamic bool
}

func (e catalogEntry) materialize() routing.Route {
	var route routing.Route
	if e.cloned != nil {
		route = *e.cloned
	} else {
		route = e.route.Clone()
	}
	if e.dynamic {
		route = routing.BindRouteTargets(route, e.suffix)
	}
	return route
}

func collectCatalogEntries(snapshot *routing.View, authority keyauthority.Authority, now time.Time) []catalogEntry {
	slugs := snapshot.RouteSlugs()
	entries := make([]catalogEntry, 0, len(slugs))
	needsSort := false
	for _, slug := range slugs {
		rv, ok := snapshot.LookupRoute(slug)
		if !ok || !authority.Allows("models_read", slug, rv.ProjectID(), now) {
			continue
		}
		if !ids.IsWildcardRouteSlug(slug) {
			entries = append(entries, catalogEntry{id: slug, route: rv})
			continue
		}
		route := rv.Clone()
		entries = append(entries, catalogEntry{id: route.Slug, route: rv, cloned: &route})
		if route.ExposeUpstreamModels {
			expanded := expandWildcardModels(snapshot, route)
			if len(expanded) > 0 {
				needsSort = true
				for _, item := range expanded {
					entries = append(entries, catalogEntry{
						id:      item.id,
						route:   rv,
						cloned:  &route,
						suffix:  item.suffix,
						dynamic: true,
					})
				}
			}
		}
	}
	if needsSort {
		slices.SortFunc(entries, func(a, b catalogEntry) int { return strings.Compare(a.id, b.id) })
	}
	return entries
}

type anthropicListParams struct {
	limit    int
	beforeID string
	afterID  string
}

func parseAnthropicListParams(query url.Values) (anthropicListParams, *fault.Error) {
	before, after := query.Get("before_id"), query.Get("after_id")
	if before != "" && after != "" {
		return anthropicListParams{}, fault.InvalidRequest("invalid_request", "before_id and after_id cannot be used together.", nil)
	}
	limit := defaultAnthropicListLimit
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxCatalogPageSize {
			param := "limit"
			return anthropicListParams{}, fault.InvalidRequest("invalid_value", "limit must be an integer between 1 and 1000.", &param)
		}
		limit = parsed
	}
	return anthropicListParams{limit: limit, beforeID: before, afterID: after}, nil
}

func paginateAnthropic(entries []catalogEntry, params anthropicListParams) ([]catalogEntry, bool, *fault.Error) {
	switch {
	case params.afterID != "":
		idx, found := slices.BinarySearchFunc(entries, params.afterID, func(e catalogEntry, target string) int {
			return strings.Compare(e.id, target)
		})
		if !found {
			param := "after_id"
			return nil, false, fault.InvalidRequest("invalid_value", "after_id must identify an accessible model.", &param)
		}
		start := idx + 1
		end := min(len(entries), start+params.limit)
		return entries[start:end], end < len(entries), nil
	case params.beforeID != "":
		idx, found := slices.BinarySearchFunc(entries, params.beforeID, func(e catalogEntry, target string) int {
			return strings.Compare(e.id, target)
		})
		if !found {
			param := "before_id"
			return nil, false, fault.InvalidRequest("invalid_value", "before_id must identify an accessible model.", &param)
		}
		end := idx
		start := max(0, end-params.limit)
		return entries[start:end], start > 0, nil
	default:
		end := min(len(entries), params.limit)
		return entries[:end], end < len(entries), nil
	}
}

type geminiListParams struct {
	pageSize int
	afterID  string
}

func encodeGeminiPageToken(lastID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(lastID))
}

func decodeGeminiPageToken(raw string) (string, bool) {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || len(decoded) == 0 || !utf8.Valid(decoded) {
		return "", false
	}
	id := string(decoded)
	for _, r := range id {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return "", false
		}
	}
	return id, true
}

func parseGeminiListParams(query url.Values) (geminiListParams, *fault.Error) {
	pageSize := defaultGeminiPageSize
	if raw := query.Get("pageSize"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maxCatalogPageSize {
			param := "pageSize"
			return geminiListParams{}, fault.InvalidRequest("invalid_value", "pageSize must be an integer between 1 and 1000.", &param)
		}
		pageSize = parsed
	}
	var afterID string
	if raw := query.Get("pageToken"); raw != "" {
		decoded, ok := decodeGeminiPageToken(raw)
		if !ok {
			param := "pageToken"
			return geminiListParams{}, fault.InvalidRequest("invalid_value", "pageToken is invalid.", &param)
		}
		afterID = decoded
	}
	return geminiListParams{pageSize: pageSize, afterID: afterID}, nil
}

func paginateGemini(entries []catalogEntry, params geminiListParams) ([]catalogEntry, string) {
	start := 0
	if params.afterID != "" {
		idx, found := slices.BinarySearchFunc(entries, params.afterID, func(e catalogEntry, target string) int {
			return strings.Compare(e.id, target)
		})
		start = idx
		if found {
			start = idx + 1
		}
	}
	end := min(len(entries), start+params.pageSize)
	page := entries[start:end]
	nextToken := ""
	if end < len(entries) && len(page) > 0 {
		nextToken = encodeGeminiPageToken(page[len(page)-1].id)
	}
	return page, nextToken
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
	caps := h.capabilities(ctx, rel, authority, route, surface, dynamic)
	version := ""
	if route.Revision > 0 {
		version = strconv.Itoa(route.Revision)
	} else if route.RevisionID != "" {
		version = route.RevisionID
	}
	return geminiModel{
		Name:                       "models/" + id,
		Version:                    version,
		DisplayName:                id,
		InputTokenLimit:            caps.ContextLength,
		OutputTokenLimit:           caps.MaxOutputTokens,
		SupportedGenerationMethods: methods,
		Capabilities:               caps,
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
	if surface == "anthropic" {
		params, paramErr := parseAnthropicListParams(r.URL.Query())
		if paramErr != nil {
			fault.WriteSurfaceError(w, paramErr, surface)
			return
		}
		entries := collectCatalogEntries(snapshot, authority, now)
		page, hasMore, pageErr := paginateAnthropic(entries, params)
		if pageErr != nil {
			fault.WriteSurfaceError(w, pageErr, surface)
			return
		}
		rows := make([]anthropicModel, 0, len(page))
		for _, entry := range page {
			route := entry.materialize()
			rows = append(rows, h.anthropic(r.Context(), rel, authority, route, entry.id, entry.dynamic))
		}
		var first, last *string
		if len(rows) > 0 {
			first = &rows[0].ID
			last = &rows[len(rows)-1].ID
		}
		fault.WriteJSON(w, anthropicModelList{Data: rows, HasMore: hasMore, FirstID: first, LastID: last})
		return
	}
	params, paramErr := parseGeminiListParams(r.URL.Query())
	if paramErr != nil {
		fault.WriteSurfaceError(w, paramErr, surface)
		return
	}
	entries := collectCatalogEntries(snapshot, authority, now)
	page, nextPageToken := paginateGemini(entries, params)
	rows := make([]geminiModel, 0, len(page))
	for _, entry := range page {
		route := entry.materialize()
		rows = append(rows, h.gemini(r.Context(), rel, authority, route, surface, entry.id, entry.dynamic))
	}
	fault.WriteJSON(w, geminiModelList{Models: rows, NextPageToken: nextPageToken})
}
