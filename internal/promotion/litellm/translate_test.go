package litellm_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/promotion/litellm"
	"github.com/tyk-swe/olp/internal/promotion/provider"
	"github.com/tyk-swe/olp/internal/promotion/route"
)

func TestTranslateProvidersModelsRoutesAndWarnings(t *testing.T) {
	t.Parallel()

	raw := `
model_list:
  - model_name: gpt-4o
    litellm_params:
      model: openai/gpt-4o
      api_key: os.environ/OPENAI_API_KEY
  - model_name: claude-3-5-sonnet
    litellm_params:
      model: anthropic/claude-3-5-sonnet-20241022
      api_key: os.environ/ANTHROPIC_API_KEY
  - model_name: azure-gpt4
    litellm_params:
      model: azure/gpt4-prod
      api_base: https://my-resource.openai.azure.com
      api_version: 2024-10-21
      api_key: sk-azure-secret-do-not-echo
  - model_name: bedrock-claude
    litellm_params:
      model: bedrock/anthropic.claude-3-sonnet-20240229-v1:0
      aws_region_name: us-west-2
  - model_name: vertex-gemini
    litellm_params:
      model: vertex_ai/gemini-2.5-pro
      vertex_project: my-gcp-project
      vertex_location: us-central1
      vertex_credentials: os.environ/GOOGLE_APPLICATION_CREDENTIALS
  - model_name: custom-vllm
    litellm_params:
      model: hosted_vllm/llama-3.1-70b
      api_base: https://vllm.example.com/v1
      api_key: os.environ/VLLM_KEY
      rpm: 120

router_settings:
  timeout: 45
  num_retries: 2
  retry_after: 1
  redis_host: redis.internal
  fallbacks:
    - gpt-4o: ["claude-3-5-sonnet", "azure-gpt4"]
  context_window_fallbacks:
    - gpt-4o: ["vertex-gemini"]

general_settings:
  master_key: sk-master-secret-1234
  database_url: postgres://user:pass@db.internal/litellm

litellm_settings:
  callbacks: ["langfuse"]
`

	res, err := litellm.Translate(raw)
	if err != nil {
		t.Fatalf("Translate() error = %v", err)
	}

	if res.Document.ApiVersion != contract.ConfigurationDocumentApiVersionOpenllmproxyDevconfigv2 {
		t.Fatalf("ApiVersion = %q", res.Document.ApiVersion)
	}
	if len(res.Document.Providers) != 6 {
		t.Fatalf("providers count = %d, want 6", len(res.Document.Providers))
	}
	if len(res.Document.Routes) != 6 {
		t.Fatalf("routes count = %d, want 6", len(res.Document.Routes))
	}

	// Verify the entire serialized output never leaks raw inline secrets.
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	body := string(encoded)
	for _, secret := range []string{"sk-azure-secret-do-not-echo", "sk-master-secret-1234", "postgres://user:pass@db.internal/litellm"} {
		if strings.Contains(body, secret) {
			t.Errorf("translated response leaked raw secret %q", secret)
		}
	}

	// Verify the generated document validates cleanly through native OLP promotion parsers!
	names := promotion.NamesOf(res.Document)
	policy := &egress.Policy{}
	if _, err := provider.ParseAll(res.Document.Providers, names, provider.Deps{Egress: policy}); err != nil {
		t.Fatalf("provider.ParseAll() failed on translated document: %v", err)
	}
	if _, err := route.Parse(res.Document); err != nil {
		t.Fatalf("route.Parse() failed on translated document: %v", err)
	}

	// Verify required credentials include env-backed and inline-stripped slots (excluding bedrock default_chain).
	credRefs := make(map[string]contract.LiteLLMCredentialSlot)
	for _, cred := range res.RequiredCredentials {
		credRefs[cred.CredentialRef] = cred
	}
	if got, ok := credRefs["openai/primary"]; !ok || got.SourceEnv == nil || *got.SourceEnv != "OPENAI_API_KEY" || got.InlineSecretStripped {
		t.Errorf("unexpected openai credential slot: %+v", got)
	}
	if got, ok := credRefs["azure-gpt4-prod/primary"]; !ok || !got.InlineSecretStripped || got.SourceEnv != nil {
		t.Errorf("unexpected azure credential slot: %+v", got)
	}
	if _, ok := credRefs["bedrock/primary"]; ok {
		t.Errorf("bedrock with default_chain should not require a credential slot")
	}

	// Verify gpt-4o route has timeout, retry, and fallbacks.
	var gptRoute *contract.ConfigurationRouteEntry
	for i := range res.Document.Routes {
		if res.Document.Routes[i].Slug == "gpt-4o" {
			gptRoute = &res.Document.Routes[i]
			break
		}
	}
	if gptRoute == nil {
		t.Fatal("gpt-4o route missing")
	}
	if gptRoute.OverallTimeoutMs != 45000 {
		t.Errorf("OverallTimeoutMs = %d, want 45000", gptRoute.OverallTimeoutMs)
	}
	if gptRoute.Retry == nil || (*gptRoute.Retry)["connect"].MaxRetries != 2 || (*gptRoute.Retry)["connect"].BaseBackoffMs != 1000 {
		t.Errorf("unexpected retry policy: %+v", gptRoute.Retry)
	}
	if gptRoute.Fallbacks == nil || len(*gptRoute.Fallbacks) != 3 {
		t.Fatalf("fallbacks = %+v, want 3", gptRoute.Fallbacks)
	}

	// Verify unsupported directives are surfaced with YAML paths.
	warnPaths := make(map[string]contract.LiteLLMImportWarning)
	for _, w := range res.Warnings {
		warnPaths[w.Path] = w
	}
	for _, wantPath := range []string{
		"general_settings.master_key",
		"general_settings.database_url",
		"litellm_settings.callbacks",
		"router_settings.redis_host",
		"model_list[2].litellm_params.api_key",
		"model_list[5].litellm_params.rpm",
	} {
		if _, ok := warnPaths[wantPath]; !ok {
			t.Errorf("missing warning for path %q; got %+v", wantPath, res.Warnings)
		}
	}
}

