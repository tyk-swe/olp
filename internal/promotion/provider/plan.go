package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/connection"
)

type planning struct {
	bindings promotion.Bindings
	deps     Deps
}

func Claims(entries []Entry) []promotion.Claim {
	return slices.Concat(promotion.Map(entries, func(entry Entry) []promotion.Claim {
		return slices.Concat(networkClaims(entry), billingClaims(entry), slotClaims(entry))
	})...)
}

func Planner(entries []Entry, bindings promotion.Bindings, deps Deps) promotion.Planner {
	planner := planning{bindings: bindings, deps: deps}
	return promotion.Planner{
		Claims: Claims(entries),
		Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
			return planner.plan(ctx, q, directory, entries)
		},
	}
}

func (p planning) plan(ctx context.Context, q database.Queryer, directory promotion.Directory, entries []Entry) ([]promotion.Item, error) {
	destinations, err := readDestinations(ctx, q)
	if err != nil {
		return nil, err
	}
	items, err := promotion.TryMap(entries, func(entry Entry) ([]promotion.Item, error) {
		existing, found := destinations[strings.ToLower(entry.Name)]
		return p.planEntry(ctx, q, entry, existing, found, directory)
	})
	if err != nil {
		return nil, err
	}
	return slices.Compact(slices.SortedFunc(slices.Values(slices.Concat(items...)), compareItems)), nil
}

func (p planning) planEntry(ctx context.Context, q database.Queryer, entry Entry, existing destination, found bool, directory promotion.Directory) ([]promotion.Item, error) {
	configuration, plugin, err := p.prepare(ctx, q, entry)
	if err != nil {
		return nil, err
	}
	provider, err := providerItem(entry, configuration, existing, found)
	if err != nil {
		return nil, err
	}
	billing, err := p.billingItems(ctx, q, entry, existing)
	if err != nil {
		return nil, err
	}
	slots, err := p.slotItems(ctx, q, entry, existing)
	if err != nil {
		return nil, err
	}
	var items []promotion.Item
	if unknownProject(entry, directory) {
		items = append(items, promotion.Blocker(contract.ConfigurationPlanItemKindProvider, entry.Name, "project_unknown"))
	}
	items = append(items, plugin...)
	items = append(items, provider)
	items = append(items, networkItems(entry, existing, p.bindings)...)
	items = append(items, billing...)
	items = append(items, slots...)
	return items, nil
}

func unknownProject(entry Entry, directory promotion.Directory) bool {
	if entry.Project == nil || entry.projectDeclared {
		return false
	}
	_, known := directory.ID(*entry.Project)
	return !known
}

func providerItem(entry Entry, configuration connection.Configuration, existing destination, found bool) (promotion.Item, error) {
	kind := contract.ConfigurationPlanItemKindProvider
	switch {
	case !found:
		return promotion.Item{Kind: kind, Key: entry.Name, Action: contract.ConfigurationPlanItemActionCreate, Detail: "draft"}, nil
	case existing.kind != entry.Configuration.Kind:
		return promotion.Conflict(kind, entry.Name, "provider_kind_changed"), nil
	case lower(existing.project) != lower(entry.Project):
		return promotion.Conflict(kind, entry.Name, "provider_project_mismatch"), nil
	}
	same, err := unchanged(entry, configuration, existing.draft)
	if err != nil {
		return promotion.Item{}, err
	}
	if same {
		return promotion.Item{Kind: kind, Key: entry.Name, Action: contract.ConfigurationPlanItemActionNoop}, nil
	}
	return promotion.Item{Kind: kind, Key: entry.Name, Action: contract.ConfigurationPlanItemActionReplace, Detail: "draft"}, nil
}

