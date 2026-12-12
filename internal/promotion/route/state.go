package route

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
)

type State struct {
	Configuration
	published     map[string]routes.PublishedRoute
	drafts        map[string]routes.OpenDraft
	directory     promotion.Directory
	providerNames promotion.Directory
}

func (s State) DraftVersions() map[string]string {
	return promotion.MapValues(s.drafts, func(d routes.OpenDraft) string { return d.ETag })
}

func Read(ctx context.Context, q database.Queryer, directory promotion.Directory) (State, error) {
	names, err := providers.ReadProviderNames(ctx, q)
	if err != nil {
		return State{}, err
	}
	providerNames := promotion.DirectoryOf(names)
	stored, err := routes.ReadPublishedRoutes(ctx, q)
	if err != nil {
		return State{}, err
	}
	published := promotion.Map(stored, func(r routes.PublishedRoute) Route {
		return routeOf(r.OpenDraft, projectName(directory, r.ProjectID), r.Retired, providerNames)
	})
	templates, err := readTemplates(ctx, q, directory)
	if err != nil {
		return State{}, err
	}
	drafts, err := routes.ReadOpenDrafts(ctx, q)
	if err != nil {
		return State{}, err
	}
	return State{
		Configuration: Configuration{Routes: published, Templates: templates},
		published:     promotion.Index(stored, func(r routes.PublishedRoute) string { return r.Slug }),
		drafts: promotion.Associate(drafts, func(d routes.OpenDraft) (string, routes.OpenDraft) {
			return draftKey(d.Slug, projectName(directory, d.ProjectID)), d
		}),
		directory:     directory,
		providerNames: providerNames,
	}, nil
}

func routeOf(d routes.OpenDraft, project *string, retired bool, providers promotion.Directory) Route {
	return Route{
		Behavior: d.Behavior, Slug: d.Slug, Project: project, Operations: d.Operations, OverallTimeoutMS: d.OverallTimeoutMS, MaxAttempts: d.MaxAttempts,
		RoutingPolicy: d.RoutingPolicy, Fidelity: d.Fidelity, ExposeUpstreamModels: d.ExposeUpstreamModels, Retired: retired,
		Targets: promotion.Map(d.Targets, func(t routing.PublishedTarget) Target {
			name, _ := providers.Name(t.ProviderID)
			return Target{Provider: name, ProviderModel: t.ProviderModel, Priority: t.Priority, Weight: t.Weight, TimeoutMS: int(t.TimeoutMS), Tags: t.Tags, Shadow: t.Shadow}
		}),
	}
}

func projectName(directory promotion.Directory, id *string) *string {
	if id == nil {
		return nil
	}
	name, ok := directory.Name(*id)
	if !ok {
		return nil
	}
	return &name
}

func draftKey(slug string, project *string) string {
	return slug + "\x00" + strings.ToLower(ptr.Value(project))
}

func projectIDOf(directory promotion.Directory, name *string) (*string, error) {
	if name == nil {
		return nil, nil
	}
	id, ok := directory.ID(*name)
	if !ok {
		return nil, promotion.UnknownProject(*name)
	}
	return &id, nil
}

func (s State) unchanged(r Route) (bool, error) {
	published, exists := s.published[r.Slug]
	if staged, ok := s.drafts[draftKey(r.Slug, r.Project)]; ok {
		previous := promotion.Index(published.Targets, func(t routing.PublishedTarget) string { return t.ProviderModelID })
		if slices.ContainsFunc(staged.Targets, func(t routing.PublishedTarget) bool {
			prior, ok := previous[t.ProviderModelID]
			return ok && prior.ID != t.ID
		}) {
			return false, nil
		}
		return s.sameRoute(r, staged)
	}
	if !exists {
		return false, nil
	}
	return s.sameRoute(r, published.OpenDraft)
}

func (s State) sameRoute(r Route, stored routes.OpenDraft) (bool, error) {
	current := routeOf(stored, projectName(s.directory, stored.ProjectID), false, s.providerNames)
	left, err := encodeRoute(r)
	if err != nil {
		return false, err
	}
	right, err := encodeRoute(current)
	if err != nil {
		return false, err
	}
	return bytes.Equal(left, right) && routes.SamePolicy(r.RoutingPolicy, current.RoutingPolicy), nil
}

func encodeRoute(r Route) ([]byte, error) {
	fidelity, err := routing.DecodeFidelity(r.Fidelity)
	if err != nil {
		return nil, err
	}
	encodedFidelity, err := json.Marshal(fidelity)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Route{
		Behavior: r.Behavior, Slug: r.Slug, Operations: normalizeOperations(r.Operations),
		OverallTimeoutMS: r.OverallTimeoutMS, MaxAttempts: r.MaxAttempts,
		Fidelity: encodedFidelity, ExposeUpstreamModels: r.ExposeUpstreamModels,
		Targets: slices.SortedFunc(slices.Values(promotion.Map(r.Targets, normalizeTarget)), func(a, b Target) int {
			return cmp.Or(strings.Compare(a.Provider, b.Provider), strings.Compare(a.ProviderModel, b.ProviderModel), cmp.Compare(a.Priority, b.Priority))
		}),
	})
}

func normalizeOperations(operations []string) []string {
	if len(operations) == 0 {
		return []string{"generation"}
	}
	return slices.Compact(slices.Sorted(slices.Values(operations)))
}

func normalizeTarget(t Target) Target {
	return Target{Provider: promotion.Fold(t.Provider), ProviderModel: t.ProviderModel, Priority: t.Priority, Weight: t.Weight, TimeoutMS: t.TimeoutMS, Tags: slices.Sorted(slices.Values(t.Tags)), Shadow: t.Shadow}
}
