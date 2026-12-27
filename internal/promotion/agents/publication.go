package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
)

const (
	kind               = contract.ConfigurationPlanItemKindAgentPublication
	maxPublications    = 512
	placeholderProject = "00000000-0000-4000-8000-000000000001"
)

var labelNames = []string{"production", "staging"}

type Publication struct {
	Project   string
	Draft     agent.Draft
	Published *agent.Draft
	Kind      Kind
}

type Kind interface {
	name() string
	bearers() bearers
}

type bearers struct{ Credential, PublishedCredential *promotion.Ref }

func (b bearers) shared() bool {
	return b.Credential != nil && b.PublishedCredential != nil && *b.Credential == *b.PublishedCredential
}

type Agent struct{ Credential, PublishedCredential *promotion.Ref }

type Prompt struct {
	Labels map[string]agent.Draft
}

type Toolset struct{}

func (Agent) name() string   { return "agent" }
func (Prompt) name() string  { return "prompt" }
func (Toolset) name() string { return "toolset" }

func (a Agent) bearers() bearers { return bearers(a) }
func (Prompt) bearers() bearers  { return bearers{} }
func (Toolset) bearers() bearers { return bearers{} }

func kindOf(name string, labels map[string]agent.Draft, credential, published *promotion.Ref) Kind {
	switch name {
	case "agent":
		return Agent{Credential: credential, PublishedCredential: published}
	case "prompt":
		return Prompt{Labels: labels}
	}
	return Toolset{}
}

func (p Publication) key() string { return keyOf(p.Project, p.Kind.name(), p.Draft.Name) }

func (p Publication) publishesAgent() bool { return p.Published != nil && p.Published.Agent != nil }

func (p Publication) labels() map[string]agent.Draft {
	prompt, ok := p.Kind.(Prompt)
	if !ok {
		return nil
	}
	return prompt.Labels
}

func (p Publication) refs() []promotion.Ref {
	credentials := p.Kind.bearers()
	var refs []promotion.Ref
	if credentials.Credential != nil {
		refs = append(refs, *credentials.Credential)
	}
	if credentials.PublishedCredential != nil {
		refs = append(refs, *credentials.PublishedCredential)
	}
	return refs
}

func (p Publication) definitions() []agent.Draft {
	defs := []agent.Draft{p.Draft}
	if p.Published != nil {
		defs = append(defs, *p.Published)
	}
	labels := p.labels()
	for _, label := range labelNames {
		if draft, ok := labels[label]; ok {
			defs = append(defs, draft)
		}
	}
	return defs
}

func Parse(document contract.ConfigurationDocument, policy *egress.Policy) ([]Publication, error) {
	entries := ptr.Value(document.AgentPublications)
	if len(entries) > maxPublications {
		return nil, problem.Invalid("agent_publications", "Declare at most 512 publications.")
	}
	seen := make(map[string]struct{}, len(entries))
	parsed := make([]Publication, len(entries))
	for i, entry := range entries {
		k := entryKey(entry)
		_, duplicate := seen[k]
		seen[k] = struct{}{}
		publication, err := parseEntry(entry, k, duplicate, policy)
		if err != nil {
			return nil, err
		}
		parsed[i] = publication
	}
	return slices.SortedFunc(slices.Values(parsed), byKey), nil
}

func parseEntry(entry contract.ConfigurationAgentPublication, key string, duplicate bool, policy *egress.Policy) (Publication, error) {
	if !promotion.ValidLabel(entry.Project) || duplicate {
		return Publication{}, problem.Invalid("agent_publications", "Use unique owning project/kind/name identities.")
	}
	draft, err := promotion.Convert[agent.Draft](entry.Draft)
	if err != nil {
		return Publication{}, err
	}
	published, err := convertOptional(entry.Published)
	if err != nil {
		return Publication{}, err
	}
	labels, err := promotion.Convert[map[string]agent.Draft](ptr.Value(entry.Labels))
	if err != nil {
		return Publication{}, err
	}
	if err := refuseShape(entry, derivedRef(key), draft, published, labels); err != nil {
		return Publication{}, err
	}
	publication := Publication{Project: entry.Project, Draft: draft, Published: published, Kind: kindOf(string(entry.Kind), labels, refOf(entry.CredentialRef), refOf(entry.PublishedCredentialRef))}
	for _, definition := range publication.definitions() {
		if err := validateDefinition(definition, string(entry.Kind), policy); err != nil {
			return Publication{}, err
		}
	}
	return publication, nil
}

