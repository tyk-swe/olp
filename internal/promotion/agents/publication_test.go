package agents

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/agents/publications"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
)

func TestAgentPublicationCredentials(t *testing.T) {
	t.Parallel()

	definition := agent.Definition{
		Protocol:          "a2a-1.0.0",
		Endpoint:          "https://example.test/agent",
		CardDigest:        strings.Repeat("a", 64),
		PricingRevisionID: ids.New(),
		MaxCost:           "2",
		CredentialID:      new(ids.New()),
	}
	stored := agent.Draft{Name: "helper", ProjectID: ids.New(), Agent: &definition}
	portable := exportDraft(stored)
	if portable.ProjectID != "" || portable.Agent.CredentialID != nil || stored.Agent.CredentialID == nil ||
		!reusableCredential(&stored, &portable) {
		t.Fatal("export did not separate destination credentials")
	}
	ref := derivedRef(keyOf("main", "agent", "helper"))
	desired := Publication{
		Project:   "main",
		Kind:      Agent{Credential: &ref, PublishedCredential: &ref},
		Draft:     portable,
		Published: &portable,
	}
	entries, err := Render([]Publication{desired})
	if err != nil {
		t.Fatal(err)
	}
	parse := func(entries ...contract.ConfigurationAgentPublication) ([]Publication, error) {
		return Parse(contract.ConfigurationDocument{AgentPublications: &entries}, &egress.Policy{Strict: true})
	}
	entry := (*entries)[0]
	got, err := parse(entry)
	if err != nil || len(got) != 1 || !got[0].Kind.bearers().shared() || got[0].Published.Agent.Endpoint != definition.Endpoint {
		t.Fatalf("shared publication %+v: %v", got, err)
	}
	current := &agent.Publication{Draft: stored}
	if actionOf(current, &stored, desired, nil, nil) != contract.ConfigurationPlanItemActionReuse ||
		actionOf(current, &stored, desired, promotion.Bindings{ref: promotion.Sealed{Secret: "next"}}, nil) != contract.ConfigurationPlanItemActionReplace {
		t.Error("rebind must replace an otherwise unchanged publication")
	}
	other := definition
	other.Endpoint = "https://other.test/agent"
	changed := agent.Draft{Name: stored.Name, Agent: &other}
	if reusableCredential(&stored, &changed) {
		t.Error("credential followed endpoint change")
	}
	duplicate := entry
	duplicate.Project = "MAIN"
	if _, err := parse(entry, duplicate); err == nil {
		t.Error("accepted duplicate publication")
	}
	entry.Published.Agent.Endpoint = other.Endpoint
	if _, err := parse(entry); err == nil {
		t.Error("shared credential across endpoints")
	}
	entry.PublishedCredentialRef = new(string(ref) + "/published")
	if _, err := parse(entry); err != nil {
		t.Fatalf("separate published credential: %v", err)
	}
	entry.CredentialRef = new("unrelated")
	if _, err := parse(entry); err == nil {
		t.Error("accepted unrelated credential reference")
	}
}

func TestPromptLabelSplitRequiresReplacement(t *testing.T) {
	t.Parallel()
	draft := func(message string) agent.Draft {
		return agent.Draft{Name: "welcome", Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "user", Content: message}},
		}}
	}
	current := &agent.Publication{ID: ids.New(), Kind: "prompt", Draft: draft("Original")}
	desired := Publication{Kind: Prompt{Labels: map[string]agent.Draft{"production": current.Draft}}, Draft: current.Draft}
	labels := []publications.PromptLabel{
		{PublicationID: current.ID, Label: "production", Definition: draft("Candidate")},
		{PublicationID: current.ID, Label: "production", Definition: current.Draft},
	}
	exported, err := labelsOf(labels, current.ID)
	if p, ok := errors.AsType[*problem.Problem](err); !ok || p.Status != http.StatusUnprocessableEntity || p.Code != "non_portable_reference" || exported != nil {
		t.Fatalf("expected export to refuse a weighted split, got %+v, %v", exported, err)
	}
	if actionOf(current, nil, desired, nil, labels[1:]) != contract.ConfigurationPlanItemActionReuse {
		t.Fatal("identical single-target label should be reusable")
	}
	if actionOf(current, nil, desired, nil, labels) != contract.ConfigurationPlanItemActionReplace {
		t.Fatal("replacing a weighted split with one of its targets must be a change")
	}
}
