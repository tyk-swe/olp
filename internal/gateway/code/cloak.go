package code

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/code/cloak"
	"github.com/tyk-swe/olp/internal/code/wire"
	"github.com/tyk-swe/olp/internal/platform/egress"
)

func resolveCloakProfile(adapter code.Adapter, route code.Route, translated bool, headers http.Header) cloak.Profile {
	switch adapter {
	case code.AdapterClaude:
		return cloak.ProfileClaudeCodeCLI
	case code.AdapterCodex:
		if route.CodexCLIIdentity || translated || !isCodexNativeClient(headers) {
			return cloak.ProfileCodexCLI
		}
		return cloak.ProfileNone
	case code.AdapterAntigravity:
		return cloak.ProfileAntigravity
	case code.AdapterOpenCodeGo:
		return cloak.ProfileOpenCodeCLI
	case code.AdapterOpenDesignGo:
		return cloak.ProfileOpenDesignGo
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

func fingerprintConfig(adapter code.Adapter, profile cloak.Profile, headerOrder func(string, string) []string, disableCompression bool) egress.FingerprintConfig {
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
			Profile:            egress.ProfileChromeAuto,
			DisableCompression: disableCompression,
			RawRedirects:       true,
		}
	default:
		if adapter == code.AdapterCodex {
			return egress.FingerprintConfig{
				Profile:            egress.ProfileChromeAuto,
				DisableCompression: disableCompression,
				RawRedirects:       true,
			}
		}
		return egress.FingerprintConfig{
			Profile:            egress.ProfileDefault,
			DisableCompression: disableCompression,
			RawRedirects:       true,
		}
	}
}

func (a *codeAttempt) cloakRequest(r *http.Request, payload codePayload, isWS, compressZstd bool) (cloak.CloakedRequest, error) {
	if a.cloakProfile == "" || a.cloakProfile == cloak.ProfileNone {
		if a.adapter == code.AdapterCodex {
			body := payload.body
			encoding := ""
			if payload.rawBody {
				encoding = strings.TrimSpace(r.Header.Get("Content-Encoding"))
			}
			sessionID := a.sessionID(r.Header)
			if sessionID == "" && len(body) > 0 {
				decoded := body
				if encoding != "" {
					if plain, err := wire.Decode(body, encoding, wire.MaxBody); err == nil {
						decoded = plain
					}
				}
				var parsed struct {
					PromptCacheKey string `json:"prompt_cache_key"`
				}
				if json.Unmarshal(decoded, &parsed) == nil {
					sessionID = strings.TrimSpace(parsed.PromptCacheKey)
				}
			}
			headers, isolatedSession, remapped := a.forwarder.cloakEngine().SanitizeCodexPassthroughResult(a.permit.Account.ID, sessionID, wire.ForwardHeaders(r.Header, true), isWS)
			if isolatedSession != "" {
				sessionID = isolatedSession
			}
			if remapped && len(body) > 0 {
				decoded := body
				if encoding != "" {
					plain, err := wire.Decode(body, encoding, wire.MaxBody)
					if err != nil {
						return cloak.CloakedRequest{}, err
					}
					decoded = plain
				}
				rewritten, changed, err := cloak.RewriteCodexPromptCacheKey(decoded, sessionID)
				if err != nil {
					return cloak.CloakedRequest{}, err
				}
				if changed {
					body = rewritten
					headers.Del("Content-Encoding")
					headers.Del("Content-Length")
				}
			}
			mergeAuthHeaders(headers, a.auth.Headers, a.cloakProfile)
			if a.identityOriginator != "" && strings.TrimSpace(headers.Get("Originator")) == "" {
				headers.Set("Originator", a.identityOriginator)
			}
			if _, present := headers["User-Agent"]; !present {
				headers["User-Agent"] = []string{""}
			}
			return cloak.CloakedRequest{
				Headers:   clientHeaders(headers, payload.translated),
				Query:     payload.query,
				Body:      body,
				SessionID: sessionID,
			}, nil
		}
		return cloak.CloakedRequest{
			Headers: clientHeaders(a.headers(r.Header), payload.translated),
			Query:   payload.query,
			Body:    payload.body,
		}, nil
	}
	vendor, _ := adapter.Lookup(a.adapter)
	baseHeaders := clientHeaders(wire.ForwardHeaders(r.Header, true), payload.translated)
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
		CodexNative:      isCodexNativeClient(r.Header),
		Now:              a.forwarder.clock(),
	}
	cloaked, err := a.forwarder.cloakEngine().Cloak(input)
	if err != nil {
		return cloak.CloakedRequest{}, err
	}
	mergeAuthHeaders(cloaked.Headers, a.auth.Headers, a.cloakProfile)
	return cloaked, nil
}

func clientHeaders(headers http.Header, translated bool) http.Header {
	if !translated {
		return headers
	}
	kept := headers.Clone()
	kept.Del("Anthropic-Beta")
	return kept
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

func isCodexNativeClient(h http.Header) bool {
	ua := strings.ToLower(strings.TrimSpace(h.Get("User-Agent")))
	for _, prefix := range []string{"codex-tui/", "codex_exec/", "codex_cli_rs/", "codex-cli/"} {
		if strings.HasPrefix(ua, prefix) {
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(h.Get("Originator"))) {
	case "codex-tui", "codex_exec", "codex_cli_rs":
		return true
	default:
		return false
	}
}

func (a *codeAttempt) scopeKey() string {
	if a.permit.Account.ID != "" {
		return "account:" + a.permit.Account.ID
	}
	if a.auth.CredentialID != "" {
		return "cred:" + a.auth.CredentialID
	}
	if id := a.permit.Account.ProviderID; id != "" {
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
		cloak.ProfileZhipuGLM, cloak.ProfileQwenPlan, cloak.ProfileMiniMaxPlan, cloak.ProfileOpenDesignGo:
		return a.endpoint.Protocol == code.ProtocolMessages
	default:
		return false
	}
}
