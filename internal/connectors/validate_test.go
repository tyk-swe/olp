package connectors_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func upstreamRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	return httptest.NewRequest(http.MethodPost, target, nil)
}

func changed(c connectors.Config, change func(*connectors.Config)) connectors.Config {
	change(&c)
	return c
}

func validConfigs() map[string]connectors.Config {
	return map[string]connectors.Config{
		"openai":     direct(connectors.KindOpenAI, "openai-chat", "https://openai.example/v1"),
		"compatible": direct(connectors.KindOpenAICompatible, "compatible-chat", "https://compatible.example/v1"),
		"anthropic":  direct(connectors.KindAnthropic, "anthropic-messages", "https://anthropic.example"),
		"gemini":     direct(connectors.KindGemini, "gemini-generation", "https://gemini.example/v1beta"),
		"azure":      changed(azure("azure-legacy-chat"), func(c *connectors.Config) { c.Deployment = "dep-1" }),
		"azure v1":   direct(connectors.KindAzureOpenAI, "azure-v1-chat", "https://fixture.openai.azure.com"),
		"vertex":     vertex("vertex-gemini"),
		"bedrock":    amazon(connectors.KindBedrock, "bedrock-converse"),
		"sagemaker":  amazon(connectors.KindSageMaker, "sagemaker-openai-chat"),
		"search": changed(direct(connectors.KindOpenAICompatible, "brave-search", "https://search.example"), func(c *connectors.Config) {
			c.VendorID = "brave"
		}),
		"watsonx": {
			Kind: connectors.KindWatsonx, AuthMode: connectors.AuthIBMIAM, ProfileID: "watsonx-chat", ProfileRevision: connectors.ProfileRevision,
			CloudRegion: "us-south", CloudProject: vertexProject,
			Endpoint: "https://us-south.ml.cloud.ibm.com",
		},
	}
}

func TestChatBindingOverridesProviderTokenLimitAcrossAliases(t *testing.T) {
	t.Parallel()
	defaults := func(name, value string) map[string]connectors.DefaultSet {
		return map[string]connectors.DefaultSet{
			"generation": {Dialect: "openai-chat", Values: map[string]json.RawMessage{name: json.RawMessage(value)}},
		}
	}
	for _, tc := range []struct{ provider, binding string }{
		{"max_tokens", "max_completion_tokens"},
		{"max_completion_tokens", "max_tokens"},
	} {
		t.Run(tc.binding, func(t *testing.T) {
			cfg := validConfigs()["openai"]
			cfg.OperationDefaults = defaults(tc.provider, "64")
			cfg.Bindings = map[string]connectors.Binding{"m": {Defaults: defaults(tc.binding, "32")}}
			values, origins, err := cfg.DefaultsFor("generation", "m")
			if err != nil {
				t.Fatal(err)
			}
			if len(values) != 1 || string(values[tc.binding]) != "32" {
				t.Errorf("defaults = %s, want only %s set to 32", values, tc.binding)
			}
			want := connectors.DefaultProvenance{Pointer: "/" + tc.binding, Source: "binding_default", Dialect: "openai-chat"}
			if len(origins) != 1 || origins[0] != want {
				t.Errorf("origins = %+v, want only %+v", origins, want)
			}
		})
	}
}

func TestValidateAcceptsAConfigurationThatFitsItsProfile(t *testing.T) {
	t.Parallel()
	valid := validConfigs()
	profile, err := valid["anthropic"].Profile()
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]connectors.Config{
		"a header off the allowlist":        changed(valid["openai"], func(c *connectors.Config) { c.SemanticHeaders = map[string]string{"X-Other": "1"} }),
		"another anthropic version":         changed(valid["anthropic"], func(c *connectors.Config) { c.SemanticHeaders = map[string]string{"Anthropic-Version": "2020-01-01"} }),
		"an unknown gemini error format":    changed(valid["gemini"], func(c *connectors.Config) { c.QuerySettings = map[string]string{"$xgafv": "3"} }),
		"another azure api version":         changed(valid["azure"], func(c *connectors.Config) { c.QuerySettings = map[string]string{"api-version": "2020-01-01"} }),
		"a query setting off the allowlist": changed(valid["openai"], func(c *connectors.Config) { c.QuerySettings = map[string]string{"api-version": "1"} }),
		"missing profile":                   changed(valid["openai"], func(c *connectors.Config) { c.ProfileID = ""; c.ProfileRevision = "" }),
		"missing profile revision":          changed(valid["openai"], func(c *connectors.Config) { c.ProfileRevision = "" }),
		"an azure endpoint with a path":     changed(valid["azure"], func(c *connectors.Config) { c.Endpoint += "/openai" }),
		"a vertex endpoint off google": changed(valid["vertex"], func(c *connectors.Config) {
			c.Endpoint = "https://vertex.example:8443/v1"
			c.CloudProject = "Example.com:legacy_Project"
		}),
		"a sagemaker endpoint with a path": changed(valid["sagemaker"], func(c *connectors.Config) { c.Endpoint += "/endpoints" }),
		"custom search version":            {Kind: connectors.KindAzureAISearch, AuthMode: connectors.AuthAPIKey, Endpoint: "https://search.example", APIVersion: "custom"},
		"an anthropic beta header": changed(valid["anthropic"], func(c *connectors.Config) {
			c.SemanticHeaders = map[string]string{"Anthropic-Beta": "files-api-2025-04-14"}
		}),
		"the dialect's anthropic version": changed(valid["anthropic"], func(c *connectors.Config) {
			c.SemanticHeaders = map[string]string{"Anthropic-Version": profile.DialectRevision}
		}),
		"a gemini error format": changed(valid["gemini"], func(c *connectors.Config) { c.QuerySettings = map[string]string{"$xgafv": "2"} }),
		"the provider's azure api version": changed(valid["azure"], func(c *connectors.Config) {
			c.QuerySettings = map[string]string{"api-version": c.APIVersion}
		}),
		"a media-only compatible vendor": changed(valid["compatible"], func(c *connectors.Config) {
			c.VendorID = "stability"
		}),
	}
	for name, config := range valid {
		cases[name] = config
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := config.Validate(&egress.Policy{}); err != nil {
				t.Errorf("Validate refused a fitting configuration: %v", err)
			}
		})
	}
}

