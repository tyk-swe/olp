package routing

import (
	"reflect"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
)

// pinnedCurrent reuses templates from an already-validated installed release
// only when a retained resource names that exact published provider, route,
// target and credential slot. Historical or drifted revisions still require
// the resource resolver's full reconstruction and validation path.
func (s *Snapshot) pinnedCurrent(route Route, provider Provider, target Target, slot Slot, keyID, surface, mode string) (*Snapshot, Slot, bool) {
	if s == nil {
		return nil, Slot{}, false
	}
	currentRoute, ok := s.Routes[route.Slug]
	if !ok || currentRoute.ID != route.ID || currentRoute.RevisionID != route.RevisionID {
		return nil, Slot{}, false
	}
	currentProvider, ok := s.Providers[provider.ID]
	if !ok || currentProvider.RevisionID != provider.RevisionID || currentProvider.Kind != provider.Kind || !currentProvider.Enabled ||
		!currentProvider.Supports(target.ProviderModel, "generation", surface, mode) {
		return nil, Slot{}, false
	}
	var matched *Target
	for _, candidate := range currentRoute.Targets {
		if candidate.ID == target.ID && reflect.DeepEqual(cloneTarget(candidate), cloneTarget(target)) && candidate.ProviderID == provider.ID && candidate.ProviderModel == target.ProviderModel {
			matched = &candidate
			break
		}
	}
	if matched == nil {
		return nil, Slot{}, false
	}
	var selected Slot
	matchedSlot := false
	for _, candidate := range currentProvider.Slots {
		if candidate.ID == slot.ID && reflect.DeepEqual(cloneSlot(candidate), cloneSlot(slot)) && candidate.Allows(target.ProviderModel, route.Slug, keyID) {
			selected, matchedSlot = candidate, true
			break
		}
	}
	if !matchedSlot {
		return nil, Slot{}, false
	}
	templates := s.contracts.interactions[route.Slug]
	if currentRoute.Fidelity.Strict() && templates[target.ID] == nil {
		return nil, Slot{}, false
	}
	currentRoute.Targets = []Target{*matched}
	currentProvider.Slots = []Slot{selected}
	interactions := map[string]map[string]*interaction.Template{}
	if templates != nil {
		interactions[route.Slug] = map[string]*interaction.Template{target.ID: templates[target.ID]}
	}
	retained := &Snapshot{
		Generation: s.Generation, Providers: map[string]Provider{provider.ID: currentProvider},
		Routes: map[string]Route{route.Slug: currentRoute}, InstallationPolicy: s.InstallationPolicy,
		InstallationHealthPolicy: s.InstallationHealthPolicy,
		KeyPolicies:              s.KeyPolicies, Guardrails: s.Guardrails,
		contracts: compiledContracts{interactions: interactions},
		artifacts: compiledArtifacts{guardrailIndex: s.artifacts.guardrailIndex, guardrailEngines: s.artifacts.guardrailEngines},
	}
	return retained, selected, true
}