func refuseShape(entry contract.ConfigurationAgentPublication, ref promotion.Ref, draft agent.Draft, published *agent.Draft, labels map[string]agent.Draft) error {
	isAgent := entry.Kind == contract.ConfigurationAgentPublicationKindAgent
	if entry.Kind != contract.ConfigurationAgentPublicationKindPrompt && len(labels) != 0 {
		return problem.Invalid("agent_publications.labels", "Only prompts have labels.")
	}
	for label := range labels {
		if !slices.Contains(labelNames, label) {
			return problem.Invalid("agent_publications.labels", "Use production or staging.")
		}
	}
	if entry.CredentialRef != nil && (!isAgent || promotion.Ref(*entry.CredentialRef) != ref) {
		return problem.Invalid("agent_publications.credential_ref", "Use the deterministic exported agent credential reference.")
	}
	if entry.PublishedCredentialRef != nil && (!isAgent || published == nil || !publishedRefValid(promotion.Ref(*entry.PublishedCredentialRef), ref, entry.CredentialRef != nil, draft, *published)) {
		return problem.Invalid("agent_publications.published_credential_ref", "Use a separate published credential reference unless both definitions share an endpoint and credential type.")
	}
	return nil
}

func publishedRefValid(published, derived promotion.Ref, drafted bool, draft, definition agent.Draft) bool {
	if published == derived+"/published" {
		return true
	}
	if published != derived || !drafted || draft.Agent == nil || definition.Agent == nil || draft.Agent.Endpoint != definition.Agent.Endpoint {
		return false
	}
	draftOAuth, publishedOAuth := draft.Agent.OAuth, definition.Agent.OAuth
	return draftOAuth == nil && publishedOAuth == nil ||
		draftOAuth != nil && draftOAuth.EntraOBO != nil && publishedOAuth != nil && publishedOAuth.EntraOBO != nil
}

func validateDefinition(definition agent.Draft, kindName string, policy *egress.Policy) error {
	if err := placed(definition, placeholderProject).Validate(kindName); err != nil {
		return problem.Invalid("agent_publications", err.Error())
	}
	if definition.Agent == nil {
		return nil
	}
	if definition.Agent.CredentialID != nil {
		return problem.Invalid("agent_publications", "Export credential references, never destination secret UUIDs.")
	}
	if policy == nil {
		return problem.Invalid("agent_publications.endpoint", "Egress policy is unavailable.")
	}
	endpoint, err := policy.ValidateEndpoint(definition.Agent.Endpoint)
	if err != nil || endpoint == nil || endpoint.String() != definition.Agent.Endpoint {
		return problem.Invalid("agent_publications.endpoint", "Use a canonical approved endpoint.")
	}
	return nil
}

func Read(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]Publication, error) {
	records, err := publications.ReadActive(ctx, q)
	if err != nil {
		return nil, err
	}
	labels, err := publications.ReadActivePromptLabels(ctx, q)
	if err != nil {
		return nil, err
	}
	exports, err := promotion.TryMap(records, func(record publications.ActivePublication) (Publication, error) {
		name, ok := directory.Name(record.ProjectID)
		if !ok {
			return Publication{}, fmt.Errorf("agent publication %s belongs to an unknown project", record.ID)
		}
		active, err := labelsOf(labels, record.ID)
		if err != nil {
			return Publication{}, err
		}
		return exported(record, name, active), nil
	})
	if err != nil {
		return nil, err
	}
	return slices.SortedFunc(slices.Values(exports), byKey), nil
}

// Configuration v2 has one draft per label. Collapsing multiple targets
// would silently promote one revision to receive all traffic.
func labelsOf(labels []publications.PromptLabel, publication string) (map[string]agent.Draft, error) {
	out := make(map[string]agent.Draft)
	for _, label := range labels {
		if label.PublicationID != publication {
			continue
		}
		if _, duplicate := out[label.Label]; duplicate {
			return nil, problem.Fail(http.StatusUnprocessableEntity, "non_portable_reference",
				fmt.Sprintf("Configuration export supports one revision per label. Prompt %s has a weighted %s split.", publication, label.Label))
		}
		out[label.Label] = exportDraft(label.Definition)
	}
	return out, nil
}

