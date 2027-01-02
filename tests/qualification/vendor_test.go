//go:build qualification

package qualification_test

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/coder/websocket"
	codewire "github.com/tyk-swe/olp/internal/code/wire"
)

const (
	vendorModel          = "fixture-model"
	antigravityModel     = "gemini-fixture-model"
	vendorAnswer         = "hello from the fixture vendor"
	vendorInputTokens    = 4
	vendorOutputTokens   = 6
	codexAccountID       = "acct-qualify"
	codexUserID          = "user-qualify"
	claudeToken          = "qualify-claude-subscription-token"
	antigravityToken     = "qualify-antigravity-access-token"
	antigravitySubject   = "qualify-google-subject"
	antigravityProjectID = "qualify-cloudcode-project"
	zaiKey               = "qualify-zai-coding-plan-key-1"
	openCodeGoKey        = "qualify-opencode-go-key-1"
	openDesignGoKey      = "sk-amr-qualify-opendesign-go-key-1"
	miniMaxKey           = "sk-cp-qualify-minimax-plan-key-1"
	kimiKey              = "qualify-kimi-code-key-1"
	qwenKey              = "sk-sp-qualify-qwen-token-plan-key-1"
	codexWSTurnState     = "fixture-ws-turn-state-1"
)

var requiredStainlessHeaders = []string{
	"X-Stainless-Arch",
	"X-Stainless-Lang",
	"X-Stainless-OS",
	"X-Stainless-Package-Version",
	"X-Stainless-Runtime",
	"X-Stainless-Runtime-Version",
}

var requiredKimiMshHeaders = []string{
	"X-Msh-Platform",
	"X-Msh-Version",
	"X-Msh-Device-Name",
	"X-Msh-Device-Model",
	"X-Msh-Device-Id",
	"X-Msh-Os-Version",
}

type vendorRequest struct {
	Model    string          `json:"model"`
	Stream   bool            `json:"stream"`
	Tools    []vendorTool    `json:"tools"`
	Input    json.RawMessage `json:"input"`
	Messages []vendorMessage `json:"messages"`
	Include  []string        `json:"include"`
	raw      []byte
}

type vendorMux struct {
	*http.ServeMux
	wsTurns        atomic.Int64
	stateMu        sync.Mutex
	wsSessionID    string
	httpTurnStates map[string]string
}

func (vm *vendorMux) recordWSSession(sessionID string) {
	if sessionID == "" {
		return
	}
	vm.stateMu.Lock()
	vm.wsSessionID = sessionID
	vm.stateMu.Unlock()
}

func (vm *vendorMux) lastWSSession() string {
	vm.stateMu.Lock()
	defer vm.stateMu.Unlock()
	return vm.wsSessionID
}

func (vm *vendorMux) recordHTTPTurnState(sessionID, turnState string) {
	if sessionID == "" || turnState == "" {
		return
	}
	vm.stateMu.Lock()
	if vm.httpTurnStates == nil {
		vm.httpTurnStates = map[string]string{}
	}
	vm.httpTurnStates[sessionID] = turnState
	vm.stateMu.Unlock()
}

func (vm *vendorMux) turnStateForSession(sessionID string) string {
	vm.stateMu.Lock()
	defer vm.stateMu.Unlock()
	return vm.httpTurnStates[sessionID]
}

