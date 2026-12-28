package routing

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/http/httpguts"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/operations"
)

const maxRealtimeOpenAIBetaBytes = 2048

type realtimeContractConfig struct {
	Provider connectors.Config
	Model    string
}

type RealtimeTemplate struct {
	model, profileID, profileRevision string
	webrtc                            bool
}

func (t *RealtimeTemplate) Model() string {
	if t == nil {
		return ""
	}
	return t.model
}

func (t *RealtimeTemplate) WebRTC() bool { return t != nil && t.webrtc }

func compileRealtimeContract(c realtimeContractConfig) (*RealtimeTemplate, error) {
	return compileRealtimeTemplate(c, false)
}

func compileWebRTCContract(c realtimeContractConfig) (*RealtimeTemplate, error) {
	return compileRealtimeTemplate(c, true)
}

func compileRealtimeTemplate(c realtimeContractConfig, webrtc bool) (*RealtimeTemplate, error) {
	c.Provider = c.Provider.Clone()
	p, err := c.Provider.Profile()
	if err != nil || c.Provider.ValidateProfile() != nil {
		return nil, operations.Error("target_capability", "/profile", "explicit_profile", "Strict realtime requires a registered versioned provider profile.")
	}
	mode := "realtime"
	hosted := (p.Kind == "openai" && p.Hosting == "direct-openai") ||
		(p.Kind == "azure_openai" && p.Hosting == "azure-v1")
	if webrtc {
		mode = "webrtc"
		hosted = p.Kind == "openai" && p.Hosting == "direct-openai"
	}
	if p.OperationDialect("realtime") != "openai-realtime" ||
		!slices.Contains(p.Operations, "realtime") ||
		!c.Provider.Supports("realtime", "openai", mode) ||
		!hosted {
		return nil, operations.Error("target_capability", "/profile", "native_realtime_contract", "This provider profile has no strict OpenAI Realtime WebSocket contract.")
	}
	if _, err := c.Provider.RealtimeURL(c.Model); err != nil {
		return nil, operations.Error("resource_affinity", "/model", "realtime_address", "This target cannot address its native realtime model.")
	}
	if webrtc {
		if _, err := c.Provider.RealtimeCallsURL(c.Model); err != nil {
			return nil, operations.Error("resource_affinity", "/model", "realtime_address", "This target cannot address its native realtime model.")
		}
	}
	if len(c.Provider.SemanticHeaders) > 0 || len(c.Provider.QuerySettings) > 0 {
		return nil, operations.Error("target_capability", "/provider", "unchanged_realtime_handshake", "Strict realtime has no qualified provider handshake overrides or implicit defaults.")
	}
	if defaults, ok := c.Provider.OperationDefaults["realtime"]; ok && (len(defaults.Values) > 0 || len(defaults.NativeOptions) > 0) {
		return nil, operations.Error("target_capability", "/operation_defaults/realtime", "native_realtime_defaults", "Realtime defaults cannot be applied to opaque duplex events.")
	}
	if binding, ok := c.Provider.Bindings[c.Model]; ok {
		if defaults, ok := binding.Defaults["realtime"]; ok && (len(defaults.Values) > 0 || len(defaults.NativeOptions) > 0) {
			return nil, operations.Error("target_capability", "/bindings/realtime", "native_realtime_defaults", "Realtime model defaults cannot be applied to opaque duplex events.")
		}
	}
	return &RealtimeTemplate{model: c.Provider.Model(c.Model), profileID: p.ID, profileRevision: p.Revision, webrtc: webrtc}, nil
}

