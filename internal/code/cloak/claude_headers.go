package cloak

import (
	"bytes"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
)

const (
	claudePackageVersion   = "0.128.0"
	claudeRuntimeVersion   = "v26.12.1"
	claudeStainlessOS      = "MacOS"
	claudeStainlessArch    = "arm64"
	claudeStainlessLang    = "js"
	claudeStainlessRuntime = "node"
	claudeStainlessTimeout = "600"
	claudeAnthropicVersion = "2023-06-01"
)

var claudeMessagesHeaderOrder = []string{
	"Accept",
	"Authorization",
	"Content-Type",
	"User-Agent",
	"X-Claude-Code-Session-Id",
	"X-Stainless-Arch",
	"X-Stainless-Lang",
	"X-Stainless-OS",
	"X-Stainless-Package-Version",
	"X-Stainless-Retry-Count",
	"X-Stainless-Runtime",
	"X-Stainless-Runtime-Version",
	"X-Stainless-Timeout",
	"anthropic-beta",
	"anthropic-dangerous-direct-browser-access",
	"anthropic-version",
	"x-app",
	"x-claude-1p-request-class",
	"x-claude-code-prompt-id",
	"x-claude-code-request-class",
	"x-claude-code-sandy-plover",
	"x-client-request-id",
	"Connection",
	"Host",
	"Accept-Encoding",
	"Content-Length",
}

var claudeCountTokensHeaderOrder = slices.DeleteFunc(slices.Clone(claudeMessagesHeaderOrder), func(name string) bool {
	return name == "X-Stainless-Timeout"
})

var claudeWireHeaderCaseMap = map[string]string{
	"X-Stainless-Os":                            "X-Stainless-OS",
	"Anthropic-Beta":                            "anthropic-beta",
	"Anthropic-Version":                         "anthropic-version",
	"X-App":                                     "x-app",
	"X-Claude-1p-Request-Class":                 "x-claude-1p-request-class",
	"X-Claude-Code-Prompt-Id":                   "x-claude-code-prompt-id",
	"X-Claude-Code-Request-Class":               "x-claude-code-request-class",
	"X-Claude-Code-Sandy-Plover":                "x-claude-code-sandy-plover",
	"X-Client-Request-Id":                       "x-client-request-id",
	"Anthropic-Dangerous-Direct-Browser-Access": "anthropic-dangerous-direct-browser-access",
}

func ClaudeWireHeaderOrder(method, requestTarget string) []string {
	return claudeWireHeaderOrder(method, requestTarget)
}

func claudeWireHeaderOrder(_, requestTarget string) []string {
	if strings.HasPrefix(requestTarget, "/v1/messages/count_tokens") || strings.Contains(requestTarget, "/count_tokens") {
		return slices.Clone(claudeCountTokensHeaderOrder)
	}
	return slices.Clone(claudeMessagesHeaderOrder)
}

func ApplyClaudeWireHeaderCasing(headers http.Header) {
	applyWireHeaderCasing(headers, claudeWireHeaderCaseMap)
}

func claudeWireHeaderCasing() map[string]string {
	return maps.Clone(claudeWireHeaderCaseMap)
}

func (e *Engine) cloakClaude(input RequestInput) (CloakedRequest, error) {
	countTokens := isClaudeCountTokensPath(input.Path)
	sessionID := resolveClaudeSessionUUID(input)
	body := bytes.Clone(input.Body)

	var table *toolAliasTable
	if !countTokens && !input.ClaudeCodeNative && len(body) > 0 {
		secret := claudeIdentitySeed(input)
		aliased, tbl, err := aliasClaudeTools(body, secret)
		if err != nil {
			return CloakedRequest{}, err
		}
		body, table = aliased, tbl
	}

	if len(body) > 0 && !input.ClaudeCodeNative {
		var err error
		body, err = e.applyClaudePayloadCloaking(body, input, sessionID, countTokens)
		if err != nil {
			return CloakedRequest{}, err
		}
	} else if len(body) > 0 && input.IsOAuth {
		var err error
		body, err = applyClaudeOAuthNativeIdentity(body, input, sessionID, countTokens)
		if err != nil {
			return CloakedRequest{}, err
		}
	}

	headers := buildClaudeHeaders(input, body, sessionID, countTokens, e.suppressedBetas(input.UpstreamKey), e.betaPassthroughAllowlist())
	query := ensureClaudeBetaQuery(input.Path, input.Query)
	var uncloaker ResponseUncloaker
	if table != nil {
		uncloaker = table
	}
	return CloakedRequest{
		Headers:     headers,
		wireHeaders: claudeWireHeaderCasing(),
		HeaderOrder: claudeWireHeaderOrder,
		Query:       query,
		Body:        body,
		Uncloaker:   uncloaker,
	}, nil
}

