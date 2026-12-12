package guardrails

import (
	"errors"
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
)

type scopeID struct {
	scope guardrail.Scope
	id    string
}

type CredentialRef struct{ ProjectID, ID string }

type Index struct {
	scopes        map[scopeID][]compiledEntry
	keys          map[string]*keyEntries
	keyProjects   map[string]string
	organizations map[string]string
	policies      map[string]*Engine
	credentials   []CredentialRef
	plugins       []string
}

func (i *Index) Dependencies() ([]CredentialRef, []string) {
	if i == nil {
		return nil, nil
	}
	return slices.Clone(i.credentials), slices.Clone(i.plugins)
}

func (r *Registry) Compile() (*Index, error) {
	if r == nil {
		return nil, nil
	}
	if len(r.Definitions) > 10000 || len(r.Policies) > 10000 || len(r.Attachments) > 10000 {
		return nil, errors.New("guardrail registry exceeds publication bounds")
	}
	if r.WindowBytes != 0 && (r.WindowBytes < 1 || r.WindowBytes > MaxWindowBytes) {
		return nil, errors.New("invalid guardrail stream window")
	}
	index := &Index{
		scopes: map[scopeID][]compiledEntry{}, keys: map[string]*keyEntries{}, keyProjects: map[string]string{},
		organizations: maps.Clone(r.ProjectOrganizations), policies: map[string]*Engine{},
	}
	definitions := make(map[string]compiledDefinition, len(r.Definitions))
	pluginModules := map[string]bool{}
	for id, d := range r.Definitions {
		if id != d.ID || !guardrail.ValidIdentifier(id) || !guardrail.ValidIdentifier(d.GuardrailID) || !guardrail.ValidIdentifier(d.ProjectID) {
			return nil, errors.New("invalid guardrail identity")
		}
		def, spec, err := compileDefinition(d)
		if err != nil {
			return nil, err
		}
		definitions[id] = def
		for _, id := range spec.References().IDs() {
			index.credentials = append(index.credentials, CredentialRef{ProjectID: d.ProjectID, ID: id})
		}
		if plugin, ok := spec.(PluginSpec); ok {
			if !pluginModules[plugin.Version] {
				index.plugins = append(index.plugins, plugin.Version)
			}
			pluginModules[plugin.Version] = true
			if len(pluginModules) > 16 {
				return nil, errors.New("at most 16 guardrail plugin modules can be pinned")
			}
		}
	}
	for id, p := range r.Policies {
		if id != p.ID || !guardrail.ValidIdentifier(id) || !guardrail.ValidIdentifier(p.ProjectID) || len(p.Entries) > guardrail.MaxEntries {
			return nil, errors.New("invalid guardrail policy")
		}
		for _, e := range p.Entries {
			d, ok := r.Definitions[e.RevisionID]
			if !ok || d.ProjectID != p.ProjectID {
				return nil, errors.New("guardrail policy crosses a project boundary")
			}
		}
		engine, err := compile(p.Entries, r.Definitions, definitions)
		if err != nil {
			return nil, err
		}
		index.policies[id] = engine
	}
	seen := map[string]bool{}
	for _, a := range slices.SortedFunc(slices.Values(r.Attachments), compareAttachments) {
		if !guardrail.ValidIdentifier(a.ID) || seen[a.ID] || a.Order < 0 {
			return nil, errors.New("invalid guardrail attachment")
		}
		seen[a.ID] = true
		p, ok := r.Policies[a.PolicyRevisionID]
		if !ok {
			return nil, errors.New("guardrail attachment has no policy revision")
		}
		switch a.Scope {
		case guardrail.InstallationScope:
			if a.ScopeID != InstallationProject {
				return nil, errors.New("invalid installation attachment")
			}
		case guardrail.OrganizationScope:
			if r.ProjectOrganizations[p.ProjectID] != a.ScopeID {
				return nil, errors.New("organization attachment crosses a project boundary")
			}
		case guardrail.ProjectScope:
			if a.ScopeID != p.ProjectID {
				return nil, errors.New("project attachment crosses a project boundary")
			}
		case guardrail.RouteScope, guardrail.ToolsetScope, guardrail.KeyScope:
			if !guardrail.ValidIdentifier(a.ScopeID) {
				return nil, errors.New("invalid attachment scope identity")
			}
		default:
			return nil, errors.New("invalid guardrail attachment scope")
		}
		if a.Scope == guardrail.KeyScope {
			if project, exists := index.keyProjects[a.ScopeID]; exists && project != p.ProjectID {
				return nil, errors.New("guardrail attachment crosses request project")
			}
			index.keyProjects[a.ScopeID] = p.ProjectID
		}
		if policy := index.policies[p.ID]; policy != nil {
			index.attach(a, Placement{a.Scope, a.ScopeID, p.ProjectID, p.PolicyID, p.ID}, policy.entries)
		}
	}
	return index, nil
}

