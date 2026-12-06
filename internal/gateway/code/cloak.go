package code

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	codeadapter "github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func resolveCloakProfile(adapter code.Adapter, route code.Route, translated bool) cloak.Profile {
	switch adapter {
	case code.AdapterClaude:
		return cloak.ProfileClaudeCodeCLI
	case code.AdapterCodex:
		if route.CodexCLIIdentity || translated {
			return cloak.ProfileCodexCLI
		}
		return cloak.ProfileNone
	case code.AdapterAntigravity:
		return cloak.ProfileAntigravity
	case code.AdapterOpenCodeGo:
		return cloak.ProfileOpenCodeCLI
	case code.AdapterKimiCode:
		return cloak.ProfileKimiCode
	case code.AdapterZAICoding:
		return cloak.ProfileZhipuGLM
	case code.AdapterQwenTokenPlan:
		return cloak.ProfileQwenPlan
	case code.AdapterMiniMaxPlan:
		return cloak.ProfileMiniMaxPlan
	default:
		return cloak.ProfileNone
	}
}

func fingerprintConfig(profile cloak.Profile, headerOrder func(string, string) []string, disableCompression bool) egress.FingerprintConfig {
	switch profile {
	case cloak.ProfileClaudeCodeCLI:
		return egress.FingerprintConfig{
			Profile:            egress.ProfileClaudeCodeNodeTLS,
			HeaderOrder:        headerOrder,
			HeaderOrderKey:     "claude-code-cli",
			DisableCompression: disableCompression,
			RawRedirects:       true,
		}
	case cloak.ProfileCodexCLI:
		return egress.FingerprintConfig{
			Profile:            egress.ProfileHTTP1Strict,
			DisableCompression: disableCompression,
			RawRedirects:       true,
		}
	default:
		return egress.FingerprintConfig{
			Profile:            egress.ProfileDefault,
			DisableCompression: disableCompression,
			RawRedirects:       true,
		}
	}
}

func (a *codeAttempt) cloakRequest(r *http.Request, payload codePayload, isWS, compressZstd bool) (cloak.CloakedRequest, error) {
	if a.paid != nil || a.cloakProfile == "" || a.cloakProfile == cloak.ProfileNone {
		return cloak.CloakedRequest{
			Headers: a.headers(r.Header),
			Query:   payload.query,
			Body:    payload.body,
		}, nil
	}
	vendor, _ := codeadapter.Lookup(a.adapter)
	baseHeaders := wire.ForwardHeaders(r.Header, true)
	input := cloak.RequestInput{
		Profile:          a.cloakProfile,
		Method:           r.Method,
		Path:             a.endpoint.Path(payload.stream),
		Query:            payload.query,
		Headers:          baseHeaders,
		Body:             payload.body,
		AccountID:        a.permit.Account.ID,
		AccountUUID:      a.permit.Account.Principal,
		SessionID:        a.sessionID(r.Header),
		ConversationID:   a.conversationID,
		UpstreamKey:      a.upstreamKey(),
		Model:            a.model,
		ProjectID:        a.auth.ProjectID,
		IsOAuth:          !vendor.KeyGrant,
		IsTranslated:     payload.translated,
		IsWebSocket:      isWS,
		IsSubagent:       a.subagent,
		Stream:           payload.stream,
		CompressZstd:     compressZstd,
		ClaudeCodeNative: isClaudeNativeClient(r.Header),
		Now:              a.forwarder.clock(),
	}
	cloaked, err := a.forwarder.cloakEngine().Cloak(input)
	if err != nil {
		return cloak.CloakedRequest{}, err
	}
	mergeAuthHeaders(cloaked.Headers, a.auth.Headers, a.cloakProfile)
	return cloaked, nil
}

func mergeAuthHeaders(dst, auth http.Header, profile cloak.Profile) {
	for name, values := range auth {
		if strings.EqualFold(name, "Anthropic-Beta") && profile == cloak.ProfileClaudeCodeCLI {
			continue
		}
		dst[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
}

func isClaudeNativeClient(h http.Header) bool {
	if strings.TrimSpace(h.Get("X-Claude-Code-Session-Id")) != "" {
		return true
	}
	ua := strings.ToLower(strings.TrimSpace(h.Get("User-Agent")))
	return strings.HasPrefix(ua, "claude-cli/") || strings.HasPrefix(ua, "claude-code/")
}

func (a *codeAttempt) scopeKey() string {
	if a.paid != nil && a.paid.slot.ID != "" {
		return "paid:" + a.paid.slot.ID
	}
	if a.permit.Account.ID != "" {
		return "account:" + a.permit.Account.ID
	}
	if a.auth.CredentialID != "" {
		return "cred:" + a.auth.CredentialID
	}
	if id := a.providerID(); id != "" {
		return "provider:" + id
	}
	return "default"
}

func (a *codeAttempt) upstreamKey() string {
	if a.upstreamHost != "" {
		return string(a.adapter) + ":" + a.upstreamHost
	}
	return string(a.adapter)
}

func (a *codeAttempt) sessionID(headers http.Header) string {
	if a.conversationID != "" {
		return a.conversationID
	}
	for _, name := range []string{"Session-Id", "Thread-Id", "X-Claude-Code-Session-Id", "X-Opencode-Session-Id"} {
		if v := strings.TrimSpace(headers.Get(name)); v != "" {
			return v
		}
	}
	return ""
}

func endpointHost(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func (a *codeAttempt) usesAnthropicBetas() bool {
	switch a.cloakProfile {
	case cloak.ProfileClaudeCodeCLI, cloak.ProfileOpenCodeCLI, cloak.ProfileKimiCode,
		cloak.ProfileZhipuGLM, cloak.ProfileQwenPlan, cloak.ProfileMiniMaxPlan:
		return a.endpoint.Protocol == code.ProtocolMessages
	default:
		return false
	}
}