func (e *Engine) applyClaudePayloadCloaking(body []byte, input RequestInput, sessionID string, countTokens bool) ([]byte, error) {
	updated, err := applyClaudeMetadataUserID(body, deriveClaudeDeviceID(claudeIdentitySeed(input), sessionID), resolveClaudeAccountUUID(input), sessionID)
	if err != nil || countTokens {
		return updated, err
	}
	promptID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-claude-prompt\x00"+sessionID)).String()
	turnOrigin := ""
	if !input.IsSubagent {
		turnOrigin = "human"
	}
	billing := generateBillingHeader(extractFirstUserText(updated), input.IsSubagent, input.PrevRequestID, promptID, turnOrigin)
	pinnedDate := e.datePins.Pin(sessionID, e.now(input.Now))
	relocated, err := relocateClaudeSystemPrompt(updated, billing, pinnedDate, input.IsOAuth && !input.KeepCallerSystem)
	if err != nil {
		return nil, err
	}
	return signClaudeBodyCCH(relocated)
}

func applyClaudeOAuthNativeIdentity(body []byte, input RequestInput, sessionID string, countTokens bool) ([]byte, error) {
	updated, err := applyClaudeMetadataUserID(body, deriveClaudeDeviceID(claudeIdentitySeed(input), sessionID), resolveClaudeAccountUUID(input), sessionID)
	if err != nil || countTokens {
		return updated, err
	}
	fallbackBilling := generateBillingHeader(extractFirstUserText(updated), input.IsSubagent, input.PrevRequestID, "", "")
	withCCH, err := ensureClaudeBillingCCHPlaceholder(updated, fallbackBilling)
	if err != nil {
		return nil, err
	}
	return signClaudeBodyCCH(withCCH)
}

func buildClaudeHeaders(input RequestInput, body []byte, sessionID string, countTokens bool, suppressed []string, passthroughAllowlist map[string]bool) http.Header {
	h := sanitizeCrossClientHeaders(input.Headers, ProfileClaudeCodeCLI)
	requestedBetas := getHeaderValuesCI(input.Headers, "anthropic-beta")

	set := func(name, fallback string) {
		if input.ClaudeCodeNative {
			if existing := strings.TrimSpace(getHeaderCI(input.Headers, name)); existing != "" {
				delHeaderCI(h, name)
				h.Set(name, existing)
				return
			}
		}
		delHeaderCI(h, name)
		h.Set(name, fallback)
	}

	set("User-Agent", code.ClaudeCLIUserAgent)
	set("Anthropic-Version", claudeAnthropicVersion)
	set("Anthropic-Dangerous-Direct-Browser-Access", "true")
	set("X-App", "cli")
	set("X-Stainless-Arch", claudeStainlessArch)
	set("X-Stainless-Lang", claudeStainlessLang)
	set("X-Stainless-OS", claudeStainlessOS)
	set("X-Stainless-Package-Version", claudePackageVersion)
	set("X-Stainless-Retry-Count", "0")
	set("X-Stainless-Runtime", claudeStainlessRuntime)
	set("X-Stainless-Runtime-Version", claudeRuntimeVersion)
	if !countTokens {
		set("X-Stainless-Timeout", claudeStainlessTimeout)
	} else {
		delHeaderCI(h, "X-Stainless-Timeout")
	}

	delHeaderCI(h, "X-Claude-Code-Session-Id")
	h.Set("X-Claude-Code-Session-Id", sessionID)

	if promptID := strings.TrimSpace(getHeaderCI(input.Headers, "x-claude-code-prompt-id")); promptID != "" {
		delHeaderCI(h, "x-claude-code-prompt-id")
		h.Set("X-Claude-Code-Prompt-Id", deriveClaudePromptHeaderUUID(input, promptID))
	} else {
		delHeaderCI(h, "x-claude-code-prompt-id")
	}

	delHeaderCI(h, "x-client-request-id")
	h.Set("X-Client-Request-Id", uuid.NewString())

	delHeaderCI(h, "Accept")
	h.Set("Accept", "application/json")
	delHeaderCI(h, "Accept-Encoding")
	h.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	delHeaderCI(h, "Connection")
	h.Set("Connection", "keep-alive")

	betas := buildClaudeBetas(body, requestedBetas, input.IsOAuth, input.IsSubagent, countTokens, suppressed, passthroughAllowlist)
	delHeaderCI(h, "Anthropic-Beta")
	if betas != "" {
		h.Set("Anthropic-Beta", betas)
	}
	return h
}

func ensureClaudeBetaQuery(path, rawQuery string) string {
	if !isClaudeMessagesPath(path) {
		return rawQuery
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		if rawQuery == "" {
			return "beta=true"
		}
		return rawQuery + "&beta=true"
	}
	if values.Get("beta") == "" {
		values.Set("beta", "true")
	}
	return values.Encode()
}

func isClaudeCountTokensPath(path string) bool {
	return strings.Contains(strings.ToLower(path), "count_tokens")
}

func isClaudeMessagesPath(path string) bool {
	lower := strings.ToLower(strings.TrimLeft(path, "/"))
	return lower == "v1/messages" || lower == "messages" || strings.HasSuffix(lower, "/v1/messages")
}
