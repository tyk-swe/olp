package codecloak

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const (
	CodexVersion       = "0.154.0"
	CodexOriginator    = "codex_cli_rs"
	CodexTUIOriginator = "codex-tui"
	CodexUserAgent     = "codex-tui/" + CodexVersion + " (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; " + CodexVersion + ")"
	CodexHTTPBeta      = "responses=experimental"
	CodexWebSocketBeta = "responses_websockets=2026-02-06"
	CodexDefaultPrompt = "You are a helpful coding assistant."
)

var gptVersionRe = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:$|-)`)

func (e *Engine) cloakCodex(input RequestInput) (CloakedRequest, error) {
	body := append([]byte(nil), input.Body...)
	sessionID := resolveCodexSessionID(input, body)
	model := strings.TrimSpace(input.Model)
	tier := strings.TrimSpace(input.ServiceTier)

	if len(body) > 0 {
		shaped, detectedModel, detectedTier, err := ShapeCodexBody(body, sessionID, !input.IsTranslated)
		if err != nil {
			return CloakedRequest{}, err
		}
		body = shaped
		if model == "" {
			model = detectedModel
		}
		if tier == "" {
			tier = detectedTier
		}
	}

	headers := buildCodexHeaders(input, sessionID, model, tier, e.lookupCodexTurnState(input, sessionID))
	contentEncoded := ""
	if input.CompressZstd && !input.IsWebSocket && len(body) > 0 && isCodexResponsesPath(input.Path) {
		compressed, err := CompressZstd(body)
		if err != nil {
			return CloakedRequest{}, err
		}
		if len(compressed) < len(body) {
			body = compressed
			contentEncoded = "zstd"
			headers.Set("Content-Encoding", "zstd")
		}
	}

	return CloakedRequest{
		Headers:        headers,
		Query:          input.Query,
		Body:           body,
		ContentEncoded: contentEncoded,
		SessionID:      sessionID,
	}, nil
}

func (e *Engine) lookupCodexTurnState(input RequestInput, sessionID string) string {
	if s := strings.TrimSpace(input.TurnState); s != "" {
		return s
	}
	if e != nil && e.TurnStates != nil && input.AccountID != "" {
		if existing := strings.TrimSpace(getHeaderCI(input.Headers, "X-Codex-Turn-State")); existing != "" {
			if e.TurnStates.BelongsToAccount(input.AccountID, existing) {
				return existing
			}
		}
		return e.TurnStates.Get(input.AccountID, sessionID)
	}
	return ""
}

func buildCodexHeaders(input RequestInput, sessionID, model, tier, turnState string) http.Header {
	h := SanitizeCrossClientHeaders(input.Headers, ProfileCodexCLI)
	delHeaderCI(h, "User-Agent")
	delHeaderCI(h, "Originator")
	delHeaderCI(h, "Session_id")
	delHeaderCI(h, "Conversation_id")
	delHeaderCI(h, "X-Codex-Turn-State")
	delHeaderCI(h, "X-Codex-Routing-Hint")

	h.Set("User-Agent", CodexUserAgent)
	h.Set("Originator", CodexTUIOriginator)
	if v := strings.TrimSpace(getHeaderCI(input.Headers, "Version")); v != "" {
		h.Set("Version", v)
	} else {
		h.Set("Version", CodexVersion)
	}
	if input.IsWebSocket {
		h.Set("Openai-Beta", CodexWebSocketBeta)
	} else {
		h.Set("Openai-Beta", CodexHTTPBeta)
		if input.Stream {
			h.Set("Accept", "text/event-stream")
		} else {
			h.Set("Accept", "application/json")
		}
		h.Set("Accept-Encoding", "gzip, deflate, br, zstd")
		h.Set("Connection", "Keep-Alive")
	}
	if sessionID != "" {
		h.Set("Session-Id", sessionID)
		h.Set("Thread-Id", sessionID)
	}
	if model != "" {
		hint := "model=" + model
		if tier != "" {
			hint += ";tier=" + tier
		}
		h.Set("X-Codex-Routing-Hint", hint)
	}
	if turnState != "" && !input.IsWebSocket {
		h.Set("X-Codex-Turn-State", turnState)
	}
	return h
}

func ShapeCodexBody(body []byte, sessionID string, native bool) ([]byte, string, string, error) {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil || m == nil {
		return body, "", "", nil
	}

	if !native {
		for _, k := range []string{
			"max_output_tokens", "max_completion_tokens", "temperature", "top_p",
			"previous_response_id", "user", "safety_identifier", "prompt_cache_options",
		} {
			delete(m, k)
		}
	}

	if tier, ok := m["service_tier"].(string); ok {
		if tier == "fast" {
			m["service_tier"] = "priority"
		} else if tier != "priority" && tier != "ultrafast" {
			delete(m, "service_tier")
		}
	}

	model, _ := m["model"].(string)
	tier, _ := m["service_tier"].(string)
	normalizeCodexInputAndInstructions(m, model, sessionID, native)
	if !native {
		m["store"] = false
		m["stream"] = true
		ensureCodexReasoningInclude(m)
	}

	out, err := marshalNoEscape(m)
	if err != nil {
		return nil, model, tier, err
	}
	return out, model, tier, nil
}

func normalizeCodexInputAndInstructions(m map[string]any, model, sessionID string, native bool) {
	if s, ok := m["input"].(string); ok {
		m["input"] = []any{map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": s,
			}},
		}}
	}
	input, _ := m["input"].([]any)
	input = normalizeCodexItems(input)
	if key, _ := m["prompt_cache_key"].(string); strings.TrimSpace(key) == "" && sessionID != "" {
		m["prompt_cache_key"] = sessionID
	}

	instructions, _ := m["instructions"].(string)
	if strings.TrimSpace(instructions) == "" && !native {
		instructions = CodexDefaultPrompt
	}
	if instructions != "" && CodexInstructionsAfterInput(model) {
		devMsg := map[string]any{
			"type": "message",
			"role": "developer",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": instructions,
			}},
		}
		input = append([]any{devMsg}, input...)
		delete(m, "instructions")
	} else if instructions != "" {
		m["instructions"] = instructions
	}
	if input != nil {
		m["input"] = input
	}
}

func normalizeCodexItems(items []any) []any {
	if len(items) == 0 {
		return items
	}
	out := make([]any, 0, len(items))
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			out = append(out, raw)
			continue
		}
		if typ, _ := item["type"].(string); typ == "item_reference" {
			continue
		}
		if callID, ok := item["call_id"].(string); ok && len(callID) > 64 {
			item["call_id"] = BoundCodexCallID(callID)
		}
		if role, _ := item["role"].(string); role == "system" {
			item["role"] = "developer"
		}
		out = append(out, item)
	}
	return out
}

func ensureCodexReasoningInclude(m map[string]any) {
	reasoning, _ := m["reasoning"].(map[string]any)
	effort, _ := reasoning["effort"].(string)
	if effort == "ultra" && reasoning != nil {
		reasoning["effort"] = "max"
	}
	if effort == "none" {
		delete(m, "include")
		return
	}
	include, _ := m["include"].([]any)
	for _, item := range include {
		if s, ok := item.(string); ok && s == "reasoning.encrypted_content" {
			return
		}
	}
	m["include"] = append(include, "reasoning.encrypted_content")
}

func BoundCodexCallID(id string) string {
	if len(id) <= 64 {
		return id
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(id)))
	return hex.EncodeToString(sum[:])
}

func CodexInstructionsAfterInput(model string) bool {
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}
	matches := gptVersionRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(model)))
	if len(matches) < 2 {
		return false
	}
	major, _ := strconv.Atoi(matches[1])
	minor, _ := strconv.Atoi(matches[2])
	return major > 6 || (major == 6 && minor >= 2)
}

func resolveCodexSessionID(input RequestInput, body []byte) string {
	if len(body) > 0 {
		var parsed struct {
			PromptCacheKey string `json:"prompt_cache_key"`
		}
		if json.Unmarshal(body, &parsed) == nil && strings.TrimSpace(parsed.PromptCacheKey) != "" {
			return strings.TrimSpace(parsed.PromptCacheKey)
		}
	}
	for _, candidate := range []string{
		getHeaderCI(input.Headers, "Session-Id"),
		getHeaderCI(input.Headers, "Thread-Id"),
		input.SessionID,
		input.ConversationID,
	} {
		if s := strings.TrimSpace(candidate); s != "" {
			return s
		}
	}
	return uuid.NewString()
}

func isCodexResponsesPath(path string) bool {
	lower := strings.ToLower(strings.Trim(path, "/"))
	return lower == "responses" || strings.HasSuffix(lower, "/responses")
}
