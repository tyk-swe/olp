package wire

import (
	"mime"
	"net/http"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

// nativeClient identifies a wire format, never an authenticated principal.
// Inspect the already decoded document without re-encoding it. Unknown fields
// are allowed; absent or conflicting evidence selects compatibility handling.
func nativeClient(root oif.Value, h http.Header, protocol code.Protocol, ws bool) string {
	if ws {
		if !responsesShape(root, true) {
			return ""
		}
		return CodexHeaderClient(h)
	}
	if hasHeader(h, "Connection") {
		h = ForwardHeaders(h, true)
	}
	client := clientHeaders(h, protocol)
	if client == "" {
		return ""
	}
	media, _, err := mime.ParseMediaType(singleHeader(h, "Content-Type"))
	if err != nil || media != "application/json" {
		return ""
	}
	if stream := field(root, "stream").Kind(); stream != oif.Absent && stream != oif.Boolean {
		return ""
	}
	switch protocol {
	case code.ProtocolChat, code.ProtocolMessages:
		if !messagesShape(root, protocol) {
			return ""
		}
		if protocol == code.ProtocolMessages && singleHeader(h, "Anthropic-Version") == "" {
			return ""
		}
	case code.ProtocolResponses:
		if !responsesShape(root, false) {
			return ""
		}
	default:
		return ""
	}
	return client
}

func messagesShape(root oif.Value, protocol code.Protocol) bool {
	messages := field(root, "messages")
	if messages.Kind() != oif.Array || messages.Len() == 0 || hasField(root, "input") {
		return false
	}
	if protocol == code.ProtocolMessages {
		if n, ok := capCount(string(protocol), field(root, "max_tokens")); !ok || n <= 0 {
			return false
		}
	}
	for i := range messages.Len() {
		m := messages.Elem(i)
		role, _ := field(m, "role").Text()
		if role == "" {
			return false
		}
		content := field(m, "content").Kind()
		if content != oif.String && content != oif.Array {
			if protocol != code.ProtocolChat || role != "assistant" || !hasField(m, "tool_calls", "function_call", "refusal", "audio") {
				return false
			}
		}
	}
	return true
}

func responsesShape(root oif.Value, ws bool) bool {
	if hasField(root, "messages") {
		return false
	}
	input := field(root, "input")
	switch input.Kind() {
	case oif.Absent:
		return ws && field(root, "generate").Raw() == "false"
	case oif.String:
		return !ws
	case oif.Array:
		for i := range input.Len() {
			if input.Elem(i).Kind() != oif.Object {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// CodexHeaderClient identifies Codex on versioned Responses requests and WebSocket upgrades.
func CodexHeaderClient(h http.Header) string {
	if clientHeaders(ForwardHeaders(h, true), code.ProtocolResponses) == adapter.ClientCodex {
		return adapter.ClientCodex
	}
	return ""
}

func clientHeaders(h http.Header, protocol code.Protocol) string {
	ua := strings.ToLower(singleHeader(h, "User-Agent"))
	product, version, ok := strings.Cut(ua, "/")
	if !ok || version == "" || strings.TrimSpace(version) != version {
		return ""
	}
	claude := hasHeader(h, "X-Claude-Code-Session-Id")
	openCode := hasHeader(h, "X-Opencode-Session-Id")
	codex := CodexHeaders(h) || hasHeader(h, "Originator", "X-Codex-Turn-State")
	kimi := hasHeader(h, "X-Msh-Platform", "X-Msh-Version")
	// These CLIs use the JavaScript SDK on custom gateway URLs. They may
	// omit their vendor-specific session or device headers on such URLs.
	jsSDK := singleHeader(h, "X-Stainless-Lang") == "js" && singleHeader(h, "X-Stainless-Runtime") != ""
	switch product {
	case "codex-tui", "codex_exec", "codex_cli_rs", "codex-cli":
		if protocol == code.ProtocolResponses && !claude && !openCode && !kimi && codexEvidence(h) {
			return adapter.ClientCodex
		}
	case "claude-cli", "claude-code":
		if !codex && !openCode && !kimi && singleHeader(h, "X-Claude-Code-Session-Id") != "" {
			return adapter.ClientClaudeCode
		}
	case "opencode":
		if !codex && !claude && !kimi && singleHeader(h, "X-Opencode-Session-Id") != "" {
			return adapter.ClientOpenCode
		}
	case "kimi-code-cli":
		native := singleHeader(h, "X-Msh-Platform") == "kimi_code_cli" && singleHeader(h, "X-Msh-Version") != ""
		if !codex && !claude && !openCode && (native || !kimi && jsSDK) {
			return adapter.ClientKimiCLI
		}
	case "qwencode":
		if !codex && !claude && !openCode && !kimi && jsSDK && strings.Contains(version, " (") && strings.HasSuffix(version, ")") {
			return adapter.ClientQwenCode
		}
	case "pi":
		agent := strings.TrimSuffix(version, " pi-coding-agent")
		if !codex && !claude && !openCode && !kimi && jsSDK && strings.Contains(agent, " (") && strings.HasSuffix(agent, ")") {
			return adapter.ClientPi
		}
	}
	return ""
}

func codexEvidence(h http.Header) bool {
	if len(h.Values("Originator")) > 0 {
		switch strings.ToLower(singleHeader(h, "Originator")) {
		case "codex-tui", "codex_exec", "codex_cli_rs", "codex-cli":
			return true
		default:
			return false
		}
	}
	return singleHeader(h, "Thread-Id") != "" || singleHeader(h, "Session-Id") != "" || singleHeader(h, "Session_id") != ""
}
