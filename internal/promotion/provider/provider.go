package provider

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/connection"
)

const (
	maxRef       = 200
	maxProviders = 500
	maxModels    = 10000
)

type Deps struct {
	Egress *egress.Policy
	promotion.Vault
	Drafts *providers.Drafts
}

type Entry struct {
	Name            string
	Project         *string
	Configuration   connection.Configuration
	Models          []providers.DraftModel
	Slots           []Slot
	Network         bool
	Billing         *Billing
	projectDeclared bool
}

func Parse(entry contract.ConfigurationProviderEntry, names promotion.Names, deps Deps) (Entry, error) {
	parsed, err := parse(entry, "", names, deps.Egress)
	if err != nil {
		return Entry{}, err
	}
	return parsed, distinctRefs([]Entry{parsed}, func(int) path { return "" })
}

func ParseAll(entries []contract.ConfigurationProviderEntry, names promotion.Names, deps Deps) ([]Entry, error) {
	if len(entries) > maxProviders {
		return nil, problem.Invalid("providers", "Declare at most "+strconv.Itoa(maxProviders)+" providers.")
	}
	seen := make(map[string]struct{}, len(entries))
	parsed := make([]Entry, len(entries))
	totalModels := 0
	for i, entry := range entries {
		at := path("providers").index(i)
		k := strings.ToLower(entry.Name)
		if _, dup := seen[k]; dup {
			return nil, problem.Invalid(at.field("name"), "Provider names must be unique.")
		}
		seen[k] = struct{}{}
		item, err := parse(entry, at, names, deps.Egress)
		if err != nil {
			return nil, err
		}
		totalModels += len(item.Models)
		parsed[i] = item
	}
	if totalModels > maxModels {
		return nil, problem.Invalid("providers.models", "Declare at most "+strconv.Itoa(maxModels)+" models in total.")
	}
	return parsed, distinctRefs(parsed, path("providers").index)
}

func parse(entry contract.ConfigurationProviderEntry, at path, names promotion.Names, policy *egress.Policy) (Entry, error) {
	if err := problem.ValidateText(at.field("name"), entry.Name, 100); err != nil {
		return Entry{}, err
	}
	project, declared := promotion.Present(entry.Project)
	if err := validProject(project, declared, at); err != nil {
		return Entry{}, err
	}
	configuration, err := portableConfiguration(entry.Configuration, at)
	if err != nil {
		return Entry{}, err
	}
	network, err := parseNetwork(entry, configuration, at)
	if err != nil {
		return Entry{}, err
	}
	billing, err := parseBilling(entry, configuration.Kind, at)
	if err != nil {
		return Entry{}, err
	}
	validated, err := connection.ValidateUnpinned(policy, configuration)
	if err != nil {
		return Entry{}, err
	}
	models, err := parseModels(entry.Models, at)
	if err != nil {
		return Entry{}, err
	}
	slots, err := parseSlots(entry, validated, at)
	if err != nil {
		return Entry{}, err
	}
	var projectPtr *string
	if declared {
		projectPtr = &project
	}
	return Entry{
		Name:            entry.Name,
		Project:         projectPtr,
		Configuration:   validated,
		Models:          models,
		Slots:           slots,
		Network:         network,
		Billing:         billing,
		projectDeclared: declared && names.Project(project),
	}, nil
}

func validProject(project string, declared bool, at path) error {
	if !declared {
		return nil
	}
	return problem.ValidateText(at.field("project"), project, 100)
}

func parseModels(models []contract.ConfigurationModelEntry, at path) ([]providers.DraftModel, error) {
	seen := make(map[string]struct{}, len(models))
	out := make([]providers.DraftModel, len(models))
	for j, model := range models {
		field := at.at("models", j)
		if err := connection.ValidModelName(field.field("upstream_model"), model.UpstreamModel); err != nil {
			return nil, err
		}
		if _, dup := seen[model.UpstreamModel]; dup {
			return nil, problem.Invalid(field.field("upstream_model"), "Model names must be unique per provider.")
		}
		seen[model.UpstreamModel] = struct{}{}
		display := cmp.Or(model.DisplayName, model.UpstreamModel)
		if err := connection.ValidModelName(field.field("display_name"), display); err != nil {
			return nil, err
		}
		capabilities, err := promotion.Convert[[]connection.Capability](model.Capabilities)
		if err != nil {
			return nil, err
		}
		if _, err := connection.ValidCapabilities(capabilities); err != nil {
			return nil, err
		}
		out[j] = providers.DraftModel{UpstreamModel: model.UpstreamModel, DisplayName: display, Enabled: model.Enabled, Capabilities: ptr.NonNil(capabilities)}
	}
	return out, nil
}

