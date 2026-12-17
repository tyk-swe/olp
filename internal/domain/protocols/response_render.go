package protocols

import (
	"encoding/json"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

type (
	chatReplay struct {
		State string `json:"reasoning_state"`
	}
	chatToolFunction struct {
		Arguments string `json:"arguments"`
		Name      string `json:"name"`
	}
	chatToolCall struct {
		Function chatToolFunction `json:"function"`
		ID       string           `json:"id"`
		Type     string           `json:"type"`
	}
	renderChatMsg struct {
		Content          string         `json:"content"`
		OLP              *chatReplay    `json:"olp,omitempty"`
		ReasoningContent string         `json:"reasoning_content,omitempty"`
		Refusal          *string        `json:"refusal"`
		Role             string         `json:"role"`
		ToolCalls        []chatToolCall `json:"tool_calls,omitempty"`
	}
	renderChatChoice struct {
		FinishReason string        `json:"finish_reason"`
		Index        int           `json:"index"`
		Logprobs     *struct{}     `json:"logprobs"`
		Message      renderChatMsg `json:"message"`
	}
	renderUsageDetails struct {
		Cached     *int64 `json:"cached_tokens,omitempty"`
		CacheWrite *int64 `json:"cache_write_tokens,omitempty"`
		Audio      *int64 `json:"audio_tokens,omitempty"`
		Reasoning  *int64 `json:"reasoning_tokens,omitempty"`
	}
	renderChatUsage struct {
		CompletionTokens        int64               `json:"completion_tokens"`
		CompletionTokensDetails *renderUsageDetails `json:"completion_tokens_details,omitempty"`
		PromptTokens            int64               `json:"prompt_tokens"`
		PromptTokensDetails     *renderUsageDetails `json:"prompt_tokens_details,omitempty"`
		TotalTokens             int64               `json:"total_tokens"`
	}
	renderChatOut struct {
		Choices []renderChatChoice `json:"choices"`
		Created int                `json:"created"`
		ID      string             `json:"id"`
		Model   string             `json:"model"`
		Object  string             `json:"object"`
		Usage   *renderChatUsage   `json:"usage,omitempty"`
	}
	renderRespTextPart struct {
		Logprobs    [0]struct{} `json:"logprobs"`
		Annotations [0]struct{} `json:"annotations"`
		Text        string      `json:"text"`
		Type        string      `json:"type"`
	}
	renderRespRefusalPart struct {
		Refusal string `json:"refusal"`
		Type    string `json:"type"`
	}
	renderRespMsgItem struct {
		Content []any  `json:"content"`
		ID      string `json:"id"`
		Role    string `json:"role"`
		Status  string `json:"status"`
		Type    string `json:"type"`
	}
	renderRespFnCallItem struct {
		Arguments string `json:"arguments"`
		CallID    string `json:"call_id"`
		ID        string `json:"id"`
		Name      string `json:"name"`
		Status    string `json:"status"`
		Type      string `json:"type"`
	}
	renderRespIncomplete struct {
		Reason string `json:"reason"`
	}
	renderRespCached struct {
		CacheWriteTokens int64 `json:"cache_write_tokens"`
		CachedTokens     int64 `json:"cached_tokens"`
	}
	renderRespReasoning struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	}
	renderRespUsage struct {
		InputTokens         int64               `json:"input_tokens"`
		InputTokensDetails  renderRespCached    `json:"input_tokens_details"`
		OutputTokens        int64               `json:"output_tokens"`
		OutputTokensDetails renderRespReasoning `json:"output_tokens_details"`
		TotalTokens         int64               `json:"total_tokens"`
	}
	renderRespOut struct {
		AccessPrograms    *struct{}             `json:"access_programs"`
		Instructions      json.RawMessage       `json:"instructions"`
		Metadata          json.RawMessage       `json:"metadata"`
		ParallelToolCalls bool                  `json:"parallel_tool_calls"`
		Temperature       json.RawMessage       `json:"temperature"`
		ToolChoice        json.RawMessage       `json:"tool_choice"`
		Tools             json.RawMessage       `json:"tools"`
		TopP              json.RawMessage       `json:"top_p"`
		Text              json.RawMessage       `json:"text,omitempty"`
		MaxOutputTokens   json.RawMessage       `json:"max_output_tokens,omitempty"`
		CreatedAt         int                   `json:"created_at"`
		Error             any                   `json:"error"`
		ID                string                `json:"id"`
		IncompleteDetails *renderRespIncomplete `json:"incomplete_details"`
		Model             string                `json:"model"`
		Object            string                `json:"object"`
		Output            []any                 `json:"output"`
		Status            string                `json:"status"`
		Usage             *renderRespUsage      `json:"usage"`
	}
	renderAnthCache struct {
		FiveMinutes *int64 `json:"ephemeral_5m_input_tokens,omitempty"`
		OneHour     *int64 `json:"ephemeral_1h_input_tokens,omitempty"`
	}
	renderAnthOutputDetails struct {
		ThinkingTokens int64 `json:"thinking_tokens"`
	}
	renderAnthUsage struct {
		OutputTokensDetails      *renderAnthOutputDetails `json:"output_tokens_details,omitempty"`
		CacheCreation            *renderAnthCache         `json:"cache_creation,omitempty"`
		CacheReadInputTokens     *int64                   `json:"cache_read_input_tokens,omitempty"`
		CacheCreationInputTokens *int64                   `json:"cache_creation_input_tokens,omitempty"`
		InputTokens              int64                    `json:"input_tokens"`
		OutputTokens             int64                    `json:"output_tokens"`
	}
	renderAnthOut struct {
		Content      []any            `json:"content"`
		ID           string           `json:"id"`
		Model        string           `json:"model"`
		Role         string           `json:"role"`
		StopReason   string           `json:"stop_reason"`
		StopSequence any              `json:"stop_sequence"`
		Type         string           `json:"type"`
		Usage        *renderAnthUsage `json:"usage,omitempty"`
	}
	renderGemText struct {
		Signature string `json:"thoughtSignature,omitempty"`
		Text      string `json:"text"`
		Thought   bool   `json:"thought,omitempty"`
	}
	renderGemContent struct {
		Parts []any  `json:"parts"`
		Role  string `json:"role"`
	}
	renderGemCand struct {
		Content      renderGemContent `json:"content"`
		FinishReason string           `json:"finishReason,omitempty"`
		Index        int              `json:"index"`
	}
	renderGemUsage struct {
		CachedContentTokenCount *int64                   `json:"cachedContentTokenCount,omitempty"`
		CandidatesTokenCount    int64                    `json:"candidatesTokenCount"`
		PromptTokenCount        int64                    `json:"promptTokenCount"`
		ThoughtsTokenCount      *int64                   `json:"thoughtsTokenCount,omitempty"`
		TotalTokenCount         int64                    `json:"totalTokenCount"`
		PromptDetails           []gemini.LiveUsageDetail `json:"promptTokensDetails,omitempty"`
		CandidatesDetails       []gemini.LiveUsageDetail `json:"candidatesTokensDetails,omitempty"`
	}
	renderGemOut struct {
		Candidates    []renderGemCand `json:"candidates"`
		ModelVersion  string          `json:"modelVersion"`
		ResponseID    string          `json:"responseId"`
		UsageMetadata *renderGemUsage `json:"usageMetadata,omitempty"`
	}
)

