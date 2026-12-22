package provider

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/connection"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/billing/imports"
)

type destination struct {
	id        string
	kind      connectors.Kind
	project   *string
	network   *string
	billing   *imports.Config
	slots     map[string]storedSlot
	draft     Entry
	published *Entry
}

type storedSlot struct {
	id             string
	credentialID   *string
	pluginDigest   string
	profileID      string
	allowedAPIKeys []string
}

func Read(ctx context.Context, q database.Queryer) ([]Entry, error) {
	destinations, err := readDestinations(ctx, q)
	if err != nil {
		return nil, err
	}
	entries := make([]Entry, 0, len(destinations))
	for _, existing := range destinations {
		if existing.published != nil {
			entries = append(entries, *existing.published)
		} else {
			entries = append(entries, existing.draft)
		}
	}
	return entries, nil
}

func readDestinations(ctx context.Context, q database.Queryer) (map[string]destination, error) {
	rows, err := providers.ReadProviderSnapshots(ctx, q)
	if err != nil {
		return nil, err
	}
	models, err := providers.ReadModelSnapshots(ctx, q)
	if err != nil {
		return nil, err
	}
	slots, err := providers.ReadSlotSnapshots(ctx, q)
	if err != nil {
		return nil, err
	}
	billing, err := imports.ReadAll(ctx, q)
	if err != nil {
		return nil, err
	}
	modelsByProvider := make(map[string][]providers.ModelSnapshot, len(rows))
	for _, model := range models {
		modelsByProvider[model.ProviderID] = append(modelsByProvider[model.ProviderID], model)
	}
	slotsByProvider := make(map[string][]providers.SlotSnapshot, len(rows))
	for _, slot := range slots {
		slotsByProvider[slot.ProviderID] = append(slotsByProvider[slot.ProviderID], slot)
	}
	destinations := make(map[string]destination, len(rows))
	for _, row := range rows {
		existing, err := readDestination(row, billing, modelsByProvider[row.ID], slotsByProvider[row.ID])
		if err != nil {
			return nil, err
		}
		destinations[strings.ToLower(row.Name)] = existing
	}
	return destinations, nil
}

func readDestination(row providers.ProviderSnapshot, billing map[string]imports.Config, models []providers.ModelSnapshot, slots []providers.SlotSnapshot) (destination, error) {
	imported := importOf(billing, row.ID)
	var configuration connection.Configuration
	if err := json.Unmarshal(row.Configuration, &configuration); err != nil {
		return destination{}, err
	}
	stored, err := promotion.TryMap(slots, func(slot providers.SlotSnapshot) (storedPair, error) {
		return parseSlotRow(slot, configuration.Grant())
	})
	if err != nil {
		return destination{}, err
	}
	draft, err := draftEntry(row, configuration, models, stored, storedBilling(imported))
	if err != nil {
		return destination{}, err
	}
	published, err := publishedEntry(row, slots, storedBilling(imported))
	if err != nil {
		return destination{}, err
	}
	return destination{
		id:        row.ID,
		kind:      connectors.Kind(row.Kind),
		project:   row.Project,
		network:   row.Network,
		billing:   imported,
		slots:     storedSlots(stored),
		draft:     draft,
		published: published,
	}, nil
}

func importOf(billing map[string]imports.Config, providerID string) *imports.Config {
	config, found := billing[providerID]
	if !found {
		return nil
	}
	return &config
}

func draftEntry(row providers.ProviderSnapshot, configuration connection.Configuration, models []providers.ModelSnapshot, slots []storedPair, imported *Billing) (Entry, error) {
	draftModels, err := promotion.TryMap(models, func(model providers.ModelSnapshot) (providers.DraftModel, error) {
		var capabilities []connection.Capability
		if err := json.Unmarshal(model.Capabilities, &capabilities); err != nil {
			return providers.DraftModel{}, err
		}
		return providers.DraftModel{UpstreamModel: model.UpstreamModel, DisplayName: model.DisplayName, Enabled: model.Enabled, Capabilities: ptr.NonNil(capabilities)}, nil
	})
	if err != nil {
		return Entry{}, err
	}
	return Entry{
		Name:          row.Name,
		Project:       row.Project,
		Configuration: configuration.WithNetworkCredential(""),
		Models:        draftModels,
		Slots:         promotion.Map(slots, func(pair storedPair) Slot { return pair.slot }),
		Network:       storedNetwork(configuration),
		Billing:       imported,
	}, nil
}

type storedPair struct {
	name  string
	slot  Slot
	state storedSlot
}

func parseSlotRow(row providers.SlotSnapshot, grant bool) (storedPair, error) {
	var restrictions providers.SlotRestrictions
	if err := json.Unmarshal(row.Restrictions, &restrictions); err != nil {
		return storedPair{}, err
	}
	var limits routing.Limits
	if err := json.Unmarshal(row.Limits, &limits); err != nil {
		return storedPair{}, err
	}
	return storedPair{name: row.Name, slot: Slot{
		Name:          row.Name,
		Default:       row.Default,
		Position:      row.Position,
		Enabled:       row.Enabled,
		Priority:      row.Priority,
		Weight:        row.Weight,
		AllowedModels: ptr.NonNil(restrictions.AllowedModels),
		AllowedRoutes: ptr.NonNil(restrictions.AllowedRoutes),
		Limits:        limits,
		Credential:    storedCredential(grant, row.CredentialID != nil),
	}, state: storedSlot{id: row.ID, credentialID: row.Usable, pluginDigest: row.PluginDigest, profileID: row.ProfileID, allowedAPIKeys: ptr.NonNil(restrictions.AllowedAPIKeys)}}, nil
}

func storedSlots(pairs []storedPair) map[string]storedSlot {
	return promotion.Associate(pairs, func(pair storedPair) (string, storedSlot) { return strings.TrimSpace(pair.name), pair.state })
}

func storedCredential(grant, stored bool) SlotCredential {
	if grant {
		return Grant{}
	}
	if stored {
		return Bound{}
	}
	return Unbound{}
}
