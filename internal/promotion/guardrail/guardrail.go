package guardrail

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/guardrails/credential"
	"github.com/tyk-swe/olp/internal/guardrails/definition"
	"github.com/tyk-swe/olp/internal/guardrails/external"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/plugins"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
)

const (
	invalidGuardrails    = "Use unique project/name pairs, builtin.regex, and bounded content policies."
	invalidConfiguration = "Invalid guardrail configuration."
	unboundCredential    = "Bind every new guardrail credential to a sealed JSON credential."
)

type Guardrail struct {
	Project       string
	Name          string
	Type          guardrails.Kind
	Configuration json.RawMessage
	TimeoutMS     int64
	OnError       guardrail.OnError
	spec          guardrails.Spec
	credentials   []reference
}

type reference struct {
	ref     promotion.Ref
	network bool
}

func parseGuardrails(entries []contract.ConfigurationGuardrail) ([]Guardrail, error) {
	if len(entries) > 1000 {
		return nil, problem.Invalid("guardrails", "Declare at most 1000 guardrails.")
	}
	parsed, err := promotion.TryMap(entries, parseGuardrail)
	if err != nil {
		return nil, err
	}
	seen := make(map[portable]struct{}, len(parsed))
	for _, g := range parsed {
		k := guardrailKey(g)
		if _, dup := seen[k]; dup {
			return nil, problem.Invalid("guardrails", invalidGuardrails)
		}
		seen[k] = struct{}{}
	}
	return parsed, nil
}

func parseGuardrail(entry contract.ConfigurationGuardrail) (Guardrail, error) {
	project, name := strings.TrimSpace(entry.Project), strings.TrimSpace(entry.Name)
	if !promotion.ValidLabel(name) || (project != "" && !promotion.ValidLabel(project)) || entry.Configuration == nil {
		return Guardrail{}, problem.Invalid("guardrails", invalidGuardrails)
	}
	configuration, err := json.Marshal(*entry.Configuration)
	if err != nil {
		return Guardrail{}, problem.Invalid("guardrails", invalidConfiguration)
	}
	revision := guardrails.Revision{
		Type:          guardrails.Kind(entry.Type),
		Configuration: configuration,
		TimeoutMS:     cmp.Or(ptr.Value(entry.TimeoutMs), 1000),
		OnError:       cmp.Or(guardrail.OnError(ptr.Value(entry.OnError)), guardrail.FailClosed),
	}
	spec, err := guardrails.ParseRevision(revision)
	if err != nil {
		return Guardrail{}, problem.Invalid("guardrails", invalidConfiguration)
	}
	refs := spec.References()
	credentials := promotion.Filter([]reference{{promotion.Ref(refs.Credential), false}, {promotion.Ref(refs.Network), true}}, func(r reference) bool { return r.ref != "" })
	return Guardrail{Project: project, Name: name, Type: revision.Type, Configuration: configuration, TimeoutMS: revision.TimeoutMS, OnError: revision.OnError, spec: spec, credentials: credentials}, nil
}

func renderGuardrail(g Guardrail) (contract.ConfigurationGuardrail, error) {
	var configuration map[string]any
	if err := json.Unmarshal(g.Configuration, &configuration); err != nil {
		return contract.ConfigurationGuardrail{}, err
	}
	timeout, onError := g.TimeoutMS, contract.ConfigurationGuardrailOnError(g.OnError)
	return contract.ConfigurationGuardrail{Configuration: &configuration, Name: g.Name, OnError: &onError, Project: g.Project, TimeoutMs: &timeout, Type: contract.GuardrailType(g.Type)}, nil
}

func claims(definitions []Guardrail) []promotion.Claim {
	var out []promotion.Claim
	for _, g := range definitions {
		for _, r := range g.credentials {
			out = append(out, claim(r))
		}
	}
	return out
}