func TestTranslateGroupsMultiTargetRouteAndSharedProvider(t *testing.T) {
	t.Parallel()

	raw := `
model_list:
  - model_name: prod-chat
    litellm_params:
      model: openai/gpt-4o
      api_key: os.environ/OPENAI_API_KEY
      weight: 3
      order: 0
  - model_name: prod-chat
    litellm_params:
      model: openai/gpt-4o-mini
      api_key: os.environ/OPENAI_API_KEY
      weight: 1
      order: 1
`
	res, err := litellm.Translate(raw)
	if err != nil {
		t.Fatalf("Translate() error = %v", err)
	}
	if len(res.Document.Providers) != 1 {
		t.Fatalf("providers = %d, want 1 shared openai provider", len(res.Document.Providers))
	}
	if len(res.Document.Providers[0].Models) != 2 {
		t.Fatalf("models = %d, want 2", len(res.Document.Providers[0].Models))
	}
	if len(res.Document.Routes) != 1 || len(res.Document.Routes[0].Targets) != 2 {
		t.Fatalf("routes = %+v", res.Document.Routes)
	}
	if res.Document.Routes[0].Targets[0].Weight != 3 || res.Document.Routes[0].Targets[1].Priority != 1 {
		t.Errorf("targets = %+v", res.Document.Routes[0].Targets)
	}
}

func TestTranslateRejectsInvalidYAMLWithLineContext(t *testing.T) {
	t.Parallel()

	_, err := litellm.Translate("model_list:\n  - model_name: gpt-4o\n    litellm_params: [\n")
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
	prob, ok := errors.AsType[*problem.Problem](err)
	if !ok {
		t.Fatalf("expected *problem.Problem, got %T: %v", err, err)
	}
	if prob.Status != 422 || prob.Field != "yaml" || !strings.Contains(prob.Detail, "line") {
		t.Errorf("problem = %+v, want 422 on yaml with line context", prob)
	}
}

func TestTranslateRejectsEmptyAndMissingModelList(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		yaml string
	}{
		{"empty", "   "},
		{"scalar", "just-a-string"},
		{"no model_list", "general_settings:\n  master_key: sk-test\n"},
		{"empty model_list", "model_list: []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := litellm.Translate(tc.yaml); err == nil {
				t.Errorf("expected error for %s", tc.name)
			}
		})
	}
}
