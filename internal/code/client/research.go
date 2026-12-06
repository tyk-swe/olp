package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
)

type researchServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	OAuth   *bool             `json:"oauth,omitempty"`
	Headers map[string]string `json:"headers"`
}

func addResearchConfiguration(out *code.ClientConfiguration, tools *code.ResearchTools) error {
	if tools == nil {
		return nil
	}
	if err := tools.Validate(); err != nil {
		return err
	}
	servers := map[string]researchServer{}
	for _, service := range tools.Services {
		name := "olp_" + out.RouteSlug + "_" + service
		endpoint := out.BaseURL + "/mcp/" + service
		switch out.Client {
		case adapter.ClientCodex:
			out.Configuration += fmt.Sprintf("\n[mcp_servers.%s]\nurl = %s\nbearer_token_env_var = \"OLP_API_KEY\"\n", strconv.Quote(name), strconv.Quote(endpoint))
		case adapter.ClientClaudeCode:
			servers[name] = researchServer{Type: "http", URL: endpoint, Headers: map[string]string{"Authorization": "Bearer ${OLP_API_KEY}"}}
		case adapter.ClientOpenCode:
			oauth := false
			servers[name] = researchServer{Type: "remote", URL: endpoint, OAuth: &oauth, Headers: map[string]string{"Authorization": "Bearer {env:OLP_API_KEY}"}}
		}
	}
	switch out.Client {
	case adapter.ClientClaudeCode:
		configuration, err := configurationJSON(struct {
			MCPServers map[string]researchServer `json:"mcpServers"`
		}{MCPServers: servers})
		if err != nil {
			return err
		}
		out.AdditionalFiles = []code.ConfigurationFile{{File: ".mcp.json", Format: "json", Configuration: configuration}}
	case adapter.ClientOpenCode:
		var document map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out.Configuration), &document); err != nil {
			return err
		}
		encoded, err := json.Marshal(servers)
		if err != nil {
			return err
		}
		document["mcp"] = encoded
		out.Configuration, err = configurationJSON(document)
		return err
	}
	return nil
}

func configurationJSON(value any) (string, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	err := encoder.Encode(value)
	return b.String(), err
}
