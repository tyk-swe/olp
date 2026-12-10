package provider

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/secrets/store"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/providers"
	"github.com/tyk-swe/olp/internal/providers/connection"
)

const (
	maxRef       = 200
	maxProviders = 500
	maxModels    = 10000
)

type Drafts interface {
	ConnectionPolicy(q database.Queryer) connection.Policy
	CreateDraft(ctx context.Context, tx pgx.Tx, draft providers.Draft) (providers.CreatedDraft, error)
	StoreDraftConfiguration(ctx context.Context, tx pgx.Tx, id, name string, prepared connection.Prepared) error
	StageDraftInventory(ctx context.Context, tx pgx.Tx, providerID string, models []providers.DraftModel, slots []providers.DraftSlot) error
	BindDraftCredential(ctx context.Context, tx pgx.Tx, providerID, slotID, credentialID string) error
	CredentialEquals(ctx context.Context, q database.Queryer, credentialID, secret string) (bool, error)
	ExternalCredentialEquals(ctx context.Context, q database.Queryer, credentialID string, reference store.Reference) (bool, error)
	StoreCredential(ctx context.Context, tx pgx.Tx, providerID, secret string) (string, int, error)
	StoreExternalCredential(ctx context.Context, tx pgx.Tx, providerID string, reference store.Reference) (string, int, error)
	StoreNetworkCredential(ctx context.Context, tx pgx.Tx, providerID, secret string) (string, error)
}

type Deps struct {
	Egress *egress.Policy
	promotion.Vault
	Drafts Drafts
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
	first := promotion.FirstIndex(entries, func(entry contract.ConfigurationProviderEntry) string { return strings.ToLower(entry.Name) })
	parsed, err := promotion.TryMapIndex(entries, func(i int, entry contract.ConfigurationProviderEntry) (Entry, error) {
		at := path("providers").index(i)
		if first[strings.ToLower(entry.Name)] != i {
			return Entry{}, problem.Invalid(at.field("name"), "Provider names must be unique.")
		}
		return parse(entry, at, names, deps.Egress)
	})
	if err != nil {
		return nil, err
	}
	if len(slices.Concat(promotion.Map(parsed, func(entry Entry) []providers.DraftModel { return entry.Models })...)) > maxModels {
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
	return Entry{
		Name:            entry.Name,
		Project:         promotion.PointerIf(project, declared),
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
	first := promotion.FirstIndex(models, func(model contract.ConfigurationModelEntry) string { return model.UpstreamModel })
	return promotion.TryMapIndex(models, func(j int, model contract.ConfigurationModelEntry) (providers.DraftModel, error) {
		field := at.at("models", j)
		if err := connection.ValidModelName(field.field("upstream_model"), model.UpstreamModel); err != nil {
			return providers.DraftModel{}, err
		}
		if first[model.UpstreamModel] != j {
			return providers.DraftModel{}, problem.Invalid(field.field("upstream_model"), "Model names must be unique per provider.")
		}
		display := cmp.Or(model.DisplayName, model.UpstreamModel)
		if err := connection.ValidModelName(field.field("display_name"), display); err != nil {
			return providers.DraftModel{}, err
		}
		capabilities, err := promotion.Convert[[]connection.Capability](model.Capabilities)
		if err != nil {
			return providers.DraftModel{}, err
		}
		if _, err := connection.ValidCapabilities(capabilities); err != nil {
			return providers.DraftModel{}, err
		}
		return providers.DraftModel{UpstreamModel: model.UpstreamModel, DisplayName: display, Enabled: model.Enabled, Capabilities: ptr.NonNil(capabilities)}, nil
	})
}

type reference struct {
	ref     promotion.Ref
	field   string
	message string
}

func distinctRefs(entries []Entry, root func(int) path) error {
	refs := slices.Concat(promotion.MapIndex(entries, func(i int, entry Entry) []reference {
		at := root(i)
		return slices.Concat(
			promotion.When(entry.Network, reference{NetworkRef(entry.Name), at.field("network_credential_ref"), "Credential references must be distinct."}),
			promotion.When(entry.Billing != nil, reference{billingRef(entry.Name), at.field("billing_import.credential_ref"), "Credential references must be distinct."}),
			slotReferences(entry, at),
		)
	})...)
	repeated, ok := promotion.FirstRepeat(refs, func(ref reference) promotion.Ref { return ref.ref })
	if !ok {
		return nil
	}
	return problem.Invalid(repeated.field, repeated.message)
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
