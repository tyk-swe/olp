package agentcontract

import (
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/grantconfig"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/pricingpolicy"
	"github.com/tyk-swe/olp/internal/domain/prompts"
)

func TestToolsetAgentAndPromptDraftValidation(t *testing.T) {
	t.Parallel()
	projectID := ids.New()
	serverID := ids.New()
	serverRevID := ids.New()
	pricingRevID := ids.New()
	credID := ids.New()
	digest := strings.Repeat("a", 64)

	toolsetDraft := Draft{
		ProjectID: projectID,
		Name:      "core-tools",
		Toolset: &Toolset{
			Tools: []Tool{{
				Classification: "read_only",
				ServerID:       serverID,
				RevisionID:     serverRevID,
				CatalogDigest:  digest,
				Name:           "search_docs",
				Alias:          ToolAlias(serverID, "search_docs"),
			}},
		},
	}
	if err := toolsetDraft.Validate("toolset"); err != nil {
		t.Fatalf("valid toolset rejected: %v", err)
	}

	dupTools := NormalizeDraft(toolsetDraft)
	dupTools.Toolset.Tools = append(dupTools.Toolset.Tools, dupTools.Toolset.Tools[0])
	if err := dupTools.Validate("toolset"); err == nil {
		t.Fatal("duplicate tool alias accepted")
	}

	wrongAlias := NormalizeDraft(toolsetDraft)
	wrongAlias.Toolset.Tools[0].Alias = ToolAlias(serverID, "other_tool")
	if err := wrongAlias.Validate("toolset"); err == nil {
		t.Fatal("forged tool alias accepted")
	}

	bound := 60
	agentDraft := Draft{
		ProjectID: projectID,
		Name:      "research-agent",
		Agent: &Definition{
			Protocol:               "a2a-1.0.0",
			Endpoint:               "https://agent.example/a2a",
			CardDigest:             digest,
			PricingRevisionID:      pricingRevID,
			MaxCost:                "2.50",
			MessagePrice:           "0.25",
			RemoteWorkBoundSeconds: &bound,
			ToolsetRevisions:       []string{ids.New()},
			RouteRevisions:         []string{ids.New()},
			OAuth: &grantconfig.OAuth{
				ClientID:              "client-1",
				Audience:              "https://api.example",
				Scopes:                []string{"read:data"},
				AuthorizationEndpoint: "https://idp.example/authorize",
				TokenEndpoint:         "https://idp.example/token",
			},
		},
	}
	if err := agentDraft.Validate("agent"); err != nil {
		t.Fatalf("valid browser-OAuth agent rejected: %v", err)
	}

	browserWithStaticSecret := NormalizeDraft(agentDraft)
	browserWithStaticSecret.Agent.CredentialID = &credID
	if err := browserWithStaticSecret.Validate("agent"); err == nil {
		t.Fatal("browser OAuth combined with static CredentialID accepted")
	}

	entraAgent := NormalizeDraft(agentDraft)
	entraAgent.Agent.CredentialID = &credID
	entraAgent.Agent.OAuth = &grantconfig.OAuth{
		EntraOBO:      &grantconfig.EntraOBO{Issuer: "https://login.microsoftonline.com/tenant/v2.0"},
		ClientID:      "client-1",
		Audience:      "api://target-app",
		Scopes:        []string{"api://target-app/.default"},
		TokenEndpoint: "https://login.microsoftonline.com/tenant/oauth2/v2.0/token",
	}
	if err := entraAgent.Validate("agent"); err != nil {
		t.Fatalf("valid Entra OBO agent rejected: %v", err)
	}

	badEntraScope := NormalizeDraft(entraAgent)
	badEntraScope.Agent.OAuth.Scopes = []string{"https://other.example/.default"}
	if err := badEntraScope.Validate("agent"); err == nil {
		t.Fatal("Entra OBO scope outside audience prefix accepted")
	}

	badEntraIssuer := NormalizeDraft(entraAgent)
	badEntraIssuer.Agent.OAuth.EntraOBO.Issuer = "https://login.microsoftonline.com/tenant/v2.0?extra=1"
	if err := badEntraIssuer.Validate("agent"); err == nil {
		t.Fatal("Entra OBO issuer with query string accepted")
	}

	priceAboveMax := NormalizeDraft(agentDraft)
	priceAboveMax.Agent.MessagePrice = "2.51"
	if err := priceAboveMax.Validate("agent"); err == nil {
		t.Fatal("MessagePrice exceeding MaxCost accepted")
	}

	zeroMaxCost := NormalizeDraft(agentDraft)
	zeroMaxCost.Agent.MaxCost = "0.00"
	if err := zeroMaxCost.Validate("agent"); err == nil {
		t.Fatal("zero MaxCost accepted")
	}

	bothDefs := NormalizeDraft(toolsetDraft)
	bothDefs.Prompt = &prompts.Definition{
		Messages:       []prompts.Message{{Role: "user", Content: "hi"}},
		VariableSchema: &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{}, Required: []string{}},
	}
	if err := bothDefs.Validate("toolset"); err == nil {
		t.Fatal("draft supplying multiple resource definitions accepted")
	}
}

