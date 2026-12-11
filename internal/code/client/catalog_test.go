package client

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func TestCatalogReachesPaidModelPoolFallback(t *testing.T) {
	t.Parallel()
	route := code.Route{
		Enabled: true, RevisionID: "revision", Slug: "route", Models: []string{"native-a", "native-b"},
		ModelRewriting: true, Aliases: map[string]string{"pool": "native-a"},
		ModelPools:        map[string][]string{"pool": {"native-a", "native-b"}},
		PaidParticipation: true, InitialRecoveryAttempts: 1,
		PaidFallbackTargets: map[string]code.PaidTarget{"native-b": {}},
	}
	offers := Offers{{PaidProtocol: code.ProtocolResponses, PaidStreaming: true, Models: []string{"native-b"}}}
	fallback, err := route.PaidFallbackModel(code.Operation{Model: "pool"}, nil)
	if err != nil || fallback == nil || fallback.Model != "native-b" {
		t.Fatalf("paid fallback = %+v, error = %v", fallback, err)
	}
	pool := func(route code.Route, offers Offers) *code.Model {
		models := Catalog(route, offers)
		index := slices.IndexFunc(models, func(model code.Model) bool { return model.ID == "pool" })
		if index < 0 {
			return nil
		}
		return &models[index]
	}
	model := pool(route, offers)
	if model == nil || !model.Paid || !slices.Contains(model.Clients, adapter.ClientCodex) || len(model.Capabilities) != 1 || model.Capabilities[0].Protocol != code.ProtocolResponses {
		t.Fatalf("pool catalog entry = %+v", model)
	}
	configuration, err := Generate(route, offers, Request{GatewayURL: "http://localhost:4000", Client: adapter.ClientCodex, Model: "pool"})
	if err != nil || configuration.Model != "pool" || !slices.Contains(configuration.PaidModels, "pool") || !strings.Contains(configuration.Configuration, "supports_websockets = false") {
		t.Fatalf("client configuration = %+v, error = %v", configuration, err)
	}
	missing := pool(route, nil)
	if missing != nil {
		t.Fatalf("unavailable paid target advertised: %+v", missing)
	}
	withoutRecovery := route
	withoutRecovery.InitialRecoveryAttempts = 0
	if model := pool(withoutRecovery, offers); model != nil {
		t.Fatalf("disabled fallback advertised: %+v", model)
	}
	withoutPool := route
	withoutPool.ModelPools = nil
	if model := pool(withoutPool, offers); model != nil {
		t.Fatalf("unreachable alternate advertised: %+v", model)
	}
	earlierFallback := route
	earlierFallback.PaidFallbackTargets = map[string]code.PaidTarget{"native-a": {}, "native-b": {}}
	if model := pool(earlierFallback, offers); model != nil {
		t.Fatalf("unselected alternate advertised: %+v", model)
	}
	messageOffers := Offers{{PaidProtocol: code.ProtocolMessages, PaidStreaming: true, Models: []string{"native-b"}}}
	messageModel := pool(route, messageOffers)
	if messageModel == nil || slices.Contains(messageModel.Clients, adapter.ClientCodex) || !slices.Contains(messageModel.Clients, adapter.ClientClaudeCode) {
		t.Fatalf("messages paid fallback = %+v", messageModel)
	}
	if _, err := Generate(route, messageOffers, Request{GatewayURL: "http://localhost:4000", Client: adapter.ClientCodex, Model: "pool"}); err == nil {
		t.Fatal("unsupported client accepted for paid fallback")
	}
	withoutStreaming := Offers{{PaidProtocol: code.ProtocolResponses, Models: []string{"native-b"}}}
	if model := pool(route, withoutStreaming); model == nil || len(model.Clients) != 0 {
		t.Fatalf("non-streaming paid fallback clients = %+v", model)
	}
	withSubscription := slices.Concat(offers, Offers{{Adapter: code.AdapterCodex, Models: []string{"native-a"}}})
	configuration, err = Generate(route, withSubscription, Request{GatewayURL: "http://localhost:4000", Client: adapter.ClientCodex, Model: "pool"})
	if err != nil || !strings.Contains(configuration.Configuration, "supports_websockets = true") {
		t.Fatalf("subscription client configuration = %+v, error = %v", configuration, err)
	}
}

