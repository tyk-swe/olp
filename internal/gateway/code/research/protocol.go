// Package coderesearch bounds and filters the subscription research MCP surface.
// Native tool schemas, results, citations and errors remain opaque JSON.
package research

import (
	"encoding/json"
	"errors"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

const (
	maxRequest  = 1 << 20
	maxResponse = 8 << 20
	maxEvent    = 1 << 20
)

var errProtocol = errors.New("invalid research MCP message")

func object(raw []byte, maxBytes int) (map[string]json.RawMessage, error) {
	if _, err := oif.ParseJSON(raw, oif.Limits{AllowDuplicateKeys: true, MaxBytes: maxBytes, MaxDepth: 64, MaxNodes: 1 << 17}); err != nil {
		return nil, errProtocol
	}
	var message map[string]json.RawMessage
	if json.Unmarshal(raw, &message) != nil || message == nil {
		return nil, errProtocol
	}
	return message, nil
}

// filterRequest rejects batches, unsupported capabilities and calls outside the fixed
// service allowlist. Only initialization is rewritten, to decline server access
// to client sampling, roots and local files.
func filterRequest(raw []byte, service string) ([]byte, string, error) {
	m, err := object(raw, maxRequest)
	if err != nil || string(m["jsonrpc"]) != `"2.0"` {
		return nil, "", errProtocol
	}
	if len(m["result"]) != 0 || len(m["error"]) != 0 {
		return nil, "", errProtocol
	}
	var method string
	if json.Unmarshal(m["method"], &method) != nil {
		return nil, "", errProtocol
	}
	id, request := m["id"]
	if request && !validID(id) {
		return nil, "", errProtocol
	}
	switch method {
	case "initialize", "tools/list", "tools/call", "ping":
		if !request {
			return nil, "", errProtocol
		}
	case "notifications/initialized", "notifications/cancelled", "notifications/progress":
		if request {
			return nil, "", errProtocol
		}
	default:
		return nil, "", code.Refuse(403, "code_research_method_denied")
	}
	if method == "initialize" || method == "tools/call" {
		params, err := object(m["params"], maxRequest)
		if err != nil {
			return nil, "", errProtocol
		}
		if method == "tools/call" {
			var name string
			if json.Unmarshal(params["name"], &name) != nil || !code.ResearchToolAllowed(service, name) {
				return nil, "", code.Refuse(403, "code_research_tool_denied")
			}
		} else {
			params["capabilities"] = json.RawMessage(`{}`)
			m["params"], _ = json.Marshal(params)
			raw, _ = json.Marshal(m)
		}
	}
	return raw, method, nil
}

// filterResponse filters discovery while retaining each allowed tool's full native
// definition. GET streams can resume discovery, so recognize discovery results
// there as well. The transport handles server pings through pingResponse;
// other server requests and unadvertised notifications are dropped.
func filterResponse(raw []byte, method, service string) ([]byte, error) {
	m, err := object(raw, maxResponse)
	if err != nil || string(m["jsonrpc"]) != `"2.0"` {
		return nil, errProtocol
	}
	if v, ok := m["method"]; ok {
		var notification string
		if json.Unmarshal(v, &notification) != nil {
			return nil, errProtocol
		}
		if _, request := m["id"]; request {
			return nil, nil
		}
		switch notification {
		case "notifications/progress", "notifications/message", "notifications/tools/list_changed", "notifications/cancelled":
			return raw, nil
		default:
			return nil, nil
		}
	}
	if _, ok := m["error"]; ok {
		return raw, nil
	}
	result, err := object(m["result"], maxResponse)
	if err != nil {
		return nil, err
	}
	_, hasContent := result["content"]
	_, hasTools := result["tools"]
	_, hasServer := result["serverInfo"]
	changed := false
	if method == "tools/list" || method == "" && hasTools && !hasContent {
		var tools []json.RawMessage
		if json.Unmarshal(result["tools"], &tools) != nil || tools == nil || len(tools) > 128 {
			return nil, errProtocol
		}
		allowed := make([]json.RawMessage, 0, len(tools))
		for _, tool := range tools {
			var info struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(tool, &info) != nil {
				return nil, errProtocol
			}
			if code.ResearchToolAllowed(service, info.Name) {
				allowed = append(allowed, tool)
			}
		}
		result["tools"], _ = json.Marshal(allowed)
		changed = true
	}
	if method == "initialize" || method == "" && hasServer && !hasContent {
		var capabilities map[string]json.RawMessage
		if json.Unmarshal(result["capabilities"], &capabilities) != nil {
			return nil, errProtocol
		}
		tools := capabilities["tools"]
		capabilities = map[string]json.RawMessage{}
		if len(tools) != 0 {
			capabilities["tools"] = tools
		}
		result["capabilities"], _ = json.Marshal(capabilities)
		changed = true
	}
	if !changed {
		return raw, nil
	}
	m["result"], _ = json.Marshal(result)
	return json.Marshal(m)
}

func validSession(value string) bool {
	if len(value) < 1 || len(value) > 256 {
		return false
	}
	for i := range len(value) {
		if value[i] < 0x21 || value[i] > 0x7e {
			return false
		}
	}
	return true
}
