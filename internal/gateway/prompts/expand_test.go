package prompts_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/agent"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/prompts"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	publishedprompt "github.com/tyk-swe/olp/internal/gateway/prompts"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	project     = "11111111-1111-4111-8111-111111111111"
	revision    = "22222222-2222-4222-8222-222222222222"
	publication = "33333333-3333-4333-8333-333333333333"
	slug        = "team-chat"
	reference   = `{"id":"` + publication + `","label":"production","variables":{"name":"Ada"}}`
	installed   = int64(64 << 10)
)

type published struct {
	messages   []prompts.Message
	parameters *prompts.Parameters
	routeLimit *int64
	strict     bool
	admit      func(*routing.Route) *fault.Error
}

func (p published) scope() publishedprompt.Scope {
	owner := project
	draft := agent.Draft{ProjectID: project, Name: "greeter", Prompt: &prompts.Definition{
		Messages:          p.messages,
		VariableSchema:    &prompts.VariableSchema{Type: "object", Properties: map[string]prompts.VariableProperty{"name": {Type: "string"}}, Required: []string{"name"}},
		DefaultParameters: p.parameters,
	}}
	route := routing.Route{Slug: slug, ProjectID: &owner}
	route.MaxBodyBytes = p.routeLimit
	if !p.strict {
		route.Fidelity = routing.RouteFidelity{Mode: routing.FidelityTransformed}
	}
	snapshot := &routing.Snapshot{
		Routes: map[string]routing.Route{slug: route},
		AgentPublications: []agent.Revision{{
			ID: revision, PublicationID: publication, ProjectID: project, Kind: "prompt",
			Labels: []string{"production"}, Definition: draft, Digest: agent.DraftDigest(draft),
		}},
	}
	admit := p.admit
	if admit == nil {
		admit = func(*routing.Route) *fault.Error { return nil }
	}
	return publishedprompt.Scope{Snapshot: snapshot.ReadOnly(), MaxBodyBytes: installed, Admit: admit}
}

func source(t *testing.T, family wire.Format, body string) oif.Document {
	t.Helper()
	doc, err := protocols.ParseSource(family, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func TestAnExpandedRequestOverTheInstallationLimitIsRefused(t *testing.T) {
	prompt := published{messages: []prompts.Message{{Role: "user", Content: "Greet {{name}}."}}}
	scope := prompt.scope()
	body := `{"model":"team-chat","olp_prompt":` + reference + `}`
	fits, _, e := publishedprompt.Expand(scope, wire.Chat, source(t, wire.Chat, body), "")
	if e != nil {
		t.Fatalf("refused: %s", e.Message)
	}
	scope.MaxBodyBytes = int64(fits.Len()) - 1
	if _, _, e := publishedprompt.Expand(scope, wire.Chat, source(t, wire.Chat, body), ""); e == nil || e.Code != "request_too_large" {
		t.Fatalf("got %v, want the expanded request refused as too large", e)
	}
}

func TestExpandResolvesPinnedAndLabeledPartialsAndTypedDefaults(t *testing.T) {
	owner := project
	partialPub := "44444444-4444-4444-8444-444444444444"
	partialRevA := "55555555-5555-4555-8555-555555555555"
	partialRevB := "66666666-6666-4666-8666-666666666666"

	partialDraftA := agent.Draft{
		ProjectID: project,
		Name:      "rubric",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "system", Content: "Rubric-A({{tone}})"}},
			VariableSchema: &prompts.VariableSchema{
				Type: "object",
				Properties: map[string]prompts.VariableProperty{
					"tone": {Type: "enum", Enum: []string{"formal", "casual"}, Default: []byte(`"formal"`)},
				},
				Required: []string{},
			},
		},
	}
	partialDraftB := agent.Draft{
		ProjectID: project,
		Name:      "rubric",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{{Role: "system", Content: "Rubric-B({{tone}})"}},
			VariableSchema: &prompts.VariableSchema{
				Type: "object",
				Properties: map[string]prompts.VariableProperty{
					"tone": {Type: "enum", Enum: []string{"formal", "casual"}, Default: []byte(`"formal"`)},
				},
				Required: []string{},
			},
		},
	}
	rootDraft := agent.Draft{
		ProjectID: project,
		Name:      "greeter",
		Prompt: &prompts.Definition{
			Messages: []prompts.Message{
				{Role: "system", Content: "Pinned={{> " + partialPub + "@" + partialRevA + "}};Label={{> " + partialPub + "@production}}"},
				{Role: "user", Content: "Hello {{name}}{{#verbose}} (verbose){{/verbose}}"},
			},
			VariableSchema: &prompts.VariableSchema{
				Type: "object",
				Properties: map[string]prompts.VariableProperty{
					"name":    {Type: "string"},
					"verbose": {Type: "boolean", Default: []byte(`true`)},
				},
				Required: []string{"name"},
			},
		},
	}

	route := routing.Route{Slug: slug, ProjectID: &owner, Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}}
	snapshot := &routing.Snapshot{
		Routes: map[string]routing.Route{slug: route},
		AgentPublications: []agent.Revision{
			{
				ID: revision, PublicationID: publication, ProjectID: project, Kind: "prompt",
				Labels: []string{"production"}, Definition: rootDraft, Digest: agent.DraftDigest(rootDraft),
			},
			{
				ID: partialRevA, PublicationID: partialPub, ProjectID: project, Kind: "prompt",
				Labels: []string{"production"}, LabelWeights: map[string]int{"production": 50},
				Definition: partialDraftA, Digest: agent.DraftDigest(partialDraftA),
			},
			{
				ID: partialRevB, PublicationID: partialPub, ProjectID: project, Kind: "prompt",
				Labels: []string{"production"}, LabelWeights: map[string]int{"production": 50},
				Definition: partialDraftB, Digest: agent.DraftDigest(partialDraftB),
			},
		},
	}

	scope := publishedprompt.Scope{
		Snapshot:     snapshot.ReadOnly(),
		MaxBodyBytes: installed,
		Admit:        func(*routing.Route) *fault.Error { return nil },
		AffinityKey:  "user-affinity-123",
	}
	body := `{"model":"team-chat","olp_prompt":{"id":"` + publication + `","label":"production","variables":{"name":"Ada"}}}`
	first, _, e := publishedprompt.Expand(scope, wire.Chat, source(t, wire.Chat, body), "")
	if e != nil {
		t.Fatalf("expand failed: %s", e.Message)
	}
	second, _, e := publishedprompt.Expand(scope, wire.Chat, source(t, wire.Chat, body), "")
	if e != nil {
		t.Fatalf("second expand failed: %s", e.Message)
	}
	if first.Raw() != second.Raw() {
		t.Fatalf("weighted partial selection was not deterministic for same affinity key")
	}
	out := first.Raw()
	if !containsAll(out, "Pinned=Rubric-A(formal)", "Hello Ada (verbose)") {
		t.Fatalf("unexpected expanded output: %s", out)
	}

	// Type mismatch on boolean variable returns 400 invalid request.
	badBody := `{"model":"team-chat","olp_prompt":{"id":"` + publication + `","label":"production","variables":{"name":"Ada","verbose":"yes"}}}`
	if _, _, e := publishedprompt.Expand(scope, wire.Chat, source(t, wire.Chat, badBody), ""); e == nil {
		t.Fatal("expected error for invalid boolean variable")
	}
}

func containsAll(haystack string, needles ...string) bool {
	for _, needle := range needles {
		found := false
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