func renderCompletion(c *wire.Completion, family wire.Format, route string, showReasoning bool, caller *wire.Request) []byte {
	id := c.UpstreamID
	if id == "" {
		id = "olp_completion"
	}
	switch family {
	case wire.Chat:
		return renderChatCompletion(c, id, route, showReasoning)
	case wire.Responses:
		return renderResponsesCompletion(c, id, route, showReasoning, caller)
	case wire.Anthropic:
		return renderAnthropicCompletion(c, id, route, showReasoning)
	default:
		return renderGeminiCompletion(c, id, route, showReasoning)
	}
}

func renderChatCompletion(c *wire.Completion, id, route string, showReasoning bool) []byte {
	return renderChatCandidates(id, route, c.Usage, []renderChatChoice{renderChatCandidate(c, 0, showReasoning)})
}

func renderChatCandidates(id, route string, usage *wire.Usage, choices []renderChatChoice) []byte {
	out := renderChatOut{
		Choices: choices,
		ID:      id,
		Model:   route,
		Object:  "chat.completion",
		Usage:   buildRenderChatUsage(usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func renderChatCandidate(c *wire.Completion, index int, showReasoning bool) renderChatChoice {
	msg := renderChatMsg{Content: c.OutputText, Role: "assistant"}
	if c.Refusal != "" {
		msg.Refusal = &c.Refusal
	}
	if c.ReasoningState != "" {
		msg.OLP = &chatReplay{State: c.ReasoningState}
	}
	if showReasoning {
		msg.ReasoningContent = c.ReasoningText
	}
	if len(c.ToolCalls) > 0 {
		calls := make([]chatToolCall, len(c.ToolCalls))
		for i, t := range c.ToolCalls {
			calls[i] = chatToolCall{
				Function: chatToolFunction{Arguments: t.Arguments, Name: t.Name},
				ID:       t.ID,
				Type:     "function",
			}
		}
		msg.ToolCalls = calls
	}
	return renderChatChoice{FinishReason: c.FinishReason, Index: index, Message: msg}
}

func outputParts(c *wire.Completion, show bool) []wire.OutputPart {
	if len(c.OutputParts) > 0 && show {
		return c.OutputParts
	}
	parts := make([]wire.OutputPart, 0, len(c.ToolCalls)+2)
	if len(c.OutputParts) > 0 {
		for _, p := range c.OutputParts {
			if p.Kind != wire.Reasoning {
				parts = append(parts, p)
			}
		}
		return parts
	}
	if show && c.ReasoningText != "" {
		parts = append(parts, wire.OutputPart{Kind: wire.Reasoning, Text: c.ReasoningText})
	}
	if c.OutputText != "" {
		parts = append(parts, wire.OutputPart{Kind: wire.Answer, Text: c.OutputText})
	}
	for i := range c.ToolCalls {
		parts = append(parts, wire.OutputPart{Kind: wire.Function, Call: i})
	}
	return parts
}

func indexedID(prefix, id string, index int) string {
	if index == 0 {
		return prefix + id
	}
	return prefix + id + "_" + strconv.Itoa(index)
}

func reasoningItem(id, text, state string) Object {
	summary := []Object{}
	if text != "" {
		summary = append(summary, Object{"type": raw("summary_text"), "text": raw(text)})
	}
	item := Object{"type": raw("reasoning"), "id": raw(id), "summary": raw(summary)}
	if state != "" {
		item["encrypted_content"] = raw(state)
	}
	return item
}

func thinkingBlock(text, state string) Object {
	return Object{"type": raw("thinking"), "thinking": raw(text), "signature": raw(state)}
}

func renderResponsesCompletion(c *wire.Completion, id, route string, show bool, caller *wire.Request) []byte {
	output := make([]any, 0, len(c.ToolCalls)+2)
	state := c.ReasoningState
	for _, p := range outputParts(c, show) {
		switch p.Kind {
		case wire.Reasoning:
			output = append(output, reasoningItem(indexedID("rs_", id, len(output)), p.Text, state))
			state = ""
		case wire.Answer:
			output = append(output, renderRespMsgItem{Content: []any{renderRespTextPart{Text: p.Text, Type: "output_text"}}, ID: indexedID("msg_", id, len(output)), Role: "assistant", Status: "completed", Type: "message"})
		case wire.Function:
			t := c.ToolCalls[p.Call]
			output = append(output, renderRespFnCallItem{Arguments: t.Arguments, CallID: t.ID, ID: "fc_" + t.ID, Name: t.Name, Status: "completed", Type: "function_call"})
		}
	}
	if c.Refusal != "" {
		output = append(output, renderRespMsgItem{Content: []any{renderRespRefusalPart{Refusal: c.Refusal, Type: "refusal"}}, ID: indexedID("msg_", id, len(output)), Role: "assistant", Status: "completed", Type: "message"})
	}
	if state != "" {
		output = append(output, reasoningItem(indexedID("rs_", id, len(output)), "", state))
	}
	status, incomplete := toResponsesStatus(c.FinishReason)
	out := responsesEnvelope(caller, id, route, status, output, incomplete, c.Usage)
	b, _ := json.Marshal(out)
	return b
}

func responsesEnvelope(caller *wire.Request, id, route, status string, output []any, incomplete *renderRespIncomplete, usage *wire.Usage) renderRespOut {
	field := func(name, fallback string) json.RawMessage {
		if caller != nil && caller.Family == wire.Responses {
			if value := caller.Field(name); present(value) {
				return value
			}
		}
		if fallback == "" {
			return nil
		}
		return json.RawMessage(fallback)
	}
	return renderRespOut{
		ID: id, Model: route, Object: "response", Status: status, Output: output,
		ParallelToolCalls: string(field("parallel_tool_calls", "true")) != "false",
		ToolChoice:        field("tool_choice", `"auto"`), Tools: field("tools", "[]"),
		Instructions: field("instructions", ""), Metadata: field("metadata", ""),
		Temperature: field("temperature", ""), TopP: field("top_p", ""),
		Text: field("text", ""), MaxOutputTokens: field("max_output_tokens", ""),
		IncompleteDetails: incomplete, Usage: buildRenderRespUsage(usage),
	}
}

func toResponsesStatus(finishReason string) (string, *renderRespIncomplete) {
	if finishReason != "length" && finishReason != "content_filter" {
		return "completed", nil
	}
	reason := "max_output_tokens"
	if finishReason == "content_filter" {
		reason = "content_filter"
	}
	return "incomplete", &renderRespIncomplete{Reason: reason}
}

func renderAnthropicCompletion(c *wire.Completion, id, route string, show bool) []byte {
	content := make([]any, 0, len(c.ToolCalls)+2)
	state := c.ReasoningState
	for _, p := range outputParts(c, show) {
		switch p.Kind {
		case wire.Reasoning:
			content = append(content, thinkingBlock(p.Text, state))
			state = ""
		case wire.Answer:
			content = append(content, anthTextPart{Text: p.Text, Type: "text"})
		case wire.Function:
			t := c.ToolCalls[p.Call]
			content = append(content, anthToolUse{ID: t.ID, Input: json.RawMessage(t.Arguments), Name: t.Name, Type: "tool_use"})
		}
	}
	if c.Refusal != "" {
		content = append(content, anthTextPart{Text: c.Refusal, Type: "text"})
	}
	if state != "" {
		content = append(content, thinkingBlock("", state))
	}
	out := renderAnthOut{
		Content:    content,
		ID:         id,
		Model:      route,
		Role:       "assistant",
		StopReason: toAnthropicFinish(c.FinishReason, c.Refusal),
		Type:       "message",
		Usage:      buildRenderAnthUsage(c.Usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func toAnthropicFinish(finishReason, refusal string) string {
	switch finishReason {
	case "tool_calls":
		return "tool_use"
	case "length":
		return "max_tokens"
	case "content_filter":
		return "refusal"
	default:
		if refusal != "" {
			return "refusal"
		}
		return "end_turn"
	}
}

func renderGeminiCompletion(c *wire.Completion, id, route string, showReasoning bool) []byte {
	return renderGeminiCandidateCompletion(c, id, route, 0, showReasoning)
}

func renderGeminiCandidateCompletion(c *wire.Completion, id, route string, candidateIndex int, showReasoning bool) []byte {
	return renderGeminiCandidates(id, route, c.Usage, []renderGemCand{renderGeminiCandidate(c, candidateIndex, showReasoning)})
}

func renderGeminiCandidates(id, route string, usage *wire.Usage, candidates []renderGemCand) []byte {
	out := renderGemOut{
		Candidates:    candidates,
		ModelVersion:  route,
		ResponseID:    id,
		UsageMetadata: buildRenderGemUsage(usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func renderGeminiCandidate(c *wire.Completion, index int, showReasoning bool) renderGemCand {
	parts := make([]any, 0, len(c.ToolCalls)+2)
	for _, p := range outputParts(c, showReasoning) {
		switch p.Kind {
		case wire.Answer, wire.Reasoning:
			parts = append(parts, renderGemText{Text: p.Text, Thought: p.Kind == wire.Reasoning})
		case wire.Function:
			t := c.ToolCalls[p.Call]
			parts = append(parts, gemFnCallPart{FunctionCall: gemFnCallVal{Args: json.RawMessage(t.Arguments), ID: t.ID, Name: t.Name}})
		}
	}
	if c.Refusal != "" {
		parts = append(parts, renderGemText{Text: c.Refusal})
	}
	if c.ReasoningState != "" {
		parts = append(parts, renderGemText{Thought: true, Signature: c.ReasoningState})
	}
	return renderGemCand{
		Content:      renderGemContent{Parts: parts, Role: "model"},
		FinishReason: toGeminiFinish(c.FinishReason, c.Refusal),
		Index:        index,
	}
}

func toGeminiFinish(finishReason, refusal string) string {
	switch {
	case finishReason == "length":
		return "MAX_TOKENS"
	case finishReason == "content_filter" || finishReason == "stop" && refusal != "":
		return "SAFETY"
	default:
		return "STOP"
	}
}

func buildRenderAnthUsage(u *wire.Usage) *renderAnthUsage {
	if u == nil {
		return &renderAnthUsage{}
	}
	input := u.InputTokens
	if u.CachedInputTokens != nil {
		input -= *u.CachedInputTokens
	}
	if u.CacheWriteInputTokens != nil {
		input -= *u.CacheWriteInputTokens
	}
	input = max(0, input)
	out := &renderAnthUsage{
		CacheCreationInputTokens: u.CacheWriteInputTokens,
		CacheReadInputTokens:     u.CachedInputTokens,
		InputTokens:              input,
		OutputTokens:             u.OutputTokens,
	}
	if u.ReasoningTokens != nil {
		out.OutputTokensDetails = &renderAnthOutputDetails{ThinkingTokens: *u.ReasoningTokens}
	}
	if u.CacheWrite5MInputTokens != nil || u.CacheWrite1HInputTokens != nil {
		out.CacheCreation = &renderAnthCache{FiveMinutes: u.CacheWrite5MInputTokens, OneHour: u.CacheWrite1HInputTokens}
	}
	return out
}

func buildRenderChatUsage(u *wire.Usage) *renderChatUsage {
	if u == nil {
		return nil
	}
	out := &renderChatUsage{
		CompletionTokens: u.OutputTokens,
		PromptTokens:     u.InputTokens,
		TotalTokens:      u.TotalTokens,
	}
	if u.CachedInputTokens != nil || u.CacheWriteInputTokens != nil || u.AudioInputTokens != nil {
		out.PromptTokensDetails = &renderUsageDetails{Cached: u.CachedInputTokens, CacheWrite: u.CacheWriteInputTokens, Audio: u.AudioInputTokens}
	}
	if u.ReasoningTokens != nil || u.AudioOutputTokens != nil {
		out.CompletionTokensDetails = &renderUsageDetails{Audio: u.AudioOutputTokens, Reasoning: u.ReasoningTokens}
	}
	return out
}

func buildRenderRespUsage(u *wire.Usage) *renderRespUsage {
	if u == nil {
		return nil
	}
	return &renderRespUsage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
		TotalTokens:  u.TotalTokens,
		InputTokensDetails: renderRespCached{
			CachedTokens:     ptr.Value(u.CachedInputTokens),
			CacheWriteTokens: ptr.Value(u.CacheWriteInputTokens),
		},
		OutputTokensDetails: renderRespReasoning{ReasoningTokens: ptr.Value(u.ReasoningTokens)},
	}
}

func buildRenderGemUsage(u *wire.Usage) *renderGemUsage {
	if u == nil {
		return nil
	}
	cand := u.OutputTokens
	if u.ReasoningTokens != nil {
		cand = max(0, u.OutputTokens-*u.ReasoningTokens)
	}
	out := &renderGemUsage{
		CachedContentTokenCount: u.CachedInputTokens,
		CandidatesTokenCount:    cand,
		PromptTokenCount:        u.InputTokens,
		ThoughtsTokenCount:      u.ReasoningTokens,
		TotalTokenCount:         u.TotalTokens,
	}
	if u.AudioInputTokens != nil {
		out.PromptDetails = []gemini.LiveUsageDetail{{Modality: "AUDIO", TokenCount: *u.AudioInputTokens}}
	}
	if u.AudioOutputTokens != nil {
		out.CandidatesDetails = []gemini.LiveUsageDetail{{Modality: "AUDIO", TokenCount: *u.AudioOutputTokens}}
	}
	return out
}