type keyEntries struct {
	entries map[string][]compiledEntry
	largest int
}

func (i *Index) attach(a Attachment, placement Placement, entries []compiledEntry) {
	if a.Scope == guardrail.KeyScope {
		if i.keys[placement.ProjectID] == nil {
			i.keys[placement.ProjectID] = &keyEntries{entries: map[string][]compiledEntry{}}
		}
		keys := i.keys[placement.ProjectID]
		keys.entries[a.ScopeID] = place(keys.entries[a.ScopeID], entries, placement)
		keys.largest = max(keys.largest, len(keys.entries[a.ScopeID]))
		return
	}
	scope := scopeID{a.Scope, a.ScopeID}
	i.scopes[scope] = place(i.scopes[scope], entries, placement)
}

func place(existing, entries []compiledEntry, origin Placement) []compiledEntry {
	return slices.AppendSeq(existing, func(yield func(compiledEntry) bool) {
		for _, entry := range entries {
			if !yield(compiledEntry{origin, entry.entry, entry.definition, entry.kind, entry.detector}) {
				return
			}
		}
	})
}

func (i *Index) Entries(b Boundary) ([]Entry, error) {
	engines, err := i.Engines(b)
	if err != nil {
		return nil, err
	}
	return engines.ForKey(b.KeyID).entriesList(), nil
}

func (i *Index) Policy(id string) (*Engine, bool) {
	if i == nil {
		return nil, false
	}
	engine, ok := i.policies[id]
	if engine == nil {
		return nil, ok
	}
	return new(*engine), ok
}

type Engines struct {
	common []compiledEntry
	keys   map[string][]compiledEntry
}

func (i *Index) Engines(b Boundary) (Engines, error) {
	if i == nil {
		return Engines{}, nil
	}
	if project, ok := i.keyProjects[b.KeyID]; ok && project != b.ProjectID {
		return Engines{}, errors.New("guardrail attachment crosses request project")
	}
	common := slices.Concat(i.scopes[scopeID{guardrail.InstallationScope, InstallationProject}],
		i.scopes[scopeID{guardrail.OrganizationScope, i.organizations[b.ProjectID]}],
		i.scopes[scopeID{guardrail.ProjectScope, b.ProjectID}],
		i.scopes[scopeID{guardrail.RouteScope, b.RouteID}],
		i.scopes[scopeID{guardrail.ToolsetScope, b.ToolsetID}])
	for _, r := range common {
		if r.placement.Scope != guardrail.InstallationScope && r.placement.Scope != guardrail.OrganizationScope && r.placement.ProjectID != b.ProjectID {
			return Engines{}, errors.New("guardrail attachment crosses request project")
		}
	}
	keys := i.keys[b.ProjectID]
	if keys == nil {
		keys = &keyEntries{}
	}
	if len(common)+keys.largest > guardrail.MaxEntries {
		return Engines{}, errors.New("effective guardrails exceed entry bound")
	}
	return Engines{common, keys.entries}, nil
}

func (e Engines) ForKey(key string) *Engine {
	keyed := e.keys[key]
	if len(e.common)+len(keyed) == 0 {
		return nil
	}
	return &Engine{entries: e.common, keyed: keyed}
}

func (e Engines) Empty() bool { return len(e.common) == 0 && len(e.keys) == 0 }

func (e Engines) ValidateRoute(strict bool, deadline int64) error {
	if err := e.ForKey("").ValidateRoute(strict, deadline); err != nil {
		return err
	}
	for _, entries := range e.keys {
		if err := (&Engine{entries: entries}).ValidateRoute(strict, deadline); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) entriesList() []Entry {
	if e == nil {
		return nil
	}
	return slices.Collect(func(yield func(Entry) bool) {
		for r := range e.all {
			if !yield(r.entry) {
				return
			}
		}
	})
}