func TestOpenCodePaidConfigurationsReachAdvertisedOperations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		protocol code.Protocol
		sdk      string
	}{
		{code.ProtocolMessages, "@ai-sdk/anthropic"},
		{code.ProtocolResponses, "@ai-sdk/openai"},
		{code.ProtocolChat, "@ai-sdk/openai-compatible"},
	} {
		t.Run(string(test.protocol), func(t *testing.T) {
			protocol := test.protocol
			route := code.Route{Enabled: true, RevisionID: "revision", Slug: "paid", Models: []string{"paid-model"}, PaidParticipation: true, PaidTargets: map[string]code.PaidTarget{"paid-model": {}}}
			offers := Offers{{PaidProtocol: protocol, PaidStreaming: true, Models: []string{"paid-model"}}}
			configuration, err := Generate(route, offers, Request{GatewayURL: "https://gateway.example.test/prefix", Client: adapter.ClientOpenCode, Model: "paid-model"})
			if err != nil {
				t.Fatal(err)
			}
			var document struct {
				Model    string `json:"model"`
				Provider map[string]struct {
					Models map[string]struct {
						Provider struct {
							NPM string `json:"npm"`
						} `json:"provider"`
					} `json:"models"`
					Options struct {
						BaseURL string `json:"baseURL"`
					} `json:"options"`
				} `json:"provider"`
			}
			if err := json.Unmarshal([]byte(configuration.Configuration), &document); err != nil {
				t.Fatal(err)
			}
			provider, model, found := strings.Cut(document.Model, "/")
			if !found {
				t.Fatalf("unqualified model %q", document.Model)
			}
			if sdk := document.Provider[provider].Models[model].Provider.NPM; sdk != test.sdk {
				t.Fatalf("model SDK %q, want %q", sdk, test.sdk)
			}
			capability, _ := paidCapability(protocol, true)
			// SDK endpoint composition was captured with @ai-sdk/anthropic 4.0.102 on 2026-11-12.
			// https://www.npmjs.com/package/@ai-sdk/anthropic/v/4.0.102
			operation := strings.TrimPrefix(capability.Path, "v1/")
			requestURL, err := url.Parse(strings.TrimRight(document.Provider[provider].Options.BaseURL, "/") + "/" + operation)
			if err != nil {
				t.Fatal(err)
			}
			requestPath := requestURL.Path
			expectedPath := "/prefix" + route.BasePath() + "/" + capability.Path
			if requestPath != expectedPath {
				t.Fatalf("generated SDK request path %q, advertised gateway path %q", requestPath, expectedPath)
			}
			endpoint, ok := adapter.ForPath(strings.TrimPrefix(requestPath, "/prefix"+route.BasePath()+"/"))
			if !ok || endpoint.Protocol != protocol {
				t.Fatalf("generated request is not recognized for protocol %q", protocol)
			}
		})
	}
}

func TestGenerateRejectsGatewayURLQueries(t *testing.T) {
	t.Parallel()
	route := code.Route{Enabled: true, RevisionID: "revision", Slug: "paid", Models: []string{"paid-model"}, PaidParticipation: true, PaidTargets: map[string]code.PaidTarget{"paid-model": {}}}
	offers := Offers{{PaidProtocol: code.ProtocolMessages, PaidStreaming: true, Models: []string{"paid-model"}}}
	for _, test := range []struct {
		name string
		url  string
	}{
		{"empty query", "https://gateway.example.test/prefix?"},
		{"nonempty query", "https://gateway.example.test/prefix?debug=true"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := Generate(route, offers, Request{GatewayURL: test.url, Client: adapter.ClientOpenCode, Model: "paid-model"})
			problem, ok := httpkit.ProblemFor(err)
			if !ok || problem.Code != "validation_failed" || problem.Field != "gateway_url" {
				t.Fatalf("Generate with gateway URL %q returned %v, want gateway_url validation error", test.url, err)
			}
		})
	}
}

func TestTranslatedClaudeClientConfigurations(t *testing.T) {
	t.Parallel()
	route := code.Route{Enabled: true, RevisionID: "revision", Slug: "coding", Translation: true, Models: []string{"claude-model", "codex-model"}}
	offers := Offers{{Adapter: code.AdapterClaude, Models: []string{"claude-model"}}, {Adapter: code.AdapterCodex, Models: []string{"codex-model"}}}
	codex, err := Generate(route, offers, Request{Client: adapter.ClientCodex, Model: "claude-model", GatewayURL: "http://localhost"})
	if err != nil || !strings.Contains(codex.Configuration, "supports_websockets = false") {
		t.Fatalf("Codex configuration = %q, error = %v", codex.Configuration, err)
	}
	openCode, err := Generate(route, offers, Request{Client: adapter.ClientOpenCode, Model: "claude-model", GatewayURL: "http://localhost"})
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Model    string
		Provider map[string]json.RawMessage
	}
	if err := json.Unmarshal([]byte(openCode.Configuration), &document); err != nil {
		t.Fatal(err)
	}
	if _, ok := document.Provider["olp-claude"]; !ok || document.Model != "olp-claude/claude-model" {
		t.Fatalf("OpenCode configuration = %s", openCode.Configuration)
	}
	goRoute := code.Route{Enabled: true, RevisionID: "revision", Slug: "coding", Translation: true, Models: []string{"glm-model"}}
	if _, err := Generate(goRoute, Offers{{Adapter: code.AdapterOpenCodeGo, Models: []string{"glm-model"}}}, Request{Client: adapter.ClientClaudeCode, Model: "glm-model", GatewayURL: "http://localhost"}); err != nil {
		t.Fatalf("Claude Code for an OpenCode Go Chat model: %v", err)
	}
}

func TestRouteInstructionsDescribeEveryPublishedPolicy(t *testing.T) {
	t.Parallel()
	route := code.Route{Enabled: true, RevisionID: "revision", Slug: "coding", ModelRewriting: true, Aliases: map[string]string{"fast": "codex-model"}, ModelPools: map[string][]string{"codex-model": {"other-model"}}, Models: []string{"codex-model", "other-model"}}
	generated, err := Generate(route, Offers{{Adapter: code.AdapterCodex, Models: []string{"codex-model", "other-model"}}}, Request{Client: adapter.ClientCodex, Model: "codex-model", GatewayURL: "http://localhost"})
	if err != nil {
		t.Fatal(err)
	}
	for _, policy := range []string{"aliases rewrite", "model pools permit"} {
		if !strings.Contains(generated.Instructions, policy) {
			t.Errorf("instructions %q miss %q", generated.Instructions, policy)
		}
	}
}
