package client

import (
	"fmt"
	"strconv"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

func kimiConfiguration(baseURL, model string) string {
	// Use the smaller context window shared by current Kimi Code plan tiers.
	return fmt.Sprintf(`default_model = "olp"

[providers.olp]
type = "openai"
base_url = %s
api_key_env = "OLP_API_KEY"

[models.olp]
provider = "olp"
model = %s
max_context_size = 262144
`, strconv.Quote(baseURL+"/v1"), strconv.Quote(model))
}

func qwenConfiguration(baseURL, model string) (string, error) {
	return configurationJSON(map[string]any{
		"security": map[string]any{"auth": map[string]string{"selectedType": "openai"}},
		"model":    map[string]string{"name": model},
		"modelProviders": map[string]any{"openai": []map[string]string{{
			"id": model, "baseUrl": baseURL + "/v1", "envKey": "OLP_API_KEY", "wireApi": "chat-completions",
		}}},
	})
}

func piConfiguration(baseURL, model string, vendor code.Adapter) (string, error) {
	provider := map[string]any{
		"baseUrl": baseURL + "/v1", "api": "openai-completions", "apiKey": "$OLP_API_KEY",
		"models": []map[string]string{{"id": model, "name": model}},
	}
	switch vendor {
	case code.AdapterMiniMaxPlan:
		provider["baseUrl"] = baseURL
		provider["api"] = "anthropic-messages"
	case code.AdapterOpenCodeGo:
		provider["compat"] = map[string]any{"sendSessionAffinityHeaders": true, "sessionAffinityFormat": "openai-nosession"}
	}
	return configurationJSON(map[string]any{"providers": map[string]any{"olp": provider}})
}

func singleModelInstructions(client, platform string) (*string, string) {
	home, key := "~/", "Export OLP_API_KEY before starting the client. "
	if platform == "windows" {
		home, key = "$HOME/", "Set $env:OLP_API_KEY before starting the client. "
	}
	switch client {
	case adapter.ClientKimiCLI:
		return new(home + ".kimi-code/config.toml"), key + "Merge the olp provider and model tables and set default_model at the top level. Run kimi."
	case adapter.ClientQwenCode:
		return new(home + ".qwen/settings.json"), key + "Merge the model into modelProviders.openai and update security.auth.selectedType and model.name. Run qwen."
	default:
		return new(home + ".pi/agent/models.json"), key + "Merge the olp entry into providers. Run pi and use /model to select the model under olp."
	}
}