func refuseVendor(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func rejectWire(w http.ResponseWriter, format string, args ...any) {
	http.Error(w, fmt.Sprintf(format, args...), http.StatusBadRequest)
}

func requestHost(r *http.Request) string {
	host := strings.TrimSpace(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(host)
}

func hasBetaToken(headers http.Header, want string) bool {
	for _, raw := range headers.Values("Anthropic-Beta") {
		for part := range strings.SplitSeq(raw, ",") {
			if strings.TrimSpace(part) == want {
				return true
			}
		}
	}
	return false
}

func headerValueCI(headers http.Header, name string) string {
	if v := strings.TrimSpace(headers.Get(name)); v != "" {
		return v
	}
	for k, vals := range headers {
		if strings.EqualFold(k, name) && len(vals) > 0 {
			if v := strings.TrimSpace(vals[0]); v != "" {
				return v
			}
		}
	}
	return ""
}

func checkNotGoUserAgent(w http.ResponseWriter, r *http.Request) bool {
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if strings.HasPrefix(strings.ToLower(ua), "go-http-client/") {
		rejectWire(w, "unexpected Go default User-Agent %q", ua)
		return false
	}
	return true
}

// Third-party plans accept the protocol, not the originating client's identity.
func checkPlanHeaders(w http.ResponseWriter, r *http.Request, clientPrefix string) bool {
	ua := strings.ToLower(strings.TrimSpace(r.UserAgent()))
	if ua == "" || strings.HasPrefix(ua, "go-http-client/") || !strings.HasPrefix(ua, clientPrefix) {
		rejectWire(w, "unexpected plan User-Agent %q", ua)
		return false
	}
	for name := range r.Header {
		lower := strings.ToLower(name)
		switch lower {
		case "originator", "session-id", "session_id", "thread-id", "chatgpt-account-id":
		default:
			if !strings.HasPrefix(lower, "x-stainless-") && !strings.HasPrefix(lower, "x-claude-code-") && !strings.HasPrefix(lower, "x-opencode-") && !strings.HasPrefix(lower, "x-codex-") {
				continue
			}
		}
		rejectWire(w, "unexpected client identity header on plan request: %s", name)
		return false
	}
	return true
}

func checkClaudeWireHeaders(w http.ResponseWriter, r *http.Request, requireOAuthBeta bool) bool {
	if got := r.URL.Query().Get("beta"); got != "true" {
		rejectWire(w, "missing or invalid query parameter beta: got %q, want %q", got, "true")
		return false
	}
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if !strings.HasPrefix(ua, "claude-cli/") {
		rejectWire(w, "missing or invalid User-Agent: got %q, want prefix %q", ua, "claude-cli/")
		return false
	}
	if ver := strings.TrimSpace(r.Header.Get("Anthropic-Version")); ver != "2023-06-01" {
		rejectWire(w, "missing or invalid Anthropic-Version: got %q, want %q", ver, "2023-06-01")
		return false
	}
	if len(r.Header.Values("Anthropic-Beta")) == 0 || strings.TrimSpace(r.Header.Get("Anthropic-Beta")) == "" {
		rejectWire(w, "missing Anthropic-Beta header")
		return false
	}
	if !requireOAuthBeta {
		return checkPlanHeaders(w, r, "claude-cli/")
	}
	for _, beta := range []string{"oauth-2025-04-20", "claude-code-20250219"} {
		if !hasBetaToken(r.Header, beta) {
			rejectWire(w, "missing required Anthropic-Beta token %q in %q", beta, strings.Join(r.Header.Values("Anthropic-Beta"), ","))
			return false
		}
	}
	for _, name := range requiredStainlessHeaders {
		if headerValueCI(r.Header, name) == "" {
			rejectWire(w, "missing required Stainless header %s", name)
			return false
		}
	}
	if strings.TrimSpace(r.Header.Get("X-Claude-Code-Session-Id")) == "" {
		rejectWire(w, "missing X-Claude-Code-Session-Id header")
		return false
	}
	if app := headerValueCI(r.Header, "X-App"); app != "cli" {
		rejectWire(w, "missing or invalid X-App header: got %q, want %q", app, "cli")
		return false
	}
	return true
}

func checkClaudeOAuthBody(w http.ResponseWriter, raw []byte) bool {
	var body struct {
		System   json.RawMessage `json:"system"`
		Metadata struct {
			UserID string `json:"user_id"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		rejectWire(w, "invalid Claude request JSON: %v", err)
		return false
	}
	billingText, ok := extractClaudeBillingText(body.System)
	if !ok {
		rejectWire(w, "missing x-anthropic-billing-header in system")
		return false
	}
	if !hasSignedCCH(billingText) {
		rejectWire(w, "missing or unsigned billing header cch= tag in %q", billingText)
		return false
	}
	if !checkOrderedClaudeUserID(body.Metadata.UserID) {
		rejectWire(w, "invalid metadata.user_id: %q", body.Metadata.UserID)
		return false
	}
	return true
}

func extractClaudeBillingText(sysRaw json.RawMessage) (string, bool) {
	if len(bytes.TrimSpace(sysRaw)) == 0 {
		return "", false
	}
	var sysStr string
	if json.Unmarshal(sysRaw, &sysStr) == nil {
		trimmed := strings.TrimLeftFunc(sysStr, unicode.IsSpace)
		if strings.HasPrefix(trimmed, "x-anthropic-billing-header:") {
			return trimmed, true
		}
		return "", false
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(sysRaw, &blocks) != nil || len(blocks) == 0 {
		return "", false
	}
	if blocks[0].Type != "" && blocks[0].Type != "text" {
		return "", false
	}
	trimmed := strings.TrimLeftFunc(blocks[0].Text, unicode.IsSpace)
	if !strings.HasPrefix(trimmed, "x-anthropic-billing-header:") {
		return "", false
	}
	return trimmed, true
}

func hasSignedCCH(billingText string) bool {
	const prefix = "cch="
	for pos := 0; pos < len(billingText); {
		rel := strings.Index(billingText[pos:], prefix)
		if rel < 0 {
			return false
		}
		start := pos + rel + len(prefix)
		end := start + 5
		if end <= len(billingText) && (end == len(billingText) || billingText[end] == ';') {
			tag := billingText[start:end]
			if isLowerHex5(tag) && tag != "00000" {
				return true
			}
		}
		pos = start
	}
	return false
}

func isLowerHex5(s string) bool {
	if len(s) != 5 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func checkOrderedClaudeUserID(raw string) bool {
	trimmed := bytes.TrimSpace([]byte(raw))
	if len(trimmed) < 2 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	wantOrder := []string{"device_id", "account_uuid", "session_id"}
	matched := 0
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		if matched < len(wantOrder) {
			if key != wantOrder[matched] {
				return false
			}
			var val string
			if err := dec.Decode(&val); err != nil || strings.TrimSpace(val) == "" {
				return false
			}
			matched++
			continue
		}
		var ignored json.RawMessage
		if err := dec.Decode(&ignored); err != nil {
			return false
		}
	}
	endTok, err := dec.Token()
	if err != nil || endTok != json.Delim('}') {
		return false
	}
	return matched == len(wantOrder)
}

func checkKimiWireHeaders(w http.ResponseWriter, r *http.Request) bool {
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if !strings.HasPrefix(ua, "kimi-code-cli/") {
		rejectWire(w, "missing or invalid Kimi User-Agent: got %q, want prefix %q", ua, "kimi-code-cli/")
		return false
	}
	for _, name := range requiredKimiMshHeaders {
		if headerValueCI(r.Header, name) == "" {
			rejectWire(w, "missing required Kimi header %s", name)
			return false
		}
	}
	return true
}

func checkCodexWireHeaders(w http.ResponseWriter, r *http.Request, isWS bool) bool {
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if ua == "" || strings.HasPrefix(strings.ToLower(ua), "go-http-client/") {
		rejectWire(w, "missing or invalid Codex User-Agent: got %q", ua)
		return false
	}
	if strings.TrimSpace(r.Header.Get("Originator")) == "" {
		rejectWire(w, "missing Codex Originator header")
		return false
	}
	if headerValueCI(r.Header, "Session-Id") == "" && headerValueCI(r.Header, "Thread-Id") == "" && headerValueCI(r.Header, "Session_id") == "" {
		rejectWire(w, "missing Codex Session-Id/Thread-Id header")
		return false
	}
	if isWS {
		beta := strings.TrimSpace(r.Header.Get("Openai-Beta"))
		if !strings.Contains(beta, "responses_websockets=") {
			rejectWire(w, "missing or invalid Codex WebSocket Openai-Beta header: got %q", beta)
			return false
		}
	}
	return true
}

func checkOpenCodeWireHeaders(w http.ResponseWriter, r *http.Request, checkNoProject bool) bool {
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if !strings.HasPrefix(strings.ToLower(ua), "opencode/") {
		rejectWire(w, "missing or invalid OpenCode User-Agent: got %q, want prefix %q", ua, "opencode/")
		return false
	}
	if strings.TrimSpace(r.Header.Get("X-Opencode-Session-Id")) == "" {
		rejectWire(w, "missing X-Opencode-Session-Id header")
		return false
	}
	if checkNoProject && r.Header.Get("X-Opencode-Project") != "" {
		rejectWire(w, "unexpected X-Opencode-Project header on native OpenCode request: got %q", r.Header.Get("X-Opencode-Project"))
		return false
	}
	return true
}

func checkAntigravityWireHeaders(w http.ResponseWriter, r *http.Request, stream bool) bool {
	ua := strings.TrimSpace(r.Header.Get("User-Agent"))
	if !strings.HasPrefix(ua, "antigravity/hub/") {
		rejectWire(w, "missing or invalid Antigravity User-Agent: got %q, want prefix %q", ua, "antigravity/hub/")
		return false
	}
	if stream {
		if got := r.URL.Query().Get("alt"); got != "sse" {
			rejectWire(w, "missing or invalid Antigravity stream query alt: got %q, want %q", got, "sse")
			return false
		}
	}
	return true
}

func decodeVendor(w http.ResponseWriter, r *http.Request, errBody string) (vendorRequest, bool) {
	var request vendorRequest
	raw, readErr := io.ReadAll(r.Body)
	body, decodeErr := codewire.Decode(raw, r.Header.Get("Content-Encoding"), codewire.MaxBody)
	if err := cmp.Or(readErr, decodeErr, json.Unmarshal(body, &request)); err != nil || request.Model != vendorModel {
		refuseVendor(w, http.StatusNotFound, errBody)
		return vendorRequest{}, false
	}
	request.raw = body
	return request, true
}

func bearer(r *http.Request) string {
	return r.Header.Get("Authorization")
}

func writeChatResponse(w http.ResponseWriter, stream bool) {
	usage := fmt.Sprintf(`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`, vendorInputTokens, vendorOutputTokens, vendorInputTokens+vendorOutputTokens)
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":%s}`, vendorModel, vendorAnswer, usage)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", vendorModel, vendorAnswer)
	_, _ = fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":%s}\n\n", vendorModel, usage)
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
}

func responsesEvents(answer string) ([]map[string]any, map[string]any) {
	message := map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": answer, "annotations": []any{}}}}
	response := map[string]any{
		"id": "resp_fixture", "object": "response", "created_at": 1, "model": vendorModel, "status": "completed", "error": nil, "incomplete_details": nil,
		"output": []any{message},
		"usage":  map[string]int{"input_tokens": vendorInputTokens, "output_tokens": vendorOutputTokens, "total_tokens": vendorInputTokens + vendorOutputTokens},
	}
	events := []map[string]any{
		{"type": "response.created", "sequence_number": 0, "response": map[string]any{"id": "resp_fixture", "object": "response", "created_at": 1, "model": vendorModel, "status": "in_progress", "error": nil, "incomplete_details": nil, "output": []any{}, "usage": nil}},
		{"type": "response.output_item.added", "sequence_number": 1, "output_index": 0, "item": map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}}},
		{"type": "response.content_part.added", "sequence_number": 2, "item_id": "msg_fixture", "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}},
		{"type": "response.output_text.delta", "sequence_number": 3, "item_id": "msg_fixture", "output_index": 0, "content_index": 0, "delta": answer, "logprobs": []any{}},
		{"type": "response.output_item.done", "sequence_number": 4, "output_index": 0, "item": message},
		{"type": "response.completed", "sequence_number": 5, "response": response},
	}
	return events, response
}

func writeMessagesResponse(w http.ResponseWriter, request vendorRequest) {
	answer, toolCall := messagesToolLoop(request)
	if toolCall {
		writeMessagesToolCall(w, request.firstTool())
		return
	}
	if !request.Stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"msg_fixture","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":%q}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":%d,"output_tokens":%d}}`, vendorModel, answer, vendorInputTokens, vendorOutputTokens)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":%q,\"content\":[],\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":%d,\"output_tokens\":0}}}\n\n", vendorModel, vendorInputTokens)
	_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
	_, _ = fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", answer)
	_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
	_, _ = fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":%d}}\n\n", vendorOutputTokens)
	_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