// AdmitHandshake accepts only route selection and OLP accounting metadata.
func (t *RealtimeTemplate) AdmitHandshake(rawQuery string, headers http.Header, route string) error {
	if t == nil || t.profileID == "" || t.profileRevision == "" || t.model == "" {
		return operations.Error("realtime_control_unavailable", "/profile", "compiled_realtime_contract", "The selected target has no compiled realtime contract.")
	}
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return operations.Error("realtime_control_unavailable", "/query", "unambiguous_realtime_query", "The realtime query is malformed.")
	}
	for name, values := range query {
		switch name {
		case "model":
			if len(values) != 1 || values[0] != route {
				return operations.Error("realtime_control_unavailable", "/query/model", "one_published_route", "Realtime requires exactly one published route model.")
			}
		case "attribution":
			if len(values) != 1 {
				return operations.Error("realtime_control_unavailable", "/query/attribution", "one_attribution", "Realtime accepts at most one attribution value.")
			}
		default:
			return operations.Error("realtime_control_unavailable", "/query/"+name, "native_realtime_query", "This realtime query control has no qualified native binding.")
		}
	}
	if len(query["model"]) != 1 {
		return operations.Error("realtime_control_unavailable", "/query/model", "one_published_route", "Realtime requires exactly one published route model.")
	}
	for name, values := range headers {
		switch strings.ToLower(name) {
		case "authorization", "upgrade", "sec-websocket-key", "sec-websocket-version",
			"origin", "user-agent", "x-olp-attribution", "x-olp-end-user",
			"x-olp-provider-credential", "x-olp-agent-identity",
			"x-forwarded-host", "x-forwarded-proto", "traceparent":
			if len(values) != 1 {
				return operations.Error("realtime_control_unavailable", "/headers/"+name, "single_header", "Realtime does not admit repeated handshake headers.")
			}
		case "sec-websocket-protocol":
			if len(values) == 0 {
				return operations.Error("realtime_control_unavailable", "/headers/"+name, "valid_websocket_subprotocol", "Sec-WebSocket-Protocol must contain non-empty RFC 6455 subprotocol tokens.")
			}
			if _, err := ParseRealtimeSubprotocols(values); err != nil {
				return operations.Error("realtime_control_unavailable", "/headers/"+name, "valid_websocket_subprotocol", err.Error())
			}
		case "openai-beta":
			if len(values) == 0 {
				return operations.Error("realtime_control_unavailable", "/headers/"+name, "valid_openai_beta", "OpenAI-Beta must contain a non-empty RFC 9110 header value.")
			}
			if _, err := ParseRealtimeOpenAIBeta(values); err != nil {
				return operations.Error("realtime_control_unavailable", "/headers/"+name, "valid_openai_beta", err.Error())
			}
		case "sec-websocket-extensions", "connection", "accept-encoding", "accept-language",
			"cache-control", "pragma", "forwarded", "x-forwarded-for", "via", "tracestate":
			if len(values) == 0 {
				return operations.Error("realtime_control_unavailable", "/headers/"+name, "non_empty_header", "Realtime handshake header must contain at least one value.")
			}
		default:
			return operations.Error("realtime_control_unavailable", "/headers/"+name, "native_realtime_header", "This realtime handshake header has no qualified native binding.")
		}
	}
	if len(headers.Values("Authorization")) != 1 {
		return operations.Error("realtime_control_unavailable", "/headers/Authorization", "one_authorization", "Strict realtime requires one Authorization header.")
	}
	return nil
}

// ParseRealtimeOpenAIBeta validates and joins RFC 9110 §5.3 OpenAI-Beta header
// values with commas, rejecting empty values, invalid RFC 9110 field
// characters, or joined values exceeding 2048 bytes.
func ParseRealtimeOpenAIBeta(values []string) (string, error) {
	if len(values) == 0 {
		return "", nil
	}
	trimmed := make([]string, 0, len(values))
	for _, value := range values {
		if !httpguts.ValidHeaderFieldValue(value) {
			return "", errors.New("OpenAI-Beta must contain valid RFC 9110 header characters.")
		}
		v := strings.Trim(value, " \t")
		if v == "" {
			return "", errors.New("OpenAI-Beta must not be empty.")
		}
		trimmed = append(trimmed, v)
	}
	joined := strings.Join(trimmed, ",")
	if len(joined) > maxRealtimeOpenAIBetaBytes {
		return "", errors.New("OpenAI-Beta exceeds the 2048 byte limit.")
	}
	if !httpguts.ValidHeaderFieldValue(joined) {
		return "", errors.New("OpenAI-Beta must contain valid RFC 9110 header characters.")
	}
	return joined, nil
}

// ParseRealtimeSubprotocols parses and validates RFC 6455 Sec-WebSocket-Protocol
// header values, rejecting empty, malformed, duplicate, or credential-bearing tokens.
func ParseRealtimeSubprotocols(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	var protocols []string
	seen := make(map[string]struct{})
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			token := strings.Trim(part, " \t")
			if !isValidWebSocketSubprotocolToken(token) {
				return nil, errors.New("Sec-WebSocket-Protocol must contain non-empty RFC 6455 subprotocol tokens.")
			}
			if isCredentialWebSocketSubprotocol(token) {
				return nil, errors.New("Credential-bearing Sec-WebSocket-Protocol tokens are not permitted; use the Authorization header.")
			}
			if _, dup := seen[token]; dup {
				return nil, errors.New("Sec-WebSocket-Protocol must not contain duplicate subprotocol tokens.")
			}
			seen[token] = struct{}{}
			protocols = append(protocols, token)
		}
	}
	return protocols, nil
}

func isValidWebSocketSubprotocolToken(token string) bool {
	if token == "" {
		return false
	}
	for i := range len(token) {
		c := token[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
		switch c {
		case '(', ')', '<', '>', '@', ',', ';', ':', '\\', '"', '/', '[', ']', '?', '=', '{', '}':
			return false
		}
	}
	return true
}

func isCredentialWebSocketSubprotocol(token string) bool {
	lower := strings.ToLower(token)
	if lower == "openai-insecure-api-key" || strings.HasPrefix(lower, "openai-insecure-api-key.") {
		return true
	}
	for _, prefix := range []string{"bearer.", "authorization.", "api-key."} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}
