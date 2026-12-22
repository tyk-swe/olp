package retrieval

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	apikeys "github.com/tyk-swe/olp/internal/identity/keys"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/retrieval"
)

const (
	maxBindings  = 512
	maxKeyGrants = 2000
)

type Binding struct {
	Project        string
	Name           string
	Route          string
	TargetProvider string
	Backend        string
	Resource       string
	Fields         retrieval.Fields
	KeyGrants      []string
	Enabled        bool
}

type routeStage struct {
	staged          bool
	projectDeclared bool
	errorDetail     string
}

type Desired struct {
	Bindings []Binding
	stages   map[string]routeStage
}

func Parse(document contract.ConfigurationDocument, names promotion.Names) (Desired, error) {
	entries := ptr.Value(document.RetrievalBindings)
	if len(entries) > maxBindings {
		return Desired{}, problem.Invalid("retrieval_bindings", "Declare at most 512 retrieval bindings.")
	}
	seen := make(map[string]struct{}, len(entries))
	bindings := make([]Binding, len(entries))
	for i, entry := range entries {
		k := entryKey(entry)
		_, duplicate := seen[k]
		seen[k] = struct{}{}
		parsed, err := parseEntry(entry, duplicate)
		if err != nil {
			return Desired{}, err
		}
		bindings[i] = parsed
	}
	sorted := slices.SortedFunc(slices.Values(bindings), func(a, b Binding) int { return cmp.Compare(key(a), key(b)) })
	return Desired{
		Bindings: sorted,
		stages: promotion.Associate(sorted, func(binding Binding) (string, routeStage) {
			return key(binding), stageOf(document, names, binding)
		}),
	}, nil
}

func parseEntry(entry contract.ConfigurationRetrievalBinding, duplicate bool) (Binding, error) {
	fields, err := promotion.Convert[retrieval.Fields](entry.Fields)
	if err != nil {
		return Binding{}, err
	}
	binding := Binding{
		Project:        strings.TrimSpace(entry.Project),
		Name:           strings.TrimSpace(entry.Name),
		Route:          entry.Route,
		TargetProvider: entry.TargetProvider,
		Backend:        string(entry.Backend),
		Resource:       entry.BackendResource,
		Fields:         fields,
		KeyGrants:      append([]string{}, slices.Compact(slices.Sorted(slices.Values(entry.KeyGrants)))...),
		Enabled:        entry.Enabled,
	}
	if !promotion.ValidLabel(binding.Project) || !promotion.ValidLabel(binding.Name) || !promotion.ValidLabel(binding.TargetProvider) || binding.Route == "" || len(binding.Route) > 128 || duplicate || !ids.ValidRetrievalResource(binding.Backend, binding.Resource) {
		return Binding{}, invalidIdentity()
	}
	if err := retrieval.ValidateFields(binding.Backend, binding.Fields); err != nil {
		return Binding{}, problem.Invalid("retrieval_bindings.fields", err.Error())
	}
	if len(entry.KeyGrants) > maxKeyGrants {
		return Binding{}, problem.Invalid("retrieval_bindings.key_grants", "Use at most 2000 explicit key names.")
	}
	if slices.ContainsFunc(binding.KeyGrants, func(name string) bool { return !promotion.ValidLabel(name) }) {
		return Binding{}, problem.Invalid("retrieval_bindings.key_grants", "Use nonempty exact project-local API-key names.")
	}
	return binding, nil
}

func Read(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]Binding, error) {
	stored, err := retrieval.List(ctx, q)
	if err != nil {
		return nil, err
	}
	providerNames, err := providers.ReadProviderNames(ctx, q)
	if err != nil {
		return nil, err
	}
	return promotion.TryMap(stored, func(binding retrieval.Binding) (Binding, error) {
		return exported(ctx, q, directory, providerNames, binding)
	})
}

