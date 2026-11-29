package codecloak

import (
	"maps"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
)

const (
	ClaudeCLIVersion       = "2.1.321"
	ClaudeUserAgent        = "claude-cli/" + ClaudeCLIVersion + " (external, cli)"
	ClaudePackageVersion   = "0.128.0"
	ClaudeRuntimeVersion   = "v26.12.1"
	ClaudeStainlessOS      = "MacOS"
	ClaudeStainlessArch    = "arm64"
	ClaudeStainlessLang    = "js"
	ClaudeStainlessRuntime = "node"
	ClaudeStainlessTimeout = "600"
	ClaudeAnthropicVersion = "2023-06-01"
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
	"x-client-request-id",
	"Connection",
	"Host",
	"Accept-Encoding",
	"Content-Length",
}

var claudeCountTokensHeaderOrder = []string{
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
	"anthropic-beta",
	"anthropic-dangerous-direct-browser-access",
	"anthropic-version",
	"x-app",
	"x-client-request-id",
	"Connection",
	"Host",
	"Accept-Encoding",
	"Content-Length",
}

var claudeWireHeaderCasing = map[string]string{
	"X-Stainless-Os":      "X-Stainless-OS",
	"Anthropic-Beta":      "anthropic-beta",
	"Anthropic-Version":   "anthropic-version",
	"X-App":               "x-app",
	"X-Client-Request-Id": "x-client-request-id",
	"Anthropic-Dangerous-Direct-Browser-Access": "anthropic-dangerous-direct-browser-access",
}

func ClaudeWireHeaderOrder(_, requestTarget string) []string {
	if strings.HasPrefix(requestTarget, "/v1/messages/count_tokens") || strings.Contains(requestTarget, "/count_tokens") {
		return append([]string(nil), claudeCountTokensHeaderOrder...)
	}
	return append([]string(nil), claudeMessagesHeaderOrder...)
}

func ClaudeWireHeaderCasing() map[string]string {
	return maps.Clone(claudeWireHeaderCasing)
}

func ApplyClaudeWireHeaderCasing(h http.Header) {
	ApplyWireHeaderCasing(h, claudeWireHeaderCasing)
}

func (e *Engine) cloakClaude(input RequestInput) (CloakedRequest, error) {
	countTokens := isClaudeCountTokensPath(input.Path)
	sessionID := resolveClaudeSessionUUID(input)
	body := append([]byte(nil), input.Body...)

	var table *ToolAliasTable
	if !countTokens && !input.ClaudeCodeNative && len(body) > 0 {
		secret := claudeIdentitySeed(input)
		aliased, tbl, err := AliasClaudeTools(body, secret)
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

	headers := buildClaudeHeaders(input, body, sessionID, countTokens, e.suppressedBetas(input.UpstreamKey))
	query := ensureClaudeBetaQuery(input.Path, input.Query)
	var uncloaker ResponseUncloaker
	if table != nil && table.Len() > 0 {
		uncloaker = table
	}
	return CloakedRequest{
		Headers:     headers,
		WireHeaders: ClaudeWireHeaderCasing(),
		HeaderOrder: ClaudeWireHeaderOrder,
		Query:       query,
		Body:        body,
		Uncloaker:   uncloaker,
	}, nil
}

func (e *Engine) applyClaudePayloadCloaking(body []byte, input RequestInput, sessionID string, countTokens bool) ([]byte, error) {
	deviceID := DeriveClaudeDeviceID(claudeIdentitySeed(input), sessionID)
	accountUUID := resolveClaudeAccountUUID(input)
	updated, err := ApplyClaudeMetadataUserID(body, deviceID, accountUUID, sessionID)
	if err != nil {
		return nil, err
	}
	if countTokens {
		return updated, nil
	}
	firstUser := extractFirstUserText(updated)
	promptID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("olp-claude-prompt\x00"+sessionID)).String()
	turnOrigin := ""
	if !input.IsSubagent {
		turnOrigin = "human"
	}
	billing := GenerateBillingHeader(
		true,
		ClaudeCLIVersion,
		firstUser,
		"cli",
		"",
		input.IsSubagent,
		input.PrevRequestID,
		promptID,
		turnOrigin,
	)
	pinnedDate := e.DatePins.Pin(sessionID, e.now(input.Now))
	relocated, err := RelocateClaudeSystemPrompt(updated, billing, pinnedDate, input.IsOAuth && !input.KeepCallerSystem)
	if err != nil {
		return nil, err
	}
	return SignClaudeBodyCCH(relocated)
}

func applyClaudeOAuthNativeIdentity(body []byte, input RequestInput, sessionID string, countTokens bool) ([]byte, error) {
	deviceID := DeriveClaudeDeviceID(claudeIdentitySeed(input), sessionID)
	accountUUID := resolveClaudeAccountUUID(input)
	updated, err := ApplyClaudeMetadataUserID(body, deviceID, accountUUID, sessionID)
	if err != nil {
		return nil, err
	}
	if countTokens {
		return updated, nil
	}
	firstUser := extractFirstUserText(updated)
	fallbackBilling := GenerateBillingHeader(true, ClaudeCLIVersion, firstUser, "cli", "", input.IsSubagent, input.PrevRequestID, "", "")
	withCCH, err := EnsureClaudeBillingCCHPlaceholder(updated, fallbackBilling)
	if err != nil {
		return nil, err
	}
	return SignClaudeBodyCCH(withCCH)
}

func buildClaudeHeaders(input RequestInput, body []byte, sessionID string, countTokens bool, suppressed []string) http.Header {
	h := SanitizeCrossClientHeaders(input.Headers, ProfileClaudeCodeCLI)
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

	set("User-Agent", ClaudeUserAgent)
	set("Anthropic-Version", ClaudeAnthropicVersion)
	set("Anthropic-Dangerous-Direct-Browser-Access", "true")
	set("X-App", "cli")
	set("X-Stainless-Arch", ClaudeStainlessArch)
	set("X-Stainless-Lang", ClaudeStainlessLang)
	set("X-Stainless-OS", ClaudeStainlessOS)
	set("X-Stainless-Package-Version", ClaudePackageVersion)
	set("X-Stainless-Retry-Count", "0")
	set("X-Stainless-Runtime", ClaudeStainlessRuntime)
	set("X-Stainless-Runtime-Version", ClaudeRuntimeVersion)
	if !countTokens {
		set("X-Stainless-Timeout", ClaudeStainlessTimeout)
	} else {
		delHeaderCI(h, "X-Stainless-Timeout")
	}

	delHeaderCI(h, "X-Claude-Code-Session-Id")
	h.Set("X-Claude-Code-Session-Id", sessionID)

	reqID := strings.TrimSpace(getHeaderCI(input.Headers, "x-client-request-id"))
	if !input.ClaudeCodeNative || reqID == "" {
		reqID = uuid.NewString()
	}
	delHeaderCI(h, "x-client-request-id")
	h.Set("X-Client-Request-Id", reqID)

	delHeaderCI(h, "Accept")
	h.Set("Accept", "application/json")
	delHeaderCI(h, "Accept-Encoding")
	h.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	delHeaderCI(h, "Connection")
	h.Set("Connection", "keep-alive")

	betas := BuildClaudeBetas(body, requestedBetas, input.IsOAuth, input.IsSubagent, countTokens, suppressed)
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
