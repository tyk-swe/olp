package cloak

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/code"
)

const (
	codexWebSocketBeta = "responses_websockets=2026-02-06"
	codexDefaultPrompt = "You are a helpful coding assistant."
)

var (
	gptVersionRe          = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:$|-)`)
	codexSessionNamespace = uuid.MustParse("c6e4b8a1-3f2d-4c9e-9b5a-1d7f8e2c4a60")
)

func (e *Engine) SanitizeCodexPassthrough(accountID, sessionID string, headers http.Header, isWS bool) http.Header {
	h := sanitizeCrossClientHeaders(headers, ProfileCodexCLI)
	delHeaderCI(h, "Origin")
	delHeaderCI(h, "X-Codex-Turn-State")
	if !isWS {
		if turnState := e.lookupCodexTurnState(RequestInput{AccountID: accountID, Headers: headers}, sessionID); turnState != "" {
			h.Set("X-Codex-Turn-State", turnState)
		}
	}
	return h
}

func (e *Engine) cloakCodex(input RequestInput) (CloakedRequest, error) {
	body := append([]byte(nil), input.Body...)
	sessionID := resolveCodexSessionID(input, body)
	native := !input.IsTranslated

	if len(body) > 0 {
		shaped, err := shapeCodexBody(body, sessionID, native, input.CodexNative)
		if err != nil {
			return CloakedRequest{}, err
		}
		body = shaped
	}

	headers := buildCodexHeaders(input, sessionID, e.lookupCodexTurnState(input, sessionID))
	contentEncoded := ""
	if input.CompressZstd && !input.IsWebSocket && len(body) > 0 && isCodexResponsesPath(input.Path) {
		compressed, err := compressZstd(body)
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
	if e == nil || e.turnStates == nil || input.AccountID == "" {
		return ""
	}
	if state := strings.TrimSpace(input.TurnState); e.turnStates.BelongsToAccount(input.AccountID, state) {
		return state
	}
	existing := strings.TrimSpace(getHeaderCI(input.Headers, "X-Codex-Turn-State"))
	if e.turnStates.BelongsToAccount(input.AccountID, existing) {
		return existing
	}
	return e.turnStates.Get(input.AccountID, sessionID)
}

func buildCodexHeaders(input RequestInput, sessionID, turnState string) http.Header {
	h := sanitizeCrossClientHeaders(input.Headers, ProfileCodexCLI)
	delHeaderCI(h, "Origin")
	delHeaderCI(h, "Session_id")
	delHeaderCI(h, "Conversation_id")
	delHeaderCI(h, "X-Codex-Turn-State")
	delHeaderCI(h, "X-Codex-Routing-Hint")

	nativeClient := input.CodexNative && !input.IsTranslated
	set := func(name, fallback string) {
		if nativeClient {
			if existing := strings.TrimSpace(getHeaderCI(input.Headers, name)); existing != "" {
				delHeaderCI(h, name)
				h.Set(name, existing)
				return
			}
		}
		delHeaderCI(h, name)
		h.Set(name, fallback)
	}

	set("User-Agent", code.CodexTUIUserAgent)
	set("Originator", code.CodexTUIOriginator)
	if !nativeClient {
		delHeaderCI(h, "Version")
	}

	if input.IsWebSocket {
		set("Openai-Beta", codexWebSocketBeta)
	} else {
		if !nativeClient {
			delHeaderCI(h, "Openai-Beta")
		}
		if input.Stream {
			set("Accept", "text/event-stream")
		} else {
			set("Accept", "application/json")
		}
		set("Accept-Encoding", "zstd,gzip")
	}
	if sessionID != "" {
		set("Session-Id", sessionID)
		set("Thread-Id", sessionID)
		set("X-Client-Request-Id", sessionID)
		set("X-Codex-Window-Id", sessionID+":0")
	}
	if turnState != "" && !input.IsWebSocket {
		h.Set("X-Codex-Turn-State", turnState)
	}
	return h
}

func shapeCodexBody(body []byte, sessionID string, native, codexNative bool) ([]byte, error) {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil || m == nil {
		return body, nil
	}

	if native && codexNative && !codexNativeBodyNeedsShaping(m, sessionID) {
		return body, nil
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
	normalizeCodexInputAndInstructions(m, model, sessionID, native)
	if !native {
		m["store"] = false
		m["stream"] = true
		ensureCodexReasoningInclude(m)
	}

	out, err := marshalNoEscape(m)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func codexNativeBodyNeedsShaping(m map[string]any, sessionID string) bool {
	if tier, ok := m["service_tier"].(string); ok && tier != "priority" && tier != "ultrafast" {
		return true
	}
	if _, ok := m["input"].(string); ok {
		return true
	}
	if key, _ := m["prompt_cache_key"].(string); strings.TrimSpace(key) == "" && sessionID != "" || isSyntheticOLPID(key) {
		return true
	}
	model, _ := m["model"].(string)
	if instructions, _ := m["instructions"].(string); instructions != "" && codexInstructionsAfterInput(model) {
		return true
	}
	items, _ := m["input"].([]any)
	for _, raw := range items {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := item["type"].(string); typ == "item_reference" {
			return true
		}
		if callID, ok := item["call_id"].(string); ok && len(callID) > 64 {
			return true
		}
		if role, _ := item["role"].(string); role == "system" {
			return true
		}
	}
	return false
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
	if key, _ := m["prompt_cache_key"].(string); (strings.TrimSpace(key) == "" || isSyntheticOLPID(key)) && sessionID != "" {
		m["prompt_cache_key"] = sessionID
	}

	instructions, _ := m["instructions"].(string)
	if strings.TrimSpace(instructions) == "" && !native {
		instructions = codexDefaultPrompt
	}
	if instructions != "" && codexInstructionsAfterInput(model) {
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
			item["call_id"] = boundCodexCallID(callID)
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

func boundCodexCallID(id string) string {
	if len(id) <= 64 {
		return id
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(id)))
	return hex.EncodeToString(sum[:])
}

func codexInstructionsAfterInput(model string) bool {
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
	if input.CodexNative && !input.IsTranslated {
		for _, candidate := range []string{
			getHeaderCI(input.Headers, "Thread-Id"),
			getHeaderCI(input.Headers, "Session-Id"),
			input.SessionID,
			input.ConversationID,
		} {
			if s := strings.TrimSpace(candidate); s != "" {
				return normalizeCodexSessionID(input.AccountID, s, false)
			}
		}
	}
	if len(body) > 0 {
		var parsed struct {
			PromptCacheKey string `json:"prompt_cache_key"`
		}
		if json.Unmarshal(body, &parsed) == nil {
			if key := strings.TrimSpace(parsed.PromptCacheKey); key != "" && !isSyntheticOLPID(key) {
				return key
			}
		}
	}
	for _, candidate := range []string{
		getHeaderCI(input.Headers, "Session-Id"),
		getHeaderCI(input.Headers, "Thread-Id"),
		input.SessionID,
		input.ConversationID,
	} {
		if s := strings.TrimSpace(candidate); s != "" {
			return normalizeCodexSessionID(input.AccountID, s, input.IsTranslated)
		}
	}
	return uuid.NewString()
}

func isSyntheticOLPID(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), "olp:")
}

func normalizeCodexSessionID(accountID, candidate string, translated bool) string {
	if !isSyntheticOLPID(candidate) && (!translated || isValidUUID(candidate)) {
		return candidate
	}
	return uuid.NewSHA1(codexSessionNamespace, []byte(accountID+"\x00"+candidate)).String()
}

func isValidUUID(s string) bool {
	_, err := uuid.Parse(s)
	return err == nil
}

func isCodexResponsesPath(path string) bool {
	lower := strings.ToLower(strings.Trim(path, "/"))
	return lower == "responses" || strings.HasSuffix(lower, "/responses")
}