func unchanged(entry Entry, configuration connection.Configuration, current Entry) (bool, error) {
	named := promotion.Map(entry.Models, func(model providers.DraftModel) string { return model.UpstreamModel })
	kept := slices.DeleteFunc(slices.Clone(current.Models), func(model providers.DraftModel) bool {
		return !slices.Contains(named, model.UpstreamModel) && !model.Enabled && len(model.Capabilities) == 0
	})
	desired, err := encoded(withParts(entry, configuration, entry.Models))
	if err != nil {
		return false, err
	}
	stored, err := encoded(withParts(current, current.Configuration, kept))
	if err != nil {
		return false, err
	}
	return bytes.Equal(desired, stored), nil
}

func withParts(entry Entry, configuration connection.Configuration, models []providers.DraftModel) Entry {
	return Entry{
		Name:            entry.Name,
		Project:         entry.Project,
		Configuration:   configuration,
		Models:          models,
		Slots:           entry.Slots,
		Network:         entry.Network,
		Billing:         entry.Billing,
		projectDeclared: entry.projectDeclared,
	}
}

func encoded(entry Entry) ([]byte, error) {
	rendered, err := render(entry)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rendered)
}

func (p planning) slotItems(ctx context.Context, q database.Queryer, entry Entry, existing destination) ([]promotion.Item, error) {
	return promotion.TryMap(slices.DeleteFunc(slices.Clone(entry.Slots), func(slot Slot) bool { return !referenced(slot) }), func(slot Slot) (promotion.Item, error) {
		return p.slotItem(ctx, q, entry, slot, existing.slots[slot.Name])
	})
}

func (p planning) slotItem(ctx context.Context, q database.Queryer, entry Entry, slot Slot, current storedSlot) (promotion.Item, error) {
	kind := contract.ConfigurationPlanItemKindCredential
	ref := SlotRef(entry.Name, slot.Name)
	if credential, supplied := p.bindings[ref]; supplied {
		same, err := p.deps.Drafts.Matches(ctx, q, current.credentialID, credential)
		if err != nil {
			return promotion.Item{}, err
		}
		if same {
			return promotion.Item{Kind: kind, Key: string(ref), Action: contract.ConfigurationPlanItemActionReuse}, nil
		}
		return promotion.Item{Kind: kind, Key: string(ref), Action: contract.ConfigurationPlanItemActionBind}, nil
	}
	if current.credentialID != nil && entry.Configuration.Authenticates(current.pluginDigest, current.profileID) {
		return promotion.Item{Kind: kind, Key: string(ref), Action: contract.ConfigurationPlanItemActionReuse}, nil
	}
	if _, grant := slot.Credential.(Grant); grant {
		return promotion.Item{Kind: kind, Key: string(ref), Action: contract.ConfigurationPlanItemActionEnroll, Detail: "grant_enrollment_required"}, nil
	}
	return promotion.Blocker(kind, string(ref), "secret_binding_required"), nil
}

func compareItems(a, b promotion.Item) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Key, b.Key), cmp.Compare(a.Action, b.Action), cmp.Compare(a.Detail, b.Detail))
}

func lower(value *string) string {
	if value == nil {
		return ""
	}
	return strings.ToLower(*value)
}

func Refusal(err error) (string, bool) {
	problem, ok := errors.AsType[*problem.Problem](err)
	if !ok {
		return "", false
	}
	switch problem.Code {
	case plugins.CodeNotInstalled, plugins.CodeNotApproved:
		return problem.Code, true
	}
	return "", false
}

func (p planning) prepare(ctx context.Context, q database.Queryer, entry Entry) (connection.Configuration, []promotion.Item, error) {
	prepared, err := p.deps.Drafts.Prepare(ctx, q, entry.Configuration)
	if code, refused := Refusal(err); refused {
		return entry.Configuration, []promotion.Item{promotion.Blocker(contract.ConfigurationPlanItemKindPlugin, entry.Configuration.ProfileRevision, code)}, nil
	}
	if err != nil {
		return connection.Configuration{}, nil, err
	}
	return prepared.Document(), nil, nil
}
