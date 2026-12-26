package portkey_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/portkey"
	"github.com/tyk-swe/olp/internal/promotion/provider"
	"github.com/tyk-swe/olp/internal/promotion/route"
)

func validateDocument(t *testing.T, doc contract.ConfigurationDocument) {
	t.Helper()
	names := promotion.NamesOf(doc)
	if _, err := provider.ParseAll(doc.Providers, names, provider.Deps{Egress: &egress.Policy{}}); err != nil {
		t.Fatalf("provider.ParseAll() failed: %v", err)
	}
	if _, err := route.Parse(doc); err != nil {
		t.Fatalf("route.Parse() failed: %v", err)
	}
}

func TestTranslateSingleProviderWithSecretsAndUnsupportedDirectives(t *testing.T) {
	t.Parallel()

	raw := `{
		"provider": "openai",
		"api_key": "sk-openai-secret-do-not-echo",
		"virtual_key": "vk-portkey-secret-do-not-echo",
		"override_params": {
			"model": "gpt-4o",
			"temperature": 0.2
		},
		"retry": {
			"attempts": 3,
			"on_status_codes": [429, 500, 503],
			"use_retry_after_header": true
		},
		"request_timeout": 45000,
		"cache": { "mode": "semantic" },
		"before_request_hooks": [{ "id": "hook-1" }],
		"after_request_hooks": [{ "id": "hook-2" }],
		"guardrails": [{ "id": "guard-1" }]
	}`

	res, err := portkey.Translate(raw)
	if err != nil {
		t.Fatalf("Translate() error = %v", err)
	}
	validateDocument(t, res.Document)

	if len(res.Document.Providers) != 1 || len(res.Document.Routes) != 1 {
		t.Fatalf("providers=%d routes=%d, want 1 and 1", len(res.Document.Providers), len(res.Document.Routes))
	}

	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk-openai-secret-do-not-echo", "vk-portkey-secret-do-not-echo"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("translated response leaked raw secret %q", secret)
		}
	}

	if len(res.RequiredCredentials) != 1 || res.RequiredCredentials[0].CredentialRef != "openai/primary" || !res.RequiredCredentials[0].InlineSecretStripped {
		t.Errorf("unexpected required_credentials: %+v", res.RequiredCredentials)
	}

	r := res.Document.Routes[0]
	if r.Slug != "gpt-4o" || r.OverallTimeoutMs != 45000 || r.MaxAttempts != 4 {
		t.Errorf("unexpected route: slug=%q timeout=%d maxAttempts=%d", r.Slug, r.OverallTimeoutMs, r.MaxAttempts)
	}
	if r.Retry == nil || (*r.Retry)["rate_limit"].MaxRetries != 3 || (*r.Retry)["upstream_server"].MaxRetries != 3 {
		t.Errorf("unexpected retry: %+v", r.Retry)
	}

	warnByPath := make(map[string]contract.PortkeyImportWarning)
	for _, w := range res.Warnings {
		warnByPath[w.Path] = w
	}
	for path, wantCode := range map[string]string{
		"api_key":                     "inline_secret_stripped",
		"virtual_key":                 "inline_secret_stripped",
		"cache":                       "unsupported_key",
		"before_request_hooks":        "unsupported_key",
		"after_request_hooks":         "unsupported_key",
		"guardrails":                  "unsupported_key",
		"override_params.temperature": "unsupported_key",
	} {
		w, ok := warnByPath[path]
		if !ok || w.Code != wantCode {
			t.Errorf("warning[%q] = %+v, want code %q (all: %+v)", path, w, wantCode, res.Warnings)
		}
	}
}

func TestTranslateLoadbalanceWithFractionalWeights(t *testing.T) {
	t.Parallel()

	raw := `{
		"name": "prod-chat",
		"strategy": { "mode": "loadbalance" },
		"targets": [
			{
				"provider": "openai",
				"api_key": "sk-1",
				"weight": 0.7,
				"override_params": { "model": "gpt-4o" }
			},
			{
				"provider": "anthropic",
				"api_key": "sk-2",
				"weight": 0.3,
				"override_params": { "model": "claude-3-5-sonnet-20241022" }
			}
		]
	}`

	res, err := portkey.Translate(raw)
	if err != nil {
		t.Fatalf("Translate() error = %v", err)
	}
	validateDocument(t, res.Document)

	if len(res.Document.Providers) != 2 || len(res.Document.Routes) != 1 {
		t.Fatalf("providers=%d routes=%d", len(res.Document.Providers), len(res.Document.Routes))
	}
	r := res.Document.Routes[0]
	if r.Slug != "prod-chat" || len(r.Targets) != 2 {
		t.Fatalf("route = %+v", r)
	}
	if r.Targets[0].Weight != 70 || r.Targets[1].Weight != 30 {
		t.Errorf("weights = [%d, %d], want [70, 30]", r.Targets[0].Weight, r.Targets[1].Weight)
	}
	if r.Targets[0].Priority != 0 || r.Targets[1].Priority != 0 {
		t.Errorf("priorities = [%d, %d], want [0, 0]", r.Targets[0].Priority, r.Targets[1].Priority)
	}
}

