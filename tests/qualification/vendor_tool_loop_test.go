//go:build qualification

package qualification_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
)

const (
	toolLoopPrompt   = "Call one tool, then say hello."
	fixtureCallID    = "call_fixture"
	fixtureToolUseID = "toolu_fixture"
	fixtureReasoning = "fixture-reasoning-1"
	fixtureSignature = "fixture-signature-1"
	reasoningLost    = "the reasoning state did not come back"
	toolLoopAnswer   = "hello after the tool call"
)

type vendorTool struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type vendorItem struct {
	Type             string `json:"type"`
	CallID           string `json:"call_id"`
	EncryptedContent string `json:"encrypted_content"`
}

type vendorMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type vendorBlock struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Signature string `json:"signature"`
}

func (r vendorRequest) toolLoop() bool {
	return r.Stream && bytes.Contains(r.raw, []byte(toolLoopPrompt))
}

func (r vendorRequest) firstTool() string {
	index := slices.IndexFunc(r.Tools, func(tool vendorTool) bool {
		return tool.Name != "" && (tool.Type == "" || tool.Type == "function")
	})
	if index < 0 {
		return ""
	}
	return r.Tools[index].Name
}

func responsesToolLoop(r vendorRequest) (string, bool) {
	var items []vendorItem
	if !r.toolLoop() || json.Unmarshal(r.Input, &items) != nil || r.firstTool() == "" {
		return vendorAnswer, false
	}
	if !slices.ContainsFunc(items, func(item vendorItem) bool { return item.Type == "function_call_output" }) {
		return "", true
	}
	reasoning := slices.IndexFunc(items, func(item vendorItem) bool {
		return item.Type == "reasoning" && item.EncryptedContent == fixtureReasoning
	})
	call := slices.IndexFunc(items, func(item vendorItem) bool { return item.Type == "function_call" && item.CallID == fixtureCallID })
	if reasoning < 0 || reasoning > call {
		return reasoningLost, false
	}
	return toolLoopAnswer, false
}

func messagesToolLoop(r vendorRequest) (string, bool) {
	if !r.toolLoop() || r.firstTool() == "" {
		return vendorAnswer, false
	}
	blocks := slices.Collect(func(yield func([]vendorBlock) bool) {
		for _, message := range r.Messages {
			var content []vendorBlock
			if json.Unmarshal(message.Content, &content) == nil && !yield(content) {
				return
			}
		}
	})
	if !slices.ContainsFunc(blocks, func(content []vendorBlock) bool {
		return slices.ContainsFunc(content, func(block vendorBlock) bool { return block.Type == "tool_result" })
	}) {
		return "", true
	}
	carried := slices.ContainsFunc(blocks, func(content []vendorBlock) bool {
		calls := slices.ContainsFunc(content, func(block vendorBlock) bool { return block.Type == "tool_use" && block.ID == fixtureToolUseID })
		return calls && content[0].Type == "thinking" && content[0].Signature == fixtureSignature
	})
	if !carried {
		return reasoningLost, false
	}
	return toolLoopAnswer, false
}

func writeSSE(w http.ResponseWriter, events ...map[string]any) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		data, _ := json.Marshal(event)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event["type"], data)
	}
}

func responsesToolCallEvents(tool string, encrypted bool) []map[string]any {
	reasoning := map[string]any{"id": "rs_fixture", "type": "reasoning", "summary": []any{}}
	if encrypted {
		reasoning["encrypted_content"] = fixtureReasoning
	}
	call := func(status, arguments string) map[string]any {
		return map[string]any{"id": "fc_fixture", "type": "function_call", "status": status, "call_id": fixtureCallID, "name": tool, "arguments": arguments}
	}
	response := func(status string, output []any, usage any) map[string]any {
		return map[string]any{"id": "resp_fixture", "object": "response", "created_at": 1, "model": vendorModel, "status": status, "error": nil, "incomplete_details": nil, "output": output, "usage": usage}
	}
	usage := map[string]int{"input_tokens": vendorInputTokens, "output_tokens": vendorOutputTokens, "total_tokens": vendorInputTokens + vendorOutputTokens}
	return []map[string]any{
		{"type": "response.created", "sequence_number": 0, "response": response("in_progress", []any{}, nil)},
		{"type": "response.output_item.added", "sequence_number": 1, "output_index": 0, "item": map[string]any{"id": "rs_fixture", "type": "reasoning", "summary": []any{}}},
		{"type": "response.output_item.done", "sequence_number": 2, "output_index": 0, "item": reasoning},
		{"type": "response.output_item.added", "sequence_number": 3, "output_index": 1, "item": call("in_progress", "")},
		{"type": "response.function_call_arguments.delta", "sequence_number": 4, "item_id": "fc_fixture", "output_index": 1, "delta": "{}"},
		{"type": "response.function_call_arguments.done", "sequence_number": 5, "item_id": "fc_fixture", "output_index": 1, "arguments": "{}"},
		{"type": "response.output_item.done", "sequence_number": 6, "output_index": 1, "item": call("completed", "{}")},
		{"type": "response.completed", "sequence_number": 7, "response": response("completed", []any{reasoning, call("completed", "{}")}, usage)},
	}
}

func writeResponsesToolCall(w http.ResponseWriter, tool string, encrypted bool) {
	writeSSE(w, responsesToolCallEvents(tool, encrypted)...)
}

func writeMessagesToolCall(w http.ResponseWriter, tool string) {
	writeSSE(w,
		map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_fixture", "type": "message", "role": "assistant", "model": vendorModel, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": vendorInputTokens, "output_tokens": 0}}},
		map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "thinking", "thinking": "", "signature": ""}},
		map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "thinking_delta", "thinking": "Calling the tool first."}},
		map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "signature_delta", "signature": fixtureSignature}},
		map[string]any{"type": "content_block_stop", "index": 0},
		map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": fixtureToolUseID, "name": tool, "input": map[string]any{}}},
		map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"}},
		map[string]any{"type": "content_block_stop", "index": 1},
		map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use", "stop_sequence": nil}, "usage": map[string]int{"output_tokens": vendorOutputTokens}},
		map[string]any{"type": "message_stop"},
	)
}
