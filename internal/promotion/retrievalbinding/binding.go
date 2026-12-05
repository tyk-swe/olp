package retrievalbinding

import (
	"cmp"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/management/contract"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/retrieval"
	"github.com/tyk-swe/olp/internal/retrieval/identity"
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

type Desired struct {
	Bindings []Binding
	stages   map[string]stage
}

func Parse(document contract.ConfigurationDocument, names promotion.Names) (Desired, error) {
	entries := ptr.Value(document.RetrievalBindings)
	if len(entries) > maxBindings {
		return Desired{}, problem.Invalid("retrieval_bindings", "Declare at most 512 retrieval bindings.")
	}
	first := promotion.FirstIndex(entries, entryKey)
	bindings, err := promotion.TryMapIndex(entries, func(i int, entry contract.ConfigurationRetrievalBinding) (Binding, error) {
		return parseEntry(entry, first[entryKey(entry)] != i)
	})
	if err != nil {
		return Desired{}, err
	}
	sorted := slices.SortedFunc(slices.Values(bindings), func(a, b Binding) int { return cmp.Compare(key(a), key(b)) })
	return Desired{
		Bindings: sorted,
		stages: promotion.Associate(sorted, func(binding Binding) (string, stage) {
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
	if !promotion.ValidLabel(binding.Project) || !promotion.ValidLabel(binding.Name) || !promotion.ValidLabel(binding.TargetProvider) || binding.Route == "" || len(binding.Route) > 128 || duplicate || !identity.ValidResource(binding.Backend, binding.Resource) {
		return Binding{}, invalidIdentity()
	}
	if err := retrieval.ValidateFields(binding.Backend, binding.Fields); err != nil {
		return Binding{}, problem.Invalid("retrieval_bindings.fields", err.Error())
	}
	if len(entry.KeyGrants) > maxKeyGrants {
		return Binding{}, problem.Invalid("retrieval_bindings.key_grants", "Use at most 2000 explicit key names.")
	}
	if !slices.ContainsFunc(binding.KeyGrants, func(name string) bool { return !promotion.ValidLabel(name) }) {
		return binding, nil
	}
	return Binding{}, problem.Invalid("retrieval_bindings.key_grants", "Use nonempty exact project-local API-key names.")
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

func key(binding Binding) string {
	return strings.ToLower(binding.Project) + "\x00" + strings.ToLower(binding.Name)
}

func entryKey(entry contract.ConfigurationRetrievalBinding) string {
	return key(Binding{Project: strings.TrimSpace(entry.Project), Name: strings.TrimSpace(entry.Name)})
}

func invalidIdentity() error {
	return problem.Invalid("retrieval_bindings", "Use unique project/name pairs with an explicit route, provider and native backend resource.")
}