func newVendorMux(codexToken string) *vendorMux {
	vm := &vendorMux{ServeMux: http.NewServeMux()}
	mux := vm.ServeMux
	openAIError := `{"error":{"message":"unknown model","type":"invalid_request_error","code":"model_not_found"}}`
	badKey := `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`
	anthropicAuthErr := `{"type":"error","error":{"type":"authentication_error","message":"bad key"}}`
	anthropicNotFoundErr := `{"type":"error","error":{"type":"not_found_error","message":"unknown model"}}`

	// OpenCode Go chat completions (opencode.ai)
	mux.HandleFunc("POST /inference/go/openai/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != "Bearer "+openCodeGoKey {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		request, ok := decodeVendor(w, r, openAIError)
		if !ok {
			return
		}
		// Both cloaked synthetic probes and native OpenCode requests emit
		// opencode/* User-Agent and X-Opencode-Session-Id; native streaming
		// requests must not carry X-Opencode-Project from compatibility shaping.
		if !checkOpenCodeWireHeaders(w, r, request.Stream) {
			return
		}
		writeChatResponse(w, request.Stream)
	})

	// OpenDesign Go / MiniMax chat completions (/v1/chat/completions)
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		expectedKey := openDesignGoKey
		if host := requestHost(r); host == "api.minimax.io" || host == "api.minimax.cn" {
			expectedKey = miniMaxKey
		}
		if bearer(r) != "Bearer "+expectedKey {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		request, ok := decodeVendor(w, r, openAIError)
		if !ok {
			return
		}
		if !checkNotGoUserAgent(w, r) {
			return
		}
		if request.Stream && !checkPlanHeaders(w, r, "opencode/") {
			return
		}
		writeChatResponse(w, request.Stream)
	})

	// Kimi non-messages chat completions (/coding/v1/chat/completions)
	mux.HandleFunc("POST /coding/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != "Bearer "+kimiKey {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		request, ok := decodeVendor(w, r, openAIError)
		if !ok {
			return
		}
		if request.Stream && strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.UserAgent())), "opencode/") {
			if !checkPlanHeaders(w, r, "opencode/") {
				return
			}
		} else if !checkKimiWireHeaders(w, r) {
			return
		}
		writeChatResponse(w, request.Stream)
	})

	// Codex & ZAI Responses over HTTP
	responses := func(w http.ResponseWriter, r *http.Request) {
		token, account := codexToken, codexAccountID
		isCodex := r.URL.Path == "/backend-api/codex/responses"
		if !isCodex {
			token, account = zaiKey, ""
		}
		if bearer(r) != "Bearer "+token || r.Header.Get("Chatgpt-Account-Id") != account {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		request, ok := decodeVendor(w, r, openAIError)
		if !ok {
			return
		}
		if isCodex {
			if !checkCodexWireHeaders(w, r, false) {
				return
			}
			sessionID := cmp.Or(headerValueCI(r.Header, "Session-Id"), headerValueCI(r.Header, "Thread-Id"))
			vm.recordHTTPTurnState(sessionID, headerValueCI(r.Header, "X-Codex-Turn-State"))
		} else {
			if !checkNotGoUserAgent(w, r) {
				return
			}
			if request.Stream && !checkPlanHeaders(w, r, "codex") {
				return
			}
		}
		answer, toolCall := responsesToolLoop(request)
		if toolCall {
			writeResponsesToolCall(w, request.firstTool(), slices.Contains(request.Include, "reasoning.encrypted_content"))
			return
		}
		events, response := responsesEvents(answer)
		if !request.Stream {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(response)
			return
		}
		writeSSE(w, events...)
	}
	mux.HandleFunc("POST /backend-api/codex/responses", responses)
	mux.HandleFunc("POST /api/v1/responses", responses)

	// Codex Responses over WebSocket
	mux.HandleFunc("GET /backend-api/codex/responses", func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != "Bearer "+codexToken || r.Header.Get("Chatgpt-Account-Id") != codexAccountID {
			refuseVendor(w, http.StatusUnauthorized, badKey)
			return
		}
		if !checkCodexWireHeaders(w, r, true) {
			return
		}
		sessionID := cmp.Or(headerValueCI(r.Header, "Session-Id"), headerValueCI(r.Header, "Thread-Id"))
		vm.recordWSSession(sessionID)
		w.Header().Set("X-Codex-Turn-State", codexWSTurnState)
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(codewire.MaxBody)
		for {
			kind, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if kind != websocket.MessageText && kind != websocket.MessageBinary {
				continue
			}
			var frame struct {
				Type               string          `json:"type"`
				Model              string          `json:"model"`
				PreviousResponseID string          `json:"previous_response_id"`
				Tools              []vendorTool    `json:"tools"`
				Input              json.RawMessage `json:"input"`
				Include            []string        `json:"include"`
			}
			if err := json.Unmarshal(data, &frame); err != nil || frame.Type != "response.create" || frame.Model != vendorModel {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid response.create frame")
				return
			}
			vm.wsTurns.Add(1)
			req := vendorRequest{
				Model:   frame.Model,
				Stream:  true,
				Tools:   frame.Tools,
				Input:   frame.Input,
				Include: frame.Include,
				raw:     data,
			}
			var items []vendorItem
			_ = json.Unmarshal(frame.Input, &items)
			hasOutput := slices.ContainsFunc(items, func(item vendorItem) bool {
				return item.Type == "function_call_output" && item.CallID == fixtureCallID
			})
			var events []map[string]any
			switch {
			case hasOutput:
				answer := toolLoopAnswer
				if frame.PreviousResponseID == "" && slices.Contains(frame.Include, "reasoning.encrypted_content") {
					reasoning := slices.IndexFunc(items, func(item vendorItem) bool {
						return item.Type == "reasoning" && item.EncryptedContent == fixtureReasoning
					})
					call := slices.IndexFunc(items, func(item vendorItem) bool {
						return item.Type == "function_call" && item.CallID == fixtureCallID
					})
					if reasoning < 0 || reasoning > call {
						answer = reasoningLost
					}
				}
				events, _ = responsesEvents(answer)
			case bytes.Contains(data, []byte(toolLoopPrompt)) && req.firstTool() != "":
				events = responsesToolCallEvents(req.firstTool(), slices.Contains(frame.Include, "reasoning.encrypted_content"))
			default:
				events, _ = responsesEvents(vendorAnswer)
			}
			for _, event := range events {
				encoded, err := json.Marshal(event)
				if err != nil {
					return
				}
				if err := conn.Write(r.Context(), websocket.MessageText, encoded); err != nil {
					return
				}
			}
		}
	})

	// Anthropic Messages: Claude (api.anthropic.com) & OpenDesign Go (/v1/messages)
	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		if requestHost(r) == "amr-link.open-design.ai" {
			if bearer(r) != "Bearer "+openDesignGoKey {
				refuseVendor(w, http.StatusUnauthorized, anthropicAuthErr)
				return
			}
			request, ok := decodeVendor(w, r, anthropicNotFoundErr)
			if !ok {
				return
			}
			if !checkNotGoUserAgent(w, r) {
				return
			}
			if request.Stream && !checkClaudeWireHeaders(w, r, false) {
				return
			}
			writeMessagesResponse(w, request)
			return
		}
		if bearer(r) != "Bearer "+claudeToken {
			refuseVendor(w, http.StatusUnauthorized, anthropicAuthErr)
			return
		}
		if !checkClaudeWireHeaders(w, r, true) {
			return
		}
		request, ok := decodeVendor(w, r, anthropicNotFoundErr)
		if !ok {
			return
		}
		if !checkClaudeOAuthBody(w, request.raw) {
			return
		}
		writeMessagesResponse(w, request)
	})

	// Coding-plan Anthropic Messages endpoints (ZAI, MiniMax, Qwen, Kimi)
	planMessages := func(expectedToken string, apiKeyHeader bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if apiKeyHeader {
				if r.Header.Get("X-Api-Key") != expectedToken || bearer(r) != "" {
					refuseVendor(w, http.StatusUnauthorized, anthropicAuthErr)
					return
				}
			} else if bearer(r) != "Bearer "+expectedToken {
				refuseVendor(w, http.StatusUnauthorized, anthropicAuthErr)
				return
			}
			request, ok := decodeVendor(w, r, anthropicNotFoundErr)
			if !ok {
				return
			}
			if !checkNotGoUserAgent(w, r) {
				return
			}
			if request.Stream && !checkClaudeWireHeaders(w, r, false) {
				return
			}
			writeMessagesResponse(w, request)
		}
	}
	mux.HandleFunc("POST /api/anthropic/v1/messages", planMessages(zaiKey, false))
	mux.HandleFunc("POST /anthropic/v1/messages", planMessages(miniMaxKey, false))
	mux.HandleFunc("POST /apps/anthropic/v1/messages", planMessages(qwenKey, false))
	mux.HandleFunc("POST /coding/v1/messages", planMessages(kimiKey, true))

	// Antigravity Cloud Code Gemini endpoints (daily-cloudcode-pa.googleapis.com)
	antigravityHandler := func(stream bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if bearer(r) != "Bearer "+antigravityToken {
				refuseVendor(w, http.StatusUnauthorized, `{"error":{"code":401,"message":"bad key","status":"UNAUTHENTICATED"}}`)
				return
			}
			if !checkAntigravityWireHeaders(w, r, stream) {
				return
			}
			raw, readErr := io.ReadAll(r.Body)
			body, decodeErr := codewire.Decode(raw, r.Header.Get("Content-Encoding"), codewire.MaxBody)
			var envelope struct {
				Project     string          `json:"project"`
				Model       string          `json:"model"`
				UserAgent   string          `json:"userAgent"`
				RequestType string          `json:"requestType"`
				Request     json.RawMessage `json:"request"`
			}
			if err := cmp.Or(readErr, decodeErr, json.Unmarshal(body, &envelope)); err != nil {
				rejectWire(w, "invalid Antigravity request envelope: %v", err)
				return
			}
			if envelope.Project != antigravityProjectID || envelope.Model != antigravityModel || envelope.UserAgent != "antigravity" || envelope.RequestType != "agent" || len(envelope.Request) == 0 {
				rejectWire(w, "invalid Antigravity envelope fields: project=%q model=%q userAgent=%q requestType=%q", envelope.Project, envelope.Model, envelope.UserAgent, envelope.RequestType)
				return
			}
			payload := map[string]any{
				"response": map[string]any{
					"candidates": []any{map[string]any{
						"content": map[string]any{
							"role":  "model",
							"parts": []any{map[string]any{"text": vendorAnswer}},
						},
						"finishReason": "STOP",
					}},
					"usageMetadata": map[string]int{
						"promptTokenCount":     vendorInputTokens,
						"candidatesTokenCount": vendorOutputTokens,
						"totalTokenCount":      vendorInputTokens + vendorOutputTokens,
					},
				},
			}
			encoded, _ := json.Marshal(payload)
			if !stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(encoded)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: %s\n\n", encoded)
		}
	}
	mux.HandleFunc("POST /v1internal:generateContent", antigravityHandler(false))
	mux.HandleFunc("POST /v1internal:streamGenerateContent", antigravityHandler(true))

	return vm
}