func TestValidateRevisionsEnforcesDigestProjectUniquenessAndPromptLabels(t *testing.T) {
	t.Parallel()
	projectID := ids.New()
	pubID := ids.New()
	promptDraft := Draft{
		ProjectID: projectID,
		Name:      "greeting",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "user", Content: "Hello {{who}}"}},
			VariableSchema: &prompts.VariableSchema{
				Type:       "object",
				Properties: map[string]prompts.VariableProperty{"who": {Type: "string"}},
				Required:   []string{"who"},
			},
		},
	}
	rev1 := Revision{
		ID:            ids.New(),
		PublicationID: pubID,
		ProjectID:     projectID,
		Kind:          "prompt",
		Digest:        DraftDigest(promptDraft),
		Definition:    promptDraft,
		Current:       true,
		Labels:        []string{"production", "staging"},
	}
	if err := ValidateRevisions([]Revision{rev1}); err != nil {
		t.Fatalf("valid prompt revision rejected: %v", err)
	}

	tampered := CloneRevision(rev1)
	tampered.Digest = strings.Repeat("f", 64)
	if err := ValidateRevisions([]Revision{tampered}); err == nil {
		t.Fatal("revision with tampered digest accepted")
	}

	secondCurrent := CloneRevision(rev1)
	secondCurrent.ID = ids.New()
	secondCurrent.Labels = nil
	if err := ValidateRevisions([]Revision{rev1, secondCurrent}); err == nil {
		t.Fatal("two Current revisions for the same publication accepted")
	}

	labeledToolset := Revision{
		ID:            ids.New(),
		PublicationID: ids.New(),
		ProjectID:     projectID,
		Kind:          "toolset",
		Definition:    Draft{ProjectID: projectID, Name: "empty", Toolset: &Toolset{}},
		Labels:        []string{"production"},
	}
	labeledToolset.Digest = DraftDigest(labeledToolset.Definition)
	if err := ValidateRevisions([]Revision{labeledToolset}); err == nil {
		t.Fatal("prompt deployment label on a toolset revision accepted")
	}
}

func TestPricingPolicyWindowCurrencyAndAmountBounds(t *testing.T) {
	t.Parallel()
	if !pricingpolicy.ValidCurrency("USD") || pricingpolicy.ValidCurrency("usd") || pricingpolicy.ValidCurrency("US") {
		t.Fatal("ValidCurrency failed upper-ASCII 3-letter invariant")
	}
	if !pricingpolicy.ValidContainerTier("16g") || pricingpolicy.ValidContainerTier("0g") || pricingpolicy.ValidContainerTier("100000g") {
		t.Fatal("ValidContainerTier failed tier bounds")
	}
	if got, ok := pricingpolicy.NormalizeAmount("  12.3450 "); !ok || got != "12.3450" {
		t.Fatalf("NormalizeAmount = (%q, %v), want 12.3450", got, ok)
	}
	if _, ok := pricingpolicy.NormalizeAmount("-1.00"); ok {
		t.Fatal("NormalizeAmount accepted negative value")
	}
	if mins, ok := pricingpolicy.WindowMinutes("24:00", true); !ok || mins != 1440 {
		t.Fatalf("WindowMinutes(24:00, true) = (%d, %v), want 1440", mins, ok)
	}
	if _, ok := pricingpolicy.WindowMinutes("24:00", false); ok {
		t.Fatal("WindowMinutes(24:00, false) accepted end-of-day when disabled")
	}
}
