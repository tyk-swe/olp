package client

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func TestSubscriptionClientSetup(t *testing.T) {
	const model = "example-1.0"
	route := code.Route{Enabled: true, RevisionID: "published", Slug: "team", Models: []string{model}}
	for _, tc := range []struct {
		vendor code.Adapter
		extra  []string
	}{
		{code.AdapterKimiCode, []string{adapter.ClientKimiCLI, adapter.ClientPi}},
		{code.AdapterQwenTokenPlan, []string{adapter.ClientQwenCode, adapter.ClientPi}},
		{code.AdapterMiniMaxPlan, []string{adapter.ClientQwenCode, adapter.ClientPi}},
		{code.AdapterOpenCodeGo, []string{adapter.ClientPi}},
		{code.AdapterZAICoding, []string{adapter.ClientPi}},
		{code.AdapterOpenDesignGo, nil},
	} {
		offers := Offers{{Adapter: tc.vendor, Models: route.Models}}
		v, _ := adapter.Lookup(tc.vendor)
		clients := Compatibility(v, route.Models).Models[0].NativeClients
		want := append([]string{adapter.ClientClaudeCode, adapter.ClientOpenCode, adapter.ClientCodex}, tc.extra...)
		if len(clients) != len(want) {
			t.Fatalf("%s clients: %v", tc.vendor, clients)
		}
		for _, id := range want {
			t.Run(string(tc.vendor)+"/"+id, func(t *testing.T) {
				if !slices.Contains(clients, id) {
					t.Fatal("missing in compatibility preview")
				}
				in := Request{Client: id, Model: model, GatewayURL: "https://gateway.example/prefix"}
				got, err := Generate(route, offers, in)
				if err != nil {
					t.Fatal(err)
				}
				if got.File == nil || !strings.Contains(got.Configuration, "https://gateway.example/prefix/code/team") || !strings.Contains(got.Configuration, "OLP_API_KEY") || !strings.Contains(got.Configuration, model) {
					t.Fatalf("invalid setup %s", got.Configuration)
				}
				var doc map[string]any
				switch got.Format {
				case "toml":
					err = toml.Unmarshal([]byte(got.Configuration), &doc)
				case "json":
					err = json.Unmarshal([]byte(got.Configuration), &doc)
				case "shell":
					if id != adapter.ClientClaudeCode {
						t.Fatal("unexpected shell")
					}
				default:
					t.Fatal(got.Format)
				}
				if err != nil {
					t.Fatal(err)
				}
				switch id {
				case adapter.ClientClaudeCode, adapter.ClientOpenCode:
					return
				case adapter.ClientCodex:
					if !strings.Contains(got.Configuration, "supports_websockets = false") {
						t.Fatal("must stay HTTP-only")
					}
				case adapter.ClientQwenCode:
					if !strings.Contains(got.Configuration, `"envKey": "OLP_API_KEY"`) || !strings.HasSuffix(*got.File, ".qwen/settings.json") {
						t.Fatal(got.Configuration)
					}
				case adapter.ClientKimiCLI:
					if !strings.Contains(got.Configuration, `api_key_env = "OLP_API_KEY"`) || !strings.HasSuffix(*got.File, ".kimi-code/config.toml") {
						t.Fatal(got.Configuration)
					}
				case adapter.ClientPi:
					api := "openai-completions"
					if tc.vendor == code.AdapterMiniMaxPlan {
						api = "anthropic-messages"
					}
					if !strings.Contains(got.Configuration, api) || !strings.Contains(got.Configuration, `"$OLP_API_KEY"`) || !strings.HasSuffix(*got.File, ".pi/agent/models.json") {
						t.Fatal(got.Configuration)
					}
				}
				if got.SmallModel != nil || got.PlanModel != nil {
					t.Fatal("unexpected companion models")
				}
				in.PlanModel = model
				if _, err := Generate(route, offers, in); err == nil {
					t.Fatal("accepted companion model")
				}
			})
		}
	}
}
