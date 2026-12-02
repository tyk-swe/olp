package protocols

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type (
	renderChatFn struct {
		Arguments string `json:"arguments"`
		Name      string `json:"name"`
	}
	renderChatToolCall struct {
		Function renderChatFn `json:"function"`
		ID       string       `json:"id"`
		Type     string       `json:"type"`
	}
	renderChatMsg struct {
		Content          string               `json:"content"`
		ReasoningContent string               `json:"reasoning_content,omitempty"`
		Refusal          string               `json:"refusal,omitempty"`
		Role             string               `json:"role"`
		ToolCalls        []renderChatToolCall `json:"tool_calls,omitempty"`
	}
	renderChatChoice struct {
		FinishReason string        `json:"finish_reason"`
		Index        int           `json:"index"`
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
		Choices [1]renderChatChoice `json:"choices"`
		Created int                 `json:"created"`
		ID      string              `json:"id"`
		Model   string              `json:"model"`
		Object  string              `json:"object"`
		Usage   *renderChatUsage    `json:"usage,omitempty"`
	}
	renderRespTextPart struct {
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
		CachedTokens int64 `json:"cached_tokens"`
	}
	renderRespReasoning struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	}
	renderRespUsage struct {
		InputTokens         int64                `json:"input_tokens"`
		InputTokensDetails  *renderRespCached    `json:"input_tokens_details,omitempty"`
		OutputTokens        int64                `json:"output_tokens"`
		OutputTokensDetails *renderRespReasoning `json:"output_tokens_details,omitempty"`
		TotalTokens         int64                `json:"total_tokens"`
	}
	renderRespOut struct {
		CreatedAt         int                   `json:"created_at"`
		Error             any                   `json:"error"`
		ID                string                `json:"id"`
		IncompleteDetails *renderRespIncomplete `json:"incomplete_details"`
		Model             string                `json:"model"`
		Object            string                `json:"object"`
		Output            []any                 `json:"output"`
		Status            string                `json:"status"`
		Usage             *renderRespUsage      `json:"usage,omitempty"`
	}
	renderAnthText struct {
		Text string `json:"text"`
		Type string `json:"type"`
	}
	renderAnthTool struct {
		ID    string          `json:"id"`
		Input json.RawMessage `json:"input"`
		Name  string          `json:"name"`
		Type  string          `json:"type"`
	}
	renderAnthUsage struct {
		CacheReadInputTokens     *int64 `json:"cache_read_input_tokens,omitempty"`
		CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens,omitempty"`
		InputTokens              int64  `json:"input_tokens"`
		OutputTokens             int64  `json:"output_tokens"`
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
		Text    string `json:"text"`
		Thought bool   `json:"thought,omitempty"`
	}
	renderGemFnCall struct {
		Args json.RawMessage `json:"args"`
		ID   string          `json:"id"`
		Name string          `json:"name"`
	}
	renderGemFnPart struct {
		FunctionCall renderGemFnCall `json:"functionCall"`
	}
	renderGemContent struct {
		Parts []any  `json:"parts"`
		Role  string `json:"role"`
	}
	renderGemCand struct {
		Content      renderGemContent `json:"content"`
		FinishReason string           `json:"finishReason"`
		Index        int              `json:"index"`
	}
	renderGemUsage struct {
		CachedContentTokenCount *int64 `json:"cachedContentTokenCount,omitempty"`
		CandidatesTokenCount    int64  `json:"candidatesTokenCount"`
		PromptTokenCount        int64  `json:"promptTokenCount"`
		ThoughtsTokenCount      *int64 `json:"thoughtsTokenCount,omitempty"`
		TotalTokenCount         int64  `json:"totalTokenCount"`
	}
	renderGemOut struct {
		Candidates    [1]renderGemCand `json:"candidates"`
		ModelVersion  string           `json:"modelVersion"`
		ResponseID    string           `json:"responseId"`
		UsageMetadata *renderGemUsage  `json:"usageMetadata,omitempty"`
	}
)

func renderCompletion(c *wire.Completion, family wire.Format, route string, showReasoning bool) []byte {
	if !showReasoning {
		copy := *c
		copy.ReasoningText = ""
		c = &copy
	}
	id := c.UpstreamID
	if id == "" {
		id = "olp_completion"
	}
	switch family {
	case wire.Chat:
		return renderChatCompletion(c, id, route)
	case wire.Responses:
		return renderResponsesCompletion(c, id, route)
	case wire.Anthropic:
		return renderAnthropicCompletion(c, id, route)
	default:
		return renderGeminiCompletion(c, id, route)
	}
}

