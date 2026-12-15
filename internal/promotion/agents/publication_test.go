package agents

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/ids"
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
