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

var adapterCloakProfiles = map[code.Adapter]cloak.Profile{
	code.AdapterClaude:        cloak.ProfileClaudeCodeCLI,
	code.AdapterCodex:         cloak.ProfileCodexCLI,
	code.AdapterAntigravity:   cloak.ProfileAntigravity,
	code.AdapterOpenCodeGo:    cloak.ProfileOpenCodeCLI,
	code.AdapterOpenDesignGo:  cloak.ProfileOpenDesignGo,
	code.AdapterKimiCode:      cloak.ProfileKimiCode,
	code.AdapterZAICoding:     cloak.ProfileZhipuGLM,
	code.AdapterQwenTokenPlan: cloak.ProfileQwenPlan,
	code.AdapterMiniMaxPlan:   cloak.ProfileMiniMaxPlan,
}

func resolveCloakProfile(target codeTarget, route code.Route, inbound codeIngress, model, client string) cloak.Profile {
	vendor, endpoint := target.adapter, target.endpoint
	if endpoint.Target == "" && endpoint.Protocol == inbound.protocol && endpoint.ClientPath == inbound.path &&
		vendor.Adapter != code.AdapterClaude &&
		!(vendor.Adapter == code.AdapterCodex && route.CodexCLIIdentity) &&
		vendor.SupportsClientProtocol(client, endpoint.Protocol, model) {
		return cloak.ProfileNone
	}
	if profile, ok := adapterCloakProfiles[vendor.Adapter]; ok {
		return profile
	}
	return cloak.ProfileNone
}

func fingerprintConfig(adapter code.Adapter, profile cloak.Profile, headerOrder func(string, string) []string, disableCompression bool) egress.FingerprintConfig {
	cfg := egress.FingerprintConfig{
		Profile:            egress.ProfileDefault,
		DisableCompression: disableCompression,
		RawRedirects:       true,
	}
	switch {
	case profile == cloak.ProfileClaudeCodeCLI || adapter == code.AdapterClaude:
		cfg.Profile = egress.ProfileClaudeCodeNodeTLS
		if headerOrder == nil {
			headerOrder = cloak.ClaudeWireHeaderOrder
		}
		cfg.HeaderOrder = headerOrder
		cfg.HeaderOrderKey = "claude-code-cli"
	case profile == cloak.ProfileCodexCLI || adapter == code.AdapterCodex:
		cfg.Profile = egress.ProfileChromeAuto
	}
	return cfg
}

func (a *codeAttempt) cloakRequest(r *http.Request, payload codePayload, isWS, compressZstd bool) (cloak.CloakedRequest, error) {
	if a.cloakProfile == "" || a.cloakProfile == cloak.ProfileNone {
		if a.adapter == code.AdapterCodex {
			body := payload.body
			encoding := ""
			if payload.rawBody {
				encoding = strings.TrimSpace(r.Header.Get("Content-Encoding"))
			}
			var decoded []byte
			var decodeErr error
			decodeOnce := func() ([]byte, error) {
				if decoded != nil || decodeErr != nil || encoding == "" {
					if encoding == "" {
						return body, nil
					}
					return decoded, decodeErr
				}
				decoded, decodeErr = wire.Decode(body, encoding, wire.MaxBody)
				return decoded, decodeErr
			}
			sessionID := a.sessionID(r.Header)
			if sessionID == "" && len(body) > 0 {
				if plain, err := decodeOnce(); err == nil {
					var parsed struct {
						PromptCacheKey string `json:"prompt_cache_key"`
					}
					if json.Unmarshal(plain, &parsed) == nil {
						sessionID = strings.TrimSpace(parsed.PromptCacheKey)
					}
				}
			}
			headers, isolatedSession, remapped := a.forwarder.cloakEngine().SanitizeCodexPassthroughResult(a.permit.Account.ID, sessionID, wire.ForwardHeaders(r.Header, true), isWS)
			if isolatedSession != "" {
				sessionID = isolatedSession
			}
			if remapped && len(body) > 0 {
				plain, err := decodeOnce()
				if err != nil {
					return cloak.CloakedRequest{}, err
				}
				rewritten, changed, err := cloak.RewriteCodexPromptCacheKey(plain, sessionID)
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
		headers := clientHeaders(a.headers(r.Header), payload.translated)
		body := payload.body
		if a.adapter != code.AdapterClaude && a.endpoint.Protocol == code.ProtocolMessages && len(body) > 0 {
			plain := body
			if payload.rawBody {
				if encoding := strings.TrimSpace(r.Header.Get("Content-Encoding")); encoding != "" {
					var err error
					plain, err = wire.Decode(body, encoding, wire.MaxBody)
					if err != nil {
						return cloak.CloakedRequest{}, err
					}
				}
			}
			if stripped, changed := cloak.StripBillingHeader(plain); changed {
				body = stripped
				headers.Del("Content-Encoding")
				headers.Del("Content-Length")
			}
		}
		return cloak.CloakedRequest{
			Headers:   headers,
			Uncloaker: cloak.NativeResponse(a.adapter),
			Query:     payload.query,
			Body:      body,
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
		ClaudeCodeNative: a.nativeClient == adapter.ClientClaudeCode,
		CodexNative:      a.nativeClient == adapter.ClientCodex,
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

func (a *codeAttempt) targetCloakProfile() cloak.Profile {
	if a.cloakProfile != "" && a.cloakProfile != cloak.ProfileNone {
		return a.cloakProfile
	}
	if profile, ok := adapterCloakProfiles[a.adapter]; ok {
		return profile
	}
	return cloak.ProfileNone
}

func (a *codeAttempt) usesAnthropicBetas() bool {
	if a.endpoint.Protocol != code.ProtocolMessages {
		return false
	}
	switch a.targetCloakProfile() {
	case cloak.ProfileClaudeCodeCLI, cloak.ProfileOpenCodeCLI, cloak.ProfileKimiCode,
		cloak.ProfileZhipuGLM, cloak.ProfileQwenPlan, cloak.ProfileMiniMaxPlan, cloak.ProfileOpenDesignGo:
		return true
	default:
		return false
	}
}
