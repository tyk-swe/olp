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

type compiledDefinitions struct {
	byID        map[string]compiledDefinition
	credentials []CredentialRef
	plugins     []string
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
	defs, err := compileDefinitions(r.Definitions)
	if err != nil {
		return nil, err
	}
	policies, err := compilePolicies(r.Policies, r.Definitions, defs.byID)
	if err != nil {
		return nil, err
	}
	index := &Index{
		scopes:        map[scopeID][]compiledEntry{},
		keys:          map[string]*keyEntries{},
		keyProjects:   map[string]string{},
		organizations: maps.Clone(r.ProjectOrganizations),
		policies:      policies,
		credentials:   defs.credentials,
		plugins:       defs.plugins,
	}
	if err := index.indexAttachments(r.Attachments, r.Policies, r.ProjectOrganizations); err != nil {
		return nil, err
	}
	return index, nil
}

func compileDefinitions(raw map[string]Revision) (compiledDefinitions, error) {
	byID := make(map[string]compiledDefinition, len(raw))
	pluginModules := map[string]bool{}
	var credentials []CredentialRef
	var plugins []string
	for id, d := range raw {
		if id != d.ID || !guardrail.ValidIdentifier(id) || !guardrail.ValidIdentifier(d.GuardrailID) || !guardrail.ValidIdentifier(d.ProjectID) {
			return compiledDefinitions{}, errors.New("invalid guardrail identity")
		}
		def, spec, err := compileDefinition(d)
		if err != nil {
			return compiledDefinitions{}, err
		}
		byID[id] = def
		for _, credID := range spec.References().IDs() {
			credentials = append(credentials, CredentialRef{ProjectID: d.ProjectID, ID: credID})
		}
		if plugin, ok := spec.(PluginSpec); ok {
			if !pluginModules[plugin.Version] {
				plugins = append(plugins, plugin.Version)
				pluginModules[plugin.Version] = true
			}
			if len(pluginModules) > 16 {
				return compiledDefinitions{}, errors.New("at most 16 guardrail plugin modules can be pinned")
			}
		}
	}
	return compiledDefinitions{byID: byID, credentials: credentials, plugins: plugins}, nil
}

func compilePolicies(rawPolicies map[string]PolicyRevision, rawDefs map[string]Revision, compiled map[string]compiledDefinition) (map[string]*Engine, error) {
	policies := make(map[string]*Engine, len(rawPolicies))
	for id, p := range rawPolicies {
		if id != p.ID || !guardrail.ValidIdentifier(id) || !guardrail.ValidIdentifier(p.ProjectID) || len(p.Entries) > guardrail.MaxEntries {
			return nil, errors.New("invalid guardrail policy")
		}
		for _, e := range p.Entries {
			d, ok := rawDefs[e.RevisionID]
			if !ok || d.ProjectID != p.ProjectID {
				return nil, errors.New("guardrail policy crosses a project boundary")
			}
		}
		engine, err := compile(p.Entries, rawDefs, compiled)
		if err != nil {
			return nil, err
		}
		policies[id] = engine
	}
	return policies, nil
}

func (i *Index) indexAttachments(attachments []Attachment, policies map[string]PolicyRevision, projectOrgs map[string]string) error {
	seen := map[string]bool{}
	for _, a := range slices.SortedFunc(slices.Values(attachments), compareAttachments) {
		if !guardrail.ValidIdentifier(a.ID) || seen[a.ID] || a.Order < 0 {
			return errors.New("invalid guardrail attachment")
		}
		seen[a.ID] = true
		p, ok := policies[a.PolicyRevisionID]
		if !ok {
			return errors.New("guardrail attachment has no policy revision")
		}
		if err := validateAttachmentScope(a, p, projectOrgs); err != nil {
			return err
		}
		if a.Scope == guardrail.KeyScope {
			if project, exists := i.keyProjects[a.ScopeID]; exists && project != p.ProjectID {
				return errors.New("guardrail attachment crosses request project")
			}
			i.keyProjects[a.ScopeID] = p.ProjectID
		}
		if policy := i.policies[p.ID]; policy != nil {
			i.attach(a, Placement{a.Scope, a.ScopeID, p.ProjectID, p.PolicyID, p.ID}, policy.entries)
		}
	}
	return nil
}

func validateAttachmentScope(a Attachment, p PolicyRevision, projectOrgs map[string]string) error {
	switch a.Scope {
	case guardrail.InstallationScope:
		if a.ScopeID != InstallationProject {
			return errors.New("invalid installation attachment")
		}
	case guardrail.OrganizationScope:
		if projectOrgs[p.ProjectID] != a.ScopeID {
			return errors.New("organization attachment crosses a project boundary")
		}
	case guardrail.ProjectScope:
		if a.ScopeID != p.ProjectID {
			return errors.New("project attachment crosses a project boundary")
		}
	case guardrail.RouteScope, guardrail.ToolsetScope, guardrail.KeyScope:
		if !guardrail.ValidIdentifier(a.ScopeID) {
			return errors.New("invalid attachment scope identity")
		}
	default:
		return errors.New("invalid guardrail attachment scope")
	}
	return nil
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