func distinctRefs(entries []Entry, root func(int) path) error {
	seen := make(map[promotion.Ref]struct{})
	check := func(ref promotion.Ref, field, message string) error {
		if _, dup := seen[ref]; dup {
			return problem.Invalid(field, message)
		}
		seen[ref] = struct{}{}
		return nil
	}
	for i, entry := range entries {
		at := root(i)
		if entry.Network {
			if err := check(NetworkRef(entry.Name), at.field("network_credential_ref"), "Credential references must be distinct."); err != nil {
				return err
			}
		}
		if entry.Billing != nil {
			if err := check(billingRef(entry.Name), at.field("billing_import.credential_ref"), "Credential references must be distinct."); err != nil {
				return err
			}
		}
		for j, slot := range entry.Slots {
			if referenced(slot) {
				if err := check(SlotRef(entry.Name, slot.Name), at.at("slots", j).field("credential_ref"), "Credential references must be unique."); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func Render(entries []Entry) ([]contract.ConfigurationProviderEntry, error) {
	sorted := slices.SortedFunc(slices.Values(entries), func(a, b Entry) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.Name, b.Name))
	})
	return promotion.TryMap(sorted, render)
}

func render(entry Entry) (contract.ConfigurationProviderEntry, error) {
	configuration, err := promotion.Convert[contract.ProviderConfiguration](entry.Configuration.Normalized())
	if err != nil {
		return contract.ConfigurationProviderEntry{}, err
	}
	models, err := promotion.Convert[[]contract.ConfigurationModelEntry](normalizeModels(entry.Models))
	if err != nil {
		return contract.ConfigurationProviderEntry{}, err
	}
	slots, err := renderSlots(entry)
	if err != nil {
		return contract.ConfigurationProviderEntry{}, err
	}
	billing, err := renderBilling(entry)
	if err != nil {
		return contract.ConfigurationProviderEntry{}, err
	}
	return contract.ConfigurationProviderEntry{
		BillingImport:        billing,
		Configuration:        configuration,
		Models:               ptr.NonNil(models),
		Name:                 entry.Name,
		NetworkCredentialRef: renderNetwork(entry),
		Project:              httpkit.Nullable(entry.Project),
		Slots:                slots,
	}, nil
}

func normalizeModels(models []providers.DraftModel) []providers.DraftModel {
	normalized := promotion.Map(models, func(model providers.DraftModel) providers.DraftModel {
		return providers.DraftModel{UpstreamModel: model.UpstreamModel, DisplayName: cmp.Or(model.DisplayName, model.UpstreamModel), Enabled: model.Enabled, Capabilities: normalizeCapabilities(model.Capabilities)}
	})
	return slices.SortedFunc(slices.Values(normalized), func(a, b providers.DraftModel) int { return cmp.Compare(a.UpstreamModel, b.UpstreamModel) })
}

func normalizeCapabilities(capabilities []connection.Capability) []connection.Capability {
	return ptr.NonNil(slices.SortedFunc(slices.Values(capabilities), func(a, b connection.Capability) int {
		return cmp.Compare(a.Operation+"/"+a.Surface+"/"+a.Mode, b.Operation+"/"+b.Surface+"/"+b.Mode)
	}))
}

type path string

func (p path) field(name string) string {
	if p == "" {
		return name
	}
	return string(p) + "." + name
}

func (p path) index(i int) path { return path(string(p) + "." + strconv.Itoa(i)) }

func (p path) at(name string, i int) path { return path(p.field(name) + "." + strconv.Itoa(i)) }