type vendorProxy struct {
	url   string
	roots string
}

type notifyConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *notifyConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

type singleConnListener struct {
	conn *notifyConn
	used bool
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if !l.used {
		l.used = true
		return l.conn, nil
	}
	<-l.conn.done
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error   { return nil }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

var fixtureVendorHosts = []string{
	"chatgpt.com",
	"api.z.ai",
	"open.bigmodel.cn",
	"opencode.ai",
	"api.anthropic.com",
	"daily-cloudcode-pa.googleapis.com",
	"api.kimi.ai",
	"api.kimi.com",
	"api.minimax.io",
	"api.minimax.cn",
	"token-plan.ap-southeast-1.maas.aliyuncs.com",
	"token-plan.cn-beijing.maas.aliyuncs.com",
	"amr-link.open-design.ai",
}

func newVendorProxy(t *testing.T, handler http.Handler) vendorProxy {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "qualification fixture ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	certificates := map[string]tls.Certificate{}
	for i, host := range fixtureVendorHosts {
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		leaf := &x509.Certificate{
			SerialNumber: big.NewInt(int64(i + 2)), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, caCert, &leafKey.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		certificates[host] = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			certificate, ok := certificates[hello.ServerName]
			if !ok {
				return nil, fmt.Errorf("no fixture certificate for %q", hello.ServerName)
			}
			return &certificate, nil
		},
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() { _ = conn.Close() }()
				reader := bufio.NewReader(conn)
				request, err := http.ReadRequest(reader)
				if err != nil || request.Method != http.MethodConnect {
					return
				}
				if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
					return
				}
				secured := tls.Server(conn, tlsConfig)
				if err := secured.Handshake(); err != nil {
					return
				}
				_ = http.Serve(&singleConnListener{conn: &notifyConn{Conn: secured, done: make(chan struct{})}}, handler)
			}(conn)
		}
	}()
	return vendorProxy{url: "http://" + listener.Addr().String(), roots: roots}
}