func exported(record publications.ActivePublication, projectName string, labels map[string]agent.Draft) Publication {
	ref := derivedRef(keyOf(projectName, record.Kind, record.Draft.Name))
	credential := credentialRef(record.Draft, ref)
	return Publication{
		Project:   projectName,
		Draft:     exportDraft(record.Draft),
		Published: exportOptional(record.Published),
		Kind:      kindOf(record.Kind, labels, credential, publishedRef(record, ref, credential)),
	}
}

func Render(list []Publication) (*[]contract.ConfigurationAgentPublication, error) {
	if len(list) == 0 {
		return nil, nil
	}
	rendered, err := promotion.TryMap(slices.SortedFunc(slices.Values(list), byKey), renderPublication)
	return &rendered, err
}

func renderPublication(publication Publication) (contract.ConfigurationAgentPublication, error) {
	draft, err := promotion.Convert[contract.ConfigurationAgentDraft](publication.Draft)
	if err != nil {
		return contract.ConfigurationAgentPublication{}, err
	}
	published, err := promotion.Convert[*contract.ConfigurationAgentDraft](publication.Published)
	if err != nil {
		return contract.ConfigurationAgentPublication{}, err
	}
	var labels *map[string]contract.ConfigurationAgentDraft
	if rawLabels := publication.labels(); len(rawLabels) > 0 {
		converted, err := promotion.Convert[map[string]contract.ConfigurationAgentDraft](rawLabels)
		if err != nil {
			return contract.ConfigurationAgentPublication{}, err
		}
		labels = &converted
	}
	credentials := publication.Kind.bearers()
	return contract.ConfigurationAgentPublication{
		Project:                publication.Project,
		Kind:                   contract.ConfigurationAgentPublicationKind(publication.Kind.name()),
		Draft:                  draft,
		Published:              published,
		Labels:                 labels,
		CredentialRef:          text(credentials.Credential),
		PublishedCredentialRef: text(credentials.PublishedCredential),
	}, nil
}

func credentialRef(draft agent.Draft, ref promotion.Ref) *promotion.Ref {
	if credentialID(&draft) == nil {
		return nil
	}
	return &ref
}

func publishedRef(record publications.ActivePublication, ref promotion.Ref, credential *promotion.Ref) *promotion.Ref {
	published := credentialID(record.Published)
	if published == nil {
		return nil
	}
	if drafted := credentialID(&record.Draft); credential != nil && drafted != nil && *drafted == *published {
		return credential
	}
	separate := ref + "/published"
	return &separate
}

func credentialID(draft *agent.Draft) *string {
	if draft == nil || draft.Agent == nil {
		return nil
	}
	return draft.Agent.CredentialID
}

func exportDraft(draft agent.Draft) agent.Draft {
	return placed(publications.WithCredential(draft, nil), "")
}

func exportOptional(draft *agent.Draft) *agent.Draft {
	if draft == nil {
		return nil
	}
	exported := exportDraft(*draft)
	return &exported
}

func exportedDigest(draft agent.Draft) string {
	return agent.DraftDigest(agent.NormalizeDraft(exportDraft(draft)))
}

func entryKey(entry contract.ConfigurationAgentPublication) string {
	return keyOf(entry.Project, string(entry.Kind), entry.Draft.Name)
}

func convertOptional(draft *contract.ConfigurationAgentDraft) (*agent.Draft, error) {
	if draft == nil {
		return nil, nil
	}
	converted, err := promotion.Convert[agent.Draft](*draft)
	return &converted, err
}

func placed(definition agent.Draft, project string) agent.Draft {
	return agent.Draft{ProjectID: project, Name: definition.Name, Toolset: definition.Toolset, Agent: definition.Agent, Prompt: definition.Prompt}
}

func keyOf(project, kindName, name string) string {
	return promotion.TupleKey(strings.ToLower(project), kindName, strings.ToLower(name))
}

func byKey(a, b Publication) int { return strings.Compare(a.key(), b.key()) }

func derivedRef(key string) promotion.Ref {
	sum := sha256.Sum256([]byte(key))
	return promotion.Ref("agent/" + hex.EncodeToString(sum[:]))
}

func refOf(value *string) *promotion.Ref {
	if value == nil {
		return nil
	}
	ref := promotion.Ref(*value)
	return &ref
}

func text(ref *promotion.Ref) *string {
	if ref == nil {
		return nil
	}
	value := string(*ref)
	return &value
}
