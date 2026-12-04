package route

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/project"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/routes"
	"github.com/tyk-swe/olp/internal/routing"
)

type State struct {
	Configuration
	published     map[string]Route
	drafts        map[string]draft
	directory     promotion.Directory
	providerNames promotion.Directory
}

type draft struct {
	id, etag string
	route    Route
}

func (s State) DraftVersions() map[string]string {
	return promotion.MapValues(s.drafts, func(d draft) string { return d.etag })
}

func Read(ctx context.Context, q database.Queryer) (State, error) {
	directory, err := project.ReadDirectory(ctx, q)
	if err != nil {
		return State{}, err
	}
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
		published:     promotion.Index(published, slugOf),
		drafts:        indexDrafts(drafts, directory, providerNames),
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

func indexDrafts(drafts []routes.OpenDraft, directory, providers promotion.Directory) map[string]draft {
	return maps.Collect(func(yield func(string, draft) bool) {
		for _, d := range drafts {
			name := projectName(directory, d.ProjectID)
			if !yield(draftKey(d.Slug, name), draft{id: d.ID, etag: d.ETag, route: routeOf(d, name, false, providers)}) {
				return
			}
		}
	})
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

func (s State) current(r Route) (Route, bool) {
	if staged, ok := s.drafts[draftKey(r.Slug, r.Project)]; ok {
		return staged.route, true
	}
	published, ok := s.published[r.Slug]
	return published, ok
}

func (s State) unchanged(r Route) (bool, error) {
	current, ok := s.current(r)
	if !ok {
		return false, nil
	}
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
		Behavior: r.Behavior, Slug: r.Slug, Operations: slices.Sorted(slices.Values(r.Operations)),
		OverallTimeoutMS: r.OverallTimeoutMS, MaxAttempts: r.MaxAttempts,
		Fidelity: encodedFidelity, ExposeUpstreamModels: r.ExposeUpstreamModels,
		Targets: slices.SortedFunc(slices.Values(promotion.Map(r.Targets, normalizeTarget)), func(a, b Target) int {
			return cmp.Or(strings.Compare(strings.ToLower(a.Provider), strings.ToLower(b.Provider)), strings.Compare(a.ProviderModel, b.ProviderModel), cmp.Compare(a.Priority, b.Priority))
		}),
	})
}

func normalizeTarget(t Target) Target {
	return Target{Provider: t.Provider, ProviderModel: t.ProviderModel, Priority: t.Priority, Weight: t.Weight, TimeoutMS: t.TimeoutMS, Tags: slices.Sorted(slices.Values(t.Tags)), Shadow: t.Shadow}
}