func TestValidateRefusesAConfigurationOutsideItsProfile(t *testing.T) {
	t.Parallel()
	valid := validConfigs()
	cases := map[string]connectors.Config{
		"host override":                        changed(valid["openai"], func(c *connectors.Config) { c.SemanticHeaders = map[string]string{"hOsT": "other.example"} }),
		"framing override":                     changed(valid["openai"], func(c *connectors.Config) { c.SemanticHeaders = map[string]string{"Transfer-Encoding": "chunked"} }),
		"an unknown profile":                   changed(valid["openai"], func(c *connectors.Config) { c.ProfileID = "openai-unknown" }),
		"a stale profile revision":             changed(valid["openai"], func(c *connectors.Config) { c.ProfileRevision = "0" }),
		"a profile of another kind":            changed(valid["openai"], func(c *connectors.Config) { c.Kind = connectors.KindAnthropic }),
		"authentication off the list":          changed(valid["openai"], func(c *connectors.Config) { c.AuthMode = connectors.AuthADC }),
		"an unreviewed search vendor":          changed(valid["search"], func(c *connectors.Config) { c.VendorID = "" }),
		"a dialect the vendor does not speak":  changed(valid["compatible"], func(c *connectors.Config) { c.VendorID = "cohere-native-v2" }),
		"an azure api version that is no date": changed(valid["azure"], func(c *connectors.Config) { c.APIVersion = "latest" }),
		"azure without a deployment":           changed(valid["azure"], func(c *connectors.Config) { c.Deployment = "" }),
		"vertex without a project":             changed(valid["vertex"], func(c *connectors.Config) { c.CloudProject = "" }),
		"bedrock without a region":             changed(valid["bedrock"], func(c *connectors.Config) { c.CloudRegion = "" }),
		"watsonx without a project":            changed(valid["watsonx"], func(c *connectors.Config) { c.CloudProject = "" }),
		"cloud context on a direct connector":  changed(valid["openai"], func(c *connectors.Config) { c.CloudRegion = "us-east-1" }),
		"an endpoint that is no url":           changed(valid["openai"], func(c *connectors.Config) { c.Endpoint = "openai.example" }),
	}
	for name, config := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := config.Validate(&egress.Policy{}); err == nil {
				t.Error("Validate accepted a configuration outside its profile")
			}
		})
	}
}

func TestApplySemanticSendsTheProfileHeadersAndQuerySettings(t *testing.T) {
	t.Parallel()
	valid := validConfigs()
	anthropic := changed(valid["anthropic"], func(c *connectors.Config) {
		c.SemanticHeaders = map[string]string{"Anthropic-Beta": "files-api-2025-04-14"}
	})
	gemini := changed(valid["gemini"], func(c *connectors.Config) { c.QuerySettings = map[string]string{"$xgafv": "2"} })

	t.Run("anthropic names the dialect revision and the configured beta", func(t *testing.T) {
		t.Parallel()
		req := upstreamRequest(t, "https://anthropic.example/messages")
		if err := anthropic.ApplySemantic(req); err != nil {
			t.Fatal(err)
		}
		profile, err := anthropic.Profile()
		if err != nil {
			t.Fatal(err)
		}
		want := http.Header{"Anthropic-Version": {profile.DialectRevision}, "Anthropic-Beta": {"files-api-2025-04-14"}}
		for name := range want {
			if got := req.Header.Get(name); got != want.Get(name) {
				t.Errorf("%s = %q, want %q", name, got, want.Get(name))
			}
		}
	})
	t.Run("a query setting joins the operation's query", func(t *testing.T) {
		t.Parallel()
		req := upstreamRequest(t, "https://gemini.example/v1beta/models/x:streamGenerateContent?alt=sse")
		if err := gemini.ApplySemantic(req); err != nil {
			t.Fatal(err)
		}
		if got, want := req.URL.RawQuery, "%24xgafv=2&alt=sse"; got != want {
			t.Errorf("query = %q, want %q", got, want)
		}
	})
	t.Run("a query setting that disagrees with the operation is refused", func(t *testing.T) {
		t.Parallel()
		req := upstreamRequest(t, "https://gemini.example/v1beta/models/x:generateContent?$xgafv=1")
		if err := gemini.ApplySemantic(req); err == nil {
			t.Error("ApplySemantic overwrote the operation's own query")
		}
	})
	t.Run("a provider without a profile uses the connector default", func(t *testing.T) {
		t.Parallel()
		req := upstreamRequest(t, "https://openai.example/v1/chat/completions")
		unprofiled := changed(valid["openai"], func(c *connectors.Config) { c.ProfileID = ""; c.ProfileRevision = "" })
		if err := unprofiled.ApplySemantic(req); err != nil {
			t.Fatal(err)
		}
	})
}