func exported(ctx context.Context, q database.Queryer, directory promotion.Directory, providerNames map[string]string, binding retrieval.Binding) (Binding, error) {
	projectName, ok := directory.Name(binding.ProjectID)
	if !ok {
		return Binding{}, fmt.Errorf("retrieval binding %s belongs to an unknown project", binding.ID)
	}
	provider, ok := providerNames[binding.ProviderID]
	if !ok {
		return Binding{}, fmt.Errorf("retrieval binding %s targets an unknown provider", binding.ID)
	}
	keys, err := promotion.TryMap(binding.KeyGrants, func(id string) (string, error) {
		key, found, err := apikeys.ReadAPIKey(ctx, q, id)
		if err != nil {
			return "", err
		}
		if !found || key.Revoked || key.Expired || ptr.Value(key.ProjectID) != binding.ProjectID {
			return "", problem.Invalid("retrieval_bindings.key_grants", "Remove inactive API-key grants before exporting retrieval bindings.")
		}
		return key.Name, nil
	})
	if err != nil {
		return Binding{}, err
	}
	return Binding{
		Project:        projectName,
		Name:           binding.Name,
		Route:          binding.Route,
		TargetProvider: provider,
		Backend:        binding.Backend,
		Resource:       binding.Resource,
		Fields:         binding.Fields,
		KeyGrants:      keys,
		Enabled:        binding.Enabled,
	}, nil
}

func Render(bindings []Binding) (*[]contract.ConfigurationRetrievalBinding, error) {
	rendered, err := promotion.TryMap(slices.SortedFunc(slices.Values(bindings), func(a, b Binding) int { return cmp.Compare(key(a), key(b)) }), renderBinding)
	return promotion.Optional(rendered), err
}

func renderBinding(binding Binding) (contract.ConfigurationRetrievalBinding, error) {
	fields, err := promotion.Convert[contract.RetrievalBindingFields](binding.Fields)
	if err != nil {
		return contract.ConfigurationRetrievalBinding{}, err
	}
	return contract.ConfigurationRetrievalBinding{
		Project:         binding.Project,
		Name:            binding.Name,
		Route:           binding.Route,
		TargetProvider:  binding.TargetProvider,
		Backend:         contract.ConfigurationRetrievalBindingBackend(binding.Backend),
		BackendResource: binding.Resource,
		Fields:          fields,
		KeyGrants:       append([]string{}, slices.Sorted(slices.Values(binding.KeyGrants))...),
		Enabled:         binding.Enabled,
	}, nil
}

func stageOf(document contract.ConfigurationDocument, names promotion.Names, binding Binding) routeStage {
	index := slices.IndexFunc(document.Routes, func(route contract.ConfigurationRouteEntry) bool { return route.Slug == binding.Route })
	if index < 0 {
		return routeStage{}
	}
	if !stagesTarget(document.Routes[index], binding) {
		return routeStage{errorDetail: "The document must stage exactly one matching retrieval provider/resource target in the owning project."}
	}
	if slices.ContainsFunc(document.Providers, func(provider contract.ConfigurationProviderEntry) bool {
		return strings.EqualFold(provider.Name, binding.TargetProvider) && string(provider.Configuration.Kind) != retrieval.ProviderKind(binding.Backend)
	}) {
		return routeStage{errorDetail: "The target provider kind does not match the retrieval backend."}
	}
	return routeStage{staged: true, projectDeclared: names.Project(binding.Project)}
}

func stagesTarget(route contract.ConfigurationRouteEntry, binding Binding) bool {
	routeProject, scoped := promotion.Present(route.Project)
	if (route.Retired != nil && *route.Retired) || !scoped || !strings.EqualFold(routeProject, binding.Project) || !slices.Contains(route.Operations, "retrieval") {
		return false
	}
	matches := 0
	for _, target := range route.Targets {
		if _, shadow := promotion.Present(target.Shadow); !shadow && strings.EqualFold(target.Provider, binding.TargetProvider) && target.ProviderModel == binding.Resource {
			matches++
		}
	}
	return matches == 1
}

func key(binding Binding) string {
	return strings.ToLower(binding.Project) + "\x00" + strings.ToLower(binding.Name)
}

func entryKey(entry contract.ConfigurationRetrievalBinding) string {
	return key(Binding{Project: strings.TrimSpace(entry.Project), Name: strings.TrimSpace(entry.Name)})
}

func invalidIdentity() error {
	return problem.Invalid("retrieval_bindings", "Use unique project/name pairs with an explicit route, provider and native backend resource.")
}