func claim(r reference) promotion.Claim {
	return promotion.Claim{Ref: r.ref, Accept: promotion.SealedOnly("Guardrail credentials require sealed secret bindings.", func(secret string) error {
		field := "secret_bindings." + string(r.ref)
		if len(secret) > promotion.MaxSecret || external.ValidateCredential([]byte(secret)) != nil {
			return problem.Invalid(field, "Supply a bounded guardrail credential object.")
		}
		if r.network && egress.ValidateConnectionSecret([]byte(secret)) != nil {
			return problem.Invalid(field, "Supply a valid network credential object.")
		}
		return nil
	})}
}

func planGuardrails(ctx context.Context, q database.Queryer, directory promotion.Directory, desired []Guardrail, names promotion.Names) ([]promotion.Item, error) {
	if len(desired) == 0 {
		return nil, nil
	}
	planned, err := promotion.TryMap(desired, func(g Guardrail) ([]promotion.Item, error) {
		plugin, err := planPlugin(ctx, q, g)
		if err != nil {
			return nil, err
		}
		definition, err := planDefinition(ctx, q, directory, names, g)
		return append(plugin, definition), err
	})
	return slices.Concat(planned...), err
}

func planPlugin(ctx context.Context, q database.Queryer, g Guardrail) ([]promotion.Item, error) {
	c, ok := g.spec.(guardrails.PluginSpec)
	if !ok {
		return nil, nil
	}
	installed, err := plugins.FindGuardrailBuild(ctx, q, c.Version)
	switch {
	case err != nil:
		return nil, err
	case installed == nil:
		return []promotion.Item{promotion.Blocker(contract.ConfigurationPlanItemKindPlugin, c.Version, "plugin_not_installed")}, nil
	case !installed.Approved:
		return []promotion.Item{promotion.Blocker(contract.ConfigurationPlanItemKindPlugin, c.Version, "plugin_not_approved")}, nil
	case !installed.Guardrail || installed.Name != c.ID:
		return []promotion.Item{promotion.Conflict(contract.ConfigurationPlanItemKindPlugin, c.Version, "A matching guardrail plugin is required.")}, nil
	}
	return nil, nil
}

func planDefinition(ctx context.Context, q database.Queryer, directory promotion.Directory, names promotion.Names, g Guardrail) (promotion.Item, error) {
	key := g.Project + "/" + g.Name
	id, present := owner(directory, g.Project)
	if !present && !names.Project(g.Project) {
		return promotion.Conflict(contract.ConfigurationPlanItemKindGuardrail, key, "The owning project is not declared or present at the destination."), nil
	}
	if !present {
		return item(contract.ConfigurationPlanItemKindGuardrail, key, contract.ConfigurationPlanItemActionCreate, "Publish a reusable guardrail definition."), nil
	}
	current, err := definition.FindActive(ctx, q, id, g.Name)
	if err != nil {
		return promotion.Item{}, err
	}
	const detail = "Published routes retain their copied policies; definition revisions remain local."
	if current == nil {
		return item(contract.ConfigurationPlanItemKindGuardrail, key, contract.ConfigurationPlanItemActionCreate, detail), nil
	}
	if current.Type != g.Type {
		return promotion.Conflict(contract.ConfigurationPlanItemKindGuardrail, key, "A definition type is immutable; use a new name."), nil
	}
	configuration, err := guardrails.RenameCredentials(current.Configuration, credentialName(ctx, q))
	if err != nil {
		return promotion.Item{}, err
	}
	if current.Name == g.Name && equal(Guardrail{Configuration: configuration, TimeoutMS: current.TimeoutMS, OnError: current.OnError}, g) {
		return item(contract.ConfigurationPlanItemKindGuardrail, key, contract.ConfigurationPlanItemActionReuse, detail), nil
	}
	return item(contract.ConfigurationPlanItemKindGuardrail, key, contract.ConfigurationPlanItemActionReplace, detail), nil
}

func GuardrailApplier(desired Section, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, p authz.Principal) (release.Changes, error) {
		changed, err := promotion.ApplyEach(desired.Guardrails, func(g Guardrail) (bool, error) { return applyGuardrail(ctx, tx, p, directory, g) })
		return release.Changes{Snapshot: changed}, err
	}
}