func TestTranslateFallbackChainAndCloudProviders(t *testing.T) {
	t.Parallel()

	raw := `{
		"strategy": { "mode": "fallback", "on_status_codes": [429] },
		"targets": [
			{
				"provider": "azure-openai",
				"resource_name": "my-azure",
				"deployment_id": "gpt4-prod",
				"api_version": "2024-10-21",
				"api_key": "sk-azure-secret"
			},
			{
				"provider": "bedrock",
				"aws_region": "us-west-2",
				"aws_access_key_id": "AKIASECRET",
				"aws_secret_access_key": "SECRETACCESSKEY",
				"override_params": { "model": "anthropic.claude-3-sonnet-20240229-v1:0" }
			},
			{
				"provider": "vertex-ai",
				"vertex_project_id": "my-gcp-project",
				"vertex_region": "us-central1",
				"vertex_service_account_json": { "type": "service_account", "private_key": "PRIVATE-KEY-DO-NOT-ECHO" },
				"override_params": { "model": "gemini-2.5-pro" }
			},
			{
				"provider": "groq",
				"custom_host": "https://api.groq.com/openai/v1",
				"api_key": "gsk-secret",
				"override_params": { "model": "llama-3.1-70b" }
			}
		]
	}`

	res, err := portkey.Translate(raw)
	if err != nil {
		t.Fatalf("Translate() error = %v", err)
	}
	validateDocument(t, res.Document)

	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"sk-azure-secret", "AKIASECRET", "SECRETACCESSKEY", "PRIVATE-KEY-DO-NOT-ECHO", "gsk-secret"} {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("leaked raw secret %q", secret)
		}
	}

	if len(res.Document.Providers) != 4 || len(res.Document.Routes) != 4 {
		t.Fatalf("providers=%d routes=%d, want 4 and 4", len(res.Document.Providers), len(res.Document.Routes))
	}

	var primary *contract.ConfigurationRouteEntry
	for i := range res.Document.Routes {
		if res.Document.Routes[i].Slug == "gpt4-prod" {
			primary = &res.Document.Routes[i]
			break
		}
	}
	if primary == nil || primary.Fallbacks == nil || len(*primary.Fallbacks) != 3 {
		t.Fatalf("primary route fallbacks = %+v, want 3", primary)
	}
	if (*primary.Fallbacks)[0].On[0] != "rate_limit" {
		t.Errorf("fallback condition = %v, want rate_limit", (*primary.Fallbacks)[0].On)
	}
}

func TestTranslateFallbackLimitAndNestedStrategyWarnings(t *testing.T) {
	t.Parallel()

	raw := `{
		"strategy": { "mode": "fallback" },
		"targets": [
			{
				"strategy": { "mode": "loadbalance" },
				"targets": [
					{ "provider": "openai", "override_params": { "model": "gpt-4o" }, "weight": 2 },
					{ "provider": "anthropic", "override_params": { "model": "claude-3-5-sonnet" }, "weight": 1 },
					{
						"strategy": { "mode": "fallback" },
						"targets": [{ "provider": "openai", "override_params": { "model": "gpt-4o-mini" } }]
					}
				]
			},
			{ "provider": "openai", "override_params": { "model": "fb-1" } },
			{ "provider": "openai", "override_params": { "model": "fb-2" } },
			{ "provider": "openai", "override_params": { "model": "fb-3" } },
			{ "provider": "openai", "override_params": { "model": "fb-4" } },
			{ "provider": "openai", "override_params": { "model": "fb-5-exceeds-limit" } }
		]
	}`

	res, err := portkey.Translate(raw)
	if err != nil {
		t.Fatalf("Translate() error = %v", err)
	}
	validateDocument(t, res.Document)

	codes := make(map[string]string)
	for _, w := range res.Warnings {
		codes[w.Path] = w.Code
	}
	if codes["targets[0].targets[2].strategy"] != "nested_strategy_unsupported" {
		t.Errorf("missing nested_strategy_unsupported warning; got %+v", res.Warnings)
	}
	if codes["targets[5]"] != "fallback_limit_exceeded" {
		t.Errorf("missing fallback_limit_exceeded warning; got %+v", res.Warnings)
	}
}

func TestTranslateRejectsInvalidJSONAndMissingFields(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"empty", "   "},
		{"invalid json", "{bad"},
		{"array root", "[]"},
		{"missing provider", `{"override_params":{"model":"gpt-4o"}}`},
		{"virtual_key without provider", `{"virtual_key":"vk-123","override_params":{"model":"gpt-4o"}}`},
		{"missing model", `{"provider":"openai"}`},
		{"empty targets", `{"strategy":{"mode":"fallback"},"targets":[]}`},
		{"unsupported provider without custom_host", `{"provider":"groq","override_params":{"model":"llama-3"}}`},
		{"vertex without project", `{"provider":"vertex-ai","override_params":{"model":"gemini-2.5-pro"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := portkey.Translate(tc.raw)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			prob, ok := errors.AsType[*problem.Problem](err)
			if !ok || prob.Status != 422 {
				t.Errorf("expected 422 *problem.Problem, got %T: %v", err, err)
			}
		})
	}
}