func renderChatCompletion(c *wire.Completion, id, route string) []byte {
	msg := renderChatMsg{Content: c.OutputText, ReasoningContent: c.ReasoningText, Refusal: c.Refusal, Role: "assistant"}
	if len(c.ToolCalls) > 0 {
		calls := make([]renderChatToolCall, len(c.ToolCalls))
		for i, t := range c.ToolCalls {
			calls[i] = renderChatToolCall{
				Function: renderChatFn{Arguments: t.Arguments, Name: t.Name},
				ID:       t.ID,
				Type:     "function",
			}
		}
		msg.ToolCalls = calls
	}
	out := renderChatOut{
		Choices: [1]renderChatChoice{{FinishReason: c.FinishReason, Index: 0, Message: msg}},
		ID:      id,
		Model:   route,
		Object:  "chat.completion",
		Usage:   buildRenderChatUsage(c.Usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func renderResponsesCompletion(c *wire.Completion, id, route string) []byte {
	output := make([]any, 0, len(c.ToolCalls)+1)
	if c.OutputText != "" || c.Refusal != "" {
		content := make([]any, 0, 2)
		if c.OutputText != "" {
			content = append(content, renderRespTextPart{Text: c.OutputText, Type: "output_text"})
		}
		if c.Refusal != "" {
			content = append(content, renderRespRefusalPart{Refusal: c.Refusal, Type: "refusal"})
		}
		output = append(output, renderRespMsgItem{
			Content: content,
			ID:      "msg_" + id,
			Role:    "assistant",
			Status:  "completed",
			Type:    "message",
		})
	}
	for _, t := range c.ToolCalls {
		output = append(output, renderRespFnCallItem{
			Arguments: t.Arguments,
			CallID:    t.ID,
			ID:        "fc_" + t.ID,
			Name:      t.Name,
			Status:    "completed",
			Type:      "function_call",
		})
	}
	status := "completed"
	var incomplete *renderRespIncomplete
	if c.FinishReason == "length" || c.FinishReason == "content_filter" {
		status = "incomplete"
		reason := "max_output_tokens"
		if c.FinishReason == "content_filter" {
			reason = "content_filter"
		}
		incomplete = &renderRespIncomplete{Reason: reason}
	}
	out := renderRespOut{
		ID:                id,
		IncompleteDetails: incomplete,
		Model:             route,
		Object:            "response",
		Output:            output,
		Status:            status,
		Usage:             buildRenderRespUsage(c.Usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func renderAnthropicCompletion(c *wire.Completion, id, route string) []byte {
	content := make([]any, 0, len(c.ToolCalls)+1)
	if text := c.OutputText + c.Refusal; text != "" {
		content = append(content, renderAnthText{Text: text, Type: "text"})
	}
	for _, t := range c.ToolCalls {
		content = append(content, renderAnthTool{ID: t.ID, Input: json.RawMessage(t.Arguments), Name: t.Name, Type: "tool_use"})
	}
	reason := "end_turn"
	switch c.FinishReason {
	case "tool_calls":
		reason = "tool_use"
	case "length":
		reason = "max_tokens"
	case "content_filter":
		reason = "refusal"
	default:
		if c.Refusal != "" {
			reason = "refusal"
		}
	}
	out := renderAnthOut{
		Content:    content,
		ID:         id,
		Model:      route,
		Role:       "assistant",
		StopReason: reason,
		Type:       "message",
		Usage:      buildRenderAnthUsage(c.Usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func renderGeminiCompletion(c *wire.Completion, id, route string) []byte {
	parts := make([]any, 0, len(c.ToolCalls)+2)
	if c.ReasoningText != "" {
		parts = append(parts, renderGemText{Text: c.ReasoningText, Thought: true})
	}
	if text := c.OutputText + c.Refusal; text != "" {
		parts = append(parts, renderGemText{Text: text})
	}
	for _, t := range c.ToolCalls {
		parts = append(parts, renderGemFnPart{FunctionCall: renderGemFnCall{Args: json.RawMessage(t.Arguments), ID: t.ID, Name: t.Name}})
	}
	reason := "STOP"
	switch c.FinishReason {
	case "length":
		reason = "MAX_TOKENS"
	case "content_filter":
		reason = "SAFETY"
	}
	out := renderGemOut{
		Candidates:    [1]renderGemCand{{Content: renderGemContent{Parts: parts, Role: "model"}, FinishReason: reason}},
		ModelVersion:  route,
		ResponseID:    id,
		UsageMetadata: buildRenderGemUsage(c.Usage),
	}
	b, _ := json.Marshal(out)
	return b
}

func buildRenderAnthUsage(u *wire.Usage) *renderAnthUsage {
	if u == nil {
		return nil
	}
	input := u.InputTokens
	if u.CachedInputTokens != nil {
		input -= *u.CachedInputTokens
	}
	if u.CacheWriteInputTokens != nil {
		input -= *u.CacheWriteInputTokens
	}
	return &renderAnthUsage{
		CacheCreationInputTokens: u.CacheWriteInputTokens,
		CacheReadInputTokens:     u.CachedInputTokens,
		InputTokens:              input,
		OutputTokens:             u.OutputTokens,
	}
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
	out := &renderRespUsage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
		TotalTokens:  u.TotalTokens,
	}
	if u.CachedInputTokens != nil {
		out.InputTokensDetails = &renderRespCached{CachedTokens: *u.CachedInputTokens}
	}
	if u.ReasoningTokens != nil {
		out.OutputTokensDetails = &renderRespReasoning{ReasoningTokens: *u.ReasoningTokens}
	}
	return out
}

func buildRenderGemUsage(u *wire.Usage) *renderGemUsage {
	if u == nil {
		return nil
	}
	cand := u.OutputTokens
	if u.ReasoningTokens != nil {
		cand = max(0, u.OutputTokens-*u.ReasoningTokens)
	}
	return &renderGemUsage{
		CachedContentTokenCount: u.CachedInputTokens,
		CandidatesTokenCount:    cand,
		PromptTokenCount:        u.InputTokens,
		ThoughtsTokenCount:      u.ReasoningTokens,
		TotalTokenCount:         u.TotalTokens,
	}
}

func chatUsage(u *wire.Usage) Object {
	f := Object{"prompt_tokens": raw(u.InputTokens), "completion_tokens": raw(u.OutputTokens), "total_tokens": raw(u.TotalTokens)}
	if u.CachedInputTokens != nil || u.CacheWriteInputTokens != nil || u.AudioInputTokens != nil {
		f["prompt_tokens_details"] = raw(renderUsageDetails{Cached: u.CachedInputTokens, CacheWrite: u.CacheWriteInputTokens, Audio: u.AudioInputTokens})
	}
	if u.ReasoningTokens != nil || u.AudioOutputTokens != nil {
		f["completion_tokens_details"] = raw(renderUsageDetails{Audio: u.AudioOutputTokens, Reasoning: u.ReasoningTokens})
	}
	return f
}