func applyGuardrail(ctx context.Context, tx pgx.Tx, p authz.Principal, directory promotion.Directory, g Guardrail) (bool, error) {
	project, err := projectID(directory, g.Project)
	if err != nil {
		return false, err
	}
	if err := p.Project(project, authz.Change); err != nil {
		return false, err
	}
	configuration, err := guardrails.RenameCredentials(g.Configuration, credentialID(ctx, tx, project))
	if err != nil {
		return false, err
	}
	current, err := definition.FindActive(ctx, tx, guardrails.ProjectOf(project), g.Name)
	if err != nil {
		return false, err
	}
	if reusable(current, g, configuration) {
		if current.ActiveRevisionID != nil && *current.ActiveRevisionID == current.RevisionID {
			return false, nil
		}
		return true, definition.Activate(ctx, tx, p.UserID(), current.ID, current.RevisionID)
	}
	draft, err := definition.NewDraft(guardrails.ProjectOf(project), g.Name, g.Type, configuration, g.TimeoutMS, g.OnError)
	if err != nil {
		return false, err
	}
	saved, err := definition.Save(ctx, tx, p.UserID(), current, draft)
	if err != nil {
		return false, err
	}
	return true, definition.Activate(ctx, tx, p.UserID(), saved.ID, saved.RevisionID)
}

func reusable(current *definition.Definition, g Guardrail, configuration json.RawMessage) bool {
	return current != nil && current.Name == g.Name && current.Type == g.Type && equal(Guardrail{Configuration: current.Configuration, TimeoutMS: current.TimeoutMS, OnError: current.OnError}, Guardrail{Configuration: configuration, TimeoutMS: g.TimeoutMS, OnError: g.OnError})
}

func owner(directory promotion.Directory, name string) (string, bool) {
	if name == "" {
		return guardrails.InstallationProject, true
	}
	return directory.ID(name)
}

func item(kind contract.ConfigurationPlanItemKind, key string, action contract.ConfigurationPlanItemAction, detail string) promotion.Item {
	return promotion.Item{Kind: kind, Key: key, Action: action, Detail: detail}
}

func equal(a, b Guardrail) bool {
	x, xok := normalizeJSON(a.Configuration)
	y, yok := normalizeJSON(b.Configuration)
	return xok && yok && bytes.Equal(x, y) && a.TimeoutMS == b.TimeoutMS && a.OnError == b.OnError
}

func normalizeJSON(raw json.RawMessage) ([]byte, bool) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, false
	}
	encoded, err := json.Marshal(value)
	return encoded, err == nil
}

func CredentialApplier(desired Section, bindings promotion.Bindings, vault promotion.Vault, directory promotion.Directory) promotion.Applier {
	return promotion.Configure(func(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
		for _, g := range desired.Guardrails {
			if len(g.credentials) == 0 {
				continue
			}
			project, err := projectID(directory, g.Project)
			if err != nil {
				return err
			}
			if err := p.Project(project, authz.Change); err != nil {
				return err
			}
			for _, r := range g.credentials {
				if err := ensureCredential(ctx, tx, p, vault, bindings[r.ref], project, r.ref); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func ensureCredential(ctx context.Context, tx pgx.Tx, p authz.Principal, vault promotion.Vault, binding promotion.Credential, project *string, ref promotion.Ref) error {
	_, found, err := credential.FindID(ctx, tx, project, string(ref))
	if err != nil || found {
		return err
	}
	sealed, ok := binding.(promotion.Sealed)
	if !ok {
		return problem.Invalid("secret_bindings", unboundCredential)
	}
	_, err = credential.Create(ctx, tx, vault.Keys, vault.Installation, credential.New{ProjectID: project, Name: string(ref), Secret: []byte(sealed.Secret), CreatedBy: p.UserID()})
	return err
}

type resolver func(string) (string, error)

func credentialID(ctx context.Context, q database.Queryer, project *string) resolver {
	return func(name string) (string, error) {
		id, found, err := credential.FindID(ctx, q, project, name)
		if err == nil && !found {
			return "", problem.Invalid("secret_bindings", unboundCredential)
		}
		return id, err
	}
}

func credentialName(ctx context.Context, q database.Queryer) resolver {
	return func(id string) (string, error) { return credential.Name(ctx, q, id) }
}