func TestVendorMuxRejectsInvalidWireHeaders(t *testing.T) {
	codexToken, _ := codexFixtureToken()
	vm := newVendorMux(codexToken)

	validClaudeBody := `{"model":"fixture-model","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli; cch=1a2b3;"}],"metadata":{"user_id":"{\"device_id\":\"dev-1\",\"account_uuid\":\"acct-1\",\"session_id\":\"session-1\"}"},"messages":[{"role":"user","content":"hi"}]}`

	validClaudeRequestWithBody := func(body string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages?beta=true", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+claudeToken)
		r.Header.Set("User-Agent", "claude-cli/2.1.358 (external, cli)")
		r.Header.Set("Anthropic-Version", "2023-06-01")
		r.Header.Set("Anthropic-Beta", "claude-code-20250219,oauth-2025-04-20")
		r.Header.Set("X-Claude-Code-Session-Id", "session-1")
		r.Header.Set("X-App", "cli")
		for _, name := range requiredStainlessHeaders {
			r.Header.Set(name, "test-value")
		}
		return r
	}
	validClaudeRequest := func() *http.Request {
		return validClaudeRequestWithBody(validClaudeBody)
	}

	validKimiChatRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "https://api.kimi.ai/coding/v1/chat/completions", strings.NewReader(`{"model":"fixture-model","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+kimiKey)
		r.Header.Set("User-Agent", "kimi-code-cli/2.10.1")
		for _, name := range requiredKimiMshHeaders {
			r.Header.Set(name, "test-value")
		}
		return r
	}

	validCodexRequest := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{"model":"fixture-model","input":"hi"}`))
		r.Header.Set("Authorization", "Bearer "+codexToken)
		r.Header.Set("Chatgpt-Account-Id", codexAccountID)
		r.Header.Set("User-Agent", "codex_cli_rs/0.180.0")
		r.Header.Set("Originator", "codex_cli_rs")
		r.Header.Set("Session-Id", "session-1")
		r.Header.Set("Thread-Id", "session-1")
		return r
	}

	cases := []struct {
		name    string
		build   func() *http.Request
		wantSub string
	}{
		{
			name: "claude missing beta query",
			build: func() *http.Request {
				r := validClaudeRequest()
				r.URL.RawQuery = ""
				return r
			},
			wantSub: "beta",
		},
		{
			name: "claude invalid User-Agent",
			build: func() *http.Request {
				r := validClaudeRequest()
				r.Header.Set("User-Agent", "Go-http-client/1.1")
				return r
			},
			wantSub: "User-Agent",
		},
		{
			name: "claude invalid Anthropic-Version",
			build: func() *http.Request {
				r := validClaudeRequest()
				r.Header.Set("Anthropic-Version", "2020-01-01")
				return r
			},
			wantSub: "Anthropic-Version",
		},
		{
			name: "claude missing Anthropic-Beta oauth token",
			build: func() *http.Request {
				r := validClaudeRequest()
				r.Header.Set("Anthropic-Beta", "claude-code-20250219")
				return r
			},
			wantSub: "Anthropic-Beta",
		},
		{
			name: "claude missing X-Stainless header",
			build: func() *http.Request {
				r := validClaudeRequest()
				r.Header.Del("X-Stainless-Runtime")
				return r
			},
			wantSub: "X-Stainless-Runtime",
		},
		{
			name: "codex missing Session-Id and Thread-Id",
			build: func() *http.Request {
				r := validCodexRequest()
				r.Header.Del("Session-Id")
				r.Header.Del("Thread-Id")
				return r
			},
			wantSub: "Session-Id/Thread-Id",
		},
		{
			name: "claude missing X-App",
			build: func() *http.Request {
				r := validClaudeRequest()
				r.Header.Del("X-App")
				return r
			},
			wantSub: "X-App",
		},
		{
			name: "claude missing billing header",
			build: func() *http.Request {
				return validClaudeRequestWithBody(`{"model":"fixture-model","metadata":{"user_id":"{\"device_id\":\"dev-1\",\"account_uuid\":\"acct-1\",\"session_id\":\"session-1\"}"},"messages":[{"role":"user","content":"hi"}]}`)
			},
			wantSub: "x-anthropic-billing-header",
		},
		{
			name: "claude unsigned billing header",
			build: func() *http.Request {
				return validClaudeRequestWithBody(`{"model":"fixture-model","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli; cch=00000;"}],"metadata":{"user_id":"{\"device_id\":\"dev-1\",\"account_uuid\":\"acct-1\",\"session_id\":\"session-1\"}"},"messages":[{"role":"user","content":"hi"}]}`)
			},
			wantSub: "cch=",
		},
		{
			name: "claude invalid metadata.user_id",
			build: func() *http.Request {
				return validClaudeRequestWithBody(`{"model":"fixture-model","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli; cch=1a2b3;"}],"metadata":{"user_id":"not-json"},"messages":[{"role":"user","content":"hi"}]}`)
			},
			wantSub: "metadata.user_id",
		},
		{
			name: "claude misordered metadata.user_id",
			build: func() *http.Request {
				return validClaudeRequestWithBody(`{"model":"fixture-model","system":[{"type":"text","text":"x-anthropic-billing-header: cc_version=2.1.358.abc; cc_entrypoint=cli; cch=1a2b3;"}],"metadata":{"user_id":"{\"account_uuid\":\"acct-1\",\"device_id\":\"dev-1\",\"session_id\":\"session-1\"}"},"messages":[{"role":"user","content":"hi"}]}`)
			},
			wantSub: "metadata.user_id",
		},
		{
			name: "kimi missing User-Agent",
			build: func() *http.Request {
				r := validKimiChatRequest()
				r.Header.Set("User-Agent", "Go-http-client/1.1")
				return r
			},
			wantSub: "User-Agent",
		},
		{
			name: "kimi missing X-Msh-Platform",
			build: func() *http.Request {
				r := validKimiChatRequest()
				r.Header.Del("X-Msh-Platform")
				return r
			},
			wantSub: "X-Msh-Platform",
		},
		{
			name: "kimi missing X-Msh-Device-Id",
			build: func() *http.Request {
				r := validKimiChatRequest()
				r.Header.Del("X-Msh-Device-Id")
				return r
			},
			wantSub: "X-Msh-Device-Id",
		},
		{
			name: "codex default Go User-Agent",
			build: func() *http.Request {
				r := validCodexRequest()
				r.Header.Set("User-Agent", "Go-http-client/1.1")
				return r
			},
			wantSub: "User-Agent",
		},
	}

	for _, valid := range []struct {
		name  string
		build func() *http.Request
	}{
		{name: "valid claude", build: validClaudeRequest},
		{name: "valid kimi chat", build: validKimiChatRequest},
	} {
		t.Run(valid.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			vm.ServeHTTP(rec, valid.build())
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body=%q", rec.Code, rec.Body.String())
			}
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			vm.ServeHTTP(rec, tc.build())
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%q", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantSub) {
				t.Fatalf("body = %q, want substring %q", rec.Body.String(), tc.wantSub)
			}
		})
	}
}
