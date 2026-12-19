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
