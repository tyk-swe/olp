package cloak

import (
	"bytes"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var validClaudeBetaTokenRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}[a-z0-9]$`)

func isValidClaudeBetaToken(token string) bool {
	return validClaudeBetaTokenRe.MatchString(token)
}

// ManagedClaudeBetas returns a sorted copy of all managed Anthropic-Beta tokens.
func ManagedClaudeBetas() []string {
	return slices.Sorted(maps.Keys(managedClaudeBetas))
}

// IsManagedClaudeBeta reports whether token is a known managed Anthropic-Beta token.
func IsManagedClaudeBeta(token string) bool {
	return managedClaudeBetas[strings.TrimSpace(token)]
}

const (
	betaClaudeCode            = "claude-code-20250219"
	betaOAuth                 = "oauth-2025-04-20"
	betaContext1M             = "context-1m-2025-08-07"
	betaInterleavedThinking   = "interleaved-thinking-2025-05-14"
	betaRedactThinking        = "redact-thinking-2026-02-12"
	betaContextManagement     = "context-management-2025-06-27"
	betaPromptCachingScope    = "prompt-caching-scope-2026-01-05"
	betaMidConvSystem         = "mid-conversation-system-2026-04-07"
	betaPerTurnControl        = "per-turn-control-2026-07-01"
	betaPerTurnTiming         = "timing-2026-09-09"
	betaMidConvToolChanges    = "mid-conversation-tool-changes-2026-07-01"
	betaInlineTools           = "inline-tools-2026-09-15"
	betaAdvisorTool           = "advisor-tool-2026-03-01"
	betaToolProvenance        = "tool-provenance-2026-10-26"
	betaThinkingTokenCount    = "thinking-token-count-2026-05-13"
	betaAdvancedToolUse       = "advanced-tool-use-2025-11-20"
	betaMidConvSystemClearAt  = "mid-conversation-system-clear-at-2026-08-21"
	betaEffort                = "effort-2025-11-24"
	betaDangerousToolUse      = "dangerous-tool-use-2026-09-03"
	betaServerSideFallback    = "server-side-fallback-2026-06-01"
	betaFallbackCredit        = "fallback-credit-2026-06-01"
	betaStructuredOutputs     = "structured-outputs-2025-12-15"
	betaThinkingBinding       = "thinking-binding-controls-2026-08-01"
	betaThinkingDisplayUpdate = "thinking-display-updates-2026-08-18"
	betaThinkingResumption    = "thinking-resumption-2026-07-17"
	betaFastMode              = "fast-mode-2026-02-01"
	betaAFKMode               = "afk-mode-2026-01-31"
	betaExtendedCacheTTL      = "extended-cache-ttl-2025-04-11"
	betaPromptCachingEvict    = "prompt-caching-evict-2026-05-12"
	betaCacheDiagnosis        = "cache-diagnosis-2026-04-07"
	betaMessageThreads        = "message-threads-2026-08-12"
	betaTokenCounting         = "token-counting-2024-11-01"
)

var managedClaudeBetas = map[string]bool{
	betaClaudeCode: true, betaOAuth: true, betaContext1M: true, betaInterleavedThinking: true,
	betaRedactThinking: true, betaContextManagement: true, betaPromptCachingScope: true,
	betaMidConvSystem: true, betaPerTurnControl: true, betaPerTurnTiming: true,
	betaMidConvToolChanges: true, betaInlineTools: true, betaAdvisorTool: true, betaToolProvenance: true,
	betaThinkingTokenCount: true, betaAdvancedToolUse: true, betaMidConvSystemClearAt: true,
	betaEffort: true, betaDangerousToolUse: true, betaServerSideFallback: true,
	betaFallbackCredit: true, betaStructuredOutputs: true, betaThinkingBinding: true,
	betaThinkingDisplayUpdate: true, betaThinkingResumption: true, betaFastMode: true,
	betaAFKMode: true, betaExtendedCacheTTL: true, betaPromptCachingEvict: true,
	betaCacheDiagnosis: true, betaMessageThreads: true, betaTokenCounting: true,
}

type claudeBodyFeatures struct {
	model                  string
	hasThinkingDisplay     bool
	thinkingDisplayUpdates bool
	thinkingActive         bool
	hasThinkingBinding     bool
	hasAdvisorTool         bool
	hasAdvancedToolUse     bool
	hasSafeguards          bool
	hasFallbacks           bool
	hasFallbackCredit      bool
	hasStructuredOutput    bool
	hasSpeedFast           bool
	has1hTTL               bool
	hasEvictOnComplete     bool
	hasDiagnostics         bool
	hasThread              bool
}

func buildClaudeBetas(body []byte, requestedValues []string, oauth, isSubagent, countTokens bool, suppressed []string, passthroughAllowlist map[string]bool) string {
	requested, passthrough := parseRequestedBetas(requestedValues, passthroughAllowlist)
	features := inspectClaudeBody(body)
	suppressedSet := make(map[string]bool, len(suppressed))
	for _, s := range suppressed {
		suppressedSet[strings.TrimSpace(s)] = true
	}

	betas := make([]string, 0, 20)
	add := func(beta string) {
		if beta == "" || suppressedSet[beta] || slices.Contains(betas, beta) {
			return
		}
		betas = append(betas, beta)
	}

	haiku55 := isHaiku55Model(features.model)
	if !haiku55 {
		add(betaClaudeCode)
	}
	if oauth {
		add(betaOAuth)
	}
	if countTokens {
		add(betaTokenCounting)
	}
	if requested[betaContext1M] || strings.Contains(strings.ToLower(features.model), "[1m]") {
		add(betaContext1M)
	}
	add(betaInterleavedThinking)
	if !features.hasThinkingDisplay {
		add(betaRedactThinking)
	}
	add(betaContextManagement)
	add(betaPromptCachingScope)
	if haiku55 {
		add(betaClaudeCode)
	}
	appendFeatureBetas(add, features, requested, oauth, isSubagent, countTokens)
	for _, unknown := range passthrough {
		add(unknown)
	}
	return strings.Join(betas, ",")
}

func appendFeatureBetas(add func(string), f claudeBodyFeatures, req map[string]bool, oauth, isSubagent, countTokens bool) {
	features := []struct {
		beta string
		on   bool
	}{
		{betaMidConvSystem, req[betaMidConvSystem]},
		{betaPerTurnControl, req[betaPerTurnControl]},
		{betaPerTurnTiming, req[betaPerTurnTiming]},
		{betaMidConvToolChanges, !isSonnet5Model(f.model)},
		{betaInlineTools, req[betaInlineTools]},
		{betaAdvisorTool, req[betaAdvisorTool] || f.hasAdvisorTool},
		{betaToolProvenance, !countTokens || req[betaToolProvenance]},
		{betaThinkingTokenCount, true},
		{betaAdvancedToolUse, req[betaAdvancedToolUse] || f.hasAdvancedToolUse},
		{betaMidConvSystemClearAt, req[betaMidConvSystemClearAt]},
		{betaEffort, req[betaEffort] || f.thinkingActive},
		{betaDangerousToolUse, req[betaDangerousToolUse] || f.hasSafeguards},
		{betaServerSideFallback, req[betaServerSideFallback] || f.hasFallbacks},
		{betaFallbackCredit, req[betaFallbackCredit] || f.hasFallbackCredit || (oauth && f.hasFallbacks)},
		{betaStructuredOutputs, req[betaStructuredOutputs] || f.hasStructuredOutput},
		{betaThinkingBinding, req[betaThinkingBinding] || f.hasThinkingBinding},
		{betaThinkingDisplayUpdate, req[betaThinkingDisplayUpdate] || f.thinkingDisplayUpdates},
		{betaThinkingResumption, req[betaThinkingResumption]},
		{betaFastMode, req[betaFastMode] || f.hasSpeedFast},
		{betaAFKMode, req[betaAFKMode]},
		{betaExtendedCacheTTL, !countTokens && ((oauth && !isSubagent) || req[betaExtendedCacheTTL] || f.has1hTTL)},
		{betaPromptCachingEvict, req[betaPromptCachingEvict] || f.hasEvictOnComplete},
		{betaCacheDiagnosis, req[betaCacheDiagnosis] || f.hasDiagnostics},
		{betaMessageThreads, req[betaMessageThreads] || f.hasThread},
	}
	for _, item := range features {
		if item.on {
			add(item.beta)
		}
	}
}

func parseRequestedBetas(values []string, allowlist map[string]bool) (map[string]bool, []string) {
	req := make(map[string]bool)
	var passthrough []string
	for _, raw := range values {
		for part := range strings.SplitSeq(raw, ",") {
			token := strings.TrimSpace(part)
			if token == "" || !isValidClaudeBetaToken(token) {
				continue
			}
			if managedClaudeBetas[token] {
				req[token] = true
				continue
			}
			if allowlist[token] && !slices.Contains(passthrough, token) {
				req[token] = true
				passthrough = append(passthrough, token)
			}
		}
	}
	return req, passthrough
}

func inspectClaudeBody(body []byte) claudeBodyFeatures {
	var f claudeBodyFeatures
	if len(body) == 0 {
		return f
	}
	f.hasEvictOnComplete = bytes.Contains(body, []byte(`"evict_on_complete"`))
	f.has1hTTL = bytes.Contains(body, []byte(`"ttl":"1h"`)) || bytes.Contains(body, []byte(`"ttl": "1h"`))

	var root map[string]json.RawMessage
	if json.Unmarshal(body, &root) != nil {
		return f
	}
	_ = json.Unmarshal(root["model"], &f.model)
	_, f.hasSafeguards = root["safeguards"]
	_, f.hasFallbacks = root["fallbacks"]
	_, f.hasFallbackCredit = root["fallback_credit_token"]
	_, f.hasDiagnostics = root["diagnostics"]
	_, f.hasThread = root["thread"]
	if _, ok := root["output_format"]; ok {
		f.hasStructuredOutput = true
	}
	if rawSpeed, ok := root["speed"]; ok {
		var speed string
		if json.Unmarshal(rawSpeed, &speed) == nil && speed == "fast" {
			f.hasSpeedFast = true
		}
	}
	inspectClaudeThinking(root["thinking"], &f)
	inspectClaudeTools(root["tools"], &f)
	return f
}

func inspectClaudeThinking(raw json.RawMessage, f *claudeBodyFeatures) {
	if len(raw) == 0 {
		return
	}
	var t struct {
		Type         string          `json:"type"`
		Display      string          `json:"display"`
		BlockBinding json.RawMessage `json:"block_binding"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return
	}
	f.thinkingActive = t.Type != "" && t.Type != "disabled"
	f.hasThinkingDisplay = t.Display != ""
	f.thinkingDisplayUpdates = t.Display == "updates"
	f.hasThinkingBinding = len(t.BlockBinding) > 0
}

func inspectClaudeTools(raw json.RawMessage, f *claudeBodyFeatures) {
	if len(raw) == 0 {
		return
	}
	var tools []struct {
		Type         string `json:"type"`
		DeferLoading bool   `json:"defer_loading"`
	}
	if json.Unmarshal(raw, &tools) != nil {
		return
	}
	for _, tool := range tools {
		if strings.HasPrefix(tool.Type, "advisor_") {
			f.hasAdvisorTool = true
		}
		if tool.DeferLoading || strings.HasPrefix(tool.Type, "tool_search_") {
			f.hasAdvancedToolUse = true
		}
	}
}

func isHaiku55Model(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return m == "claude-haiku-5-5" || strings.HasPrefix(m, "claude-haiku-5-5-") || strings.HasPrefix(m, "claude-haiku-5-5[")
}

func isSonnet5Model(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if strings.HasPrefix(m, "claude-sonnet-5-5") {
		return false
	}
	return m == "claude-sonnet-5" || strings.HasPrefix(m, "claude-sonnet-5-") || strings.HasPrefix(m, "claude-sonnet-5[")
}
