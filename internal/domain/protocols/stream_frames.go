package protocols

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func (t *streamTranslator) frameDoc(doc oif.Document, kind string) error {
	if !doc.Valid() {
		return nil
	}
	root := doc.Root()
	if root.Kind() != oif.Object {
		return protocolError("invalid translated event")
	}
	switch t.source {
	case wire.Chat:
		return t.chatFrameVal(root)
	case wire.Responses:
		return t.responsesFrameVal(root)
	case wire.Anthropic:
		return t.anthropicFrameVal(root)
	case wire.Gemini:
		return t.geminiFrameVal(root)
	case "bedrock":
		return t.bedrockFrameVal(kind, root)
	}
	return nil
}

func (t *streamTranslator) chatFrameVal(root oif.Value) error {
	if e := t.start(valueStr(field(root, "id"))); e != nil {
		return e
	}
	choices := field(root, "choices")
	for i := range choices.Len() {
		choice := choices.Elem(i)
		idx, _ := valuePosition(field(choice, "index"))
		if idx != 0 {
			return protocolError("translation requires one candidate")
		}
		if e := t.chatChoiceVal(choice); e != nil {
			return e
		}
		if t.buffersChatTools() && valueStr(field(choice, "finish_reason")) != "" {
			for _, index := range slices.Sorted(maps.Keys(t.calls)) {
				if err := t.finishTool(index, t.calls[index]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (t *streamTranslator) chatChoiceVal(choice oif.Value) error {
	delta := field(choice, "delta")
	if delta.Kind() != oif.Object {
		return nil
	}
	if reasoning := valueStr(field(delta, "reasoning_content")); reasoning != "" {
		if e := t.reasoningDelta(reasoning); e != nil {
			return e
		}
	}
	if refusal := valueStr(field(delta, "refusal")); refusal != "" {
		if e := t.refusalDelta(refusal); e != nil {
			return e
		}
	}
	if content := valueStr(field(delta, "content")); content != "" {
		if e := t.textDelta(content); e != nil {
			return e
		}
	}
	calls := field(delta, "tool_calls")
	for j := range calls.Len() {
		call := calls.Elem(j)
		index, _ := valuePosition(field(call, "index"))
		fun := field(call, "function")
		if e := t.toolDelta(index, valueStr(field(call, "id")), valueStr(field(fun, "name")), valueStr(field(fun, "arguments"))); e != nil {
			return e
		}
	}
	return nil
}

func (t *streamTranslator) responsesFrameVal(root oif.Value) error {
	if response := field(root, "response"); presentValue(response) {
		if response.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		if e := t.start(valueStr(field(response, "id"))); e != nil {
			return e
		}
	}
	switch valueStr(field(root, "type")) {
	case "response.function_call_arguments.done":
		index, _ := valuePosition(field(root, "output_index"))
		call, present := t.calls[index]
		if !present {
			return protocolError("Responses argument snapshot has no tool call")
		}
		return t.responseToolSnapshotValues(index, call.id, call.name, valueStr(field(root, "arguments")))
	case "response.output_item.done":
		item := field(root, "item")
		if t.target == wire.Anthropic || t.target == wire.Chat {
			if err := validateResponsesItemValue(item); err != nil {
				return err
			}
		}
		index, _ := valuePosition(field(root, "output_index"))
		return t.responseItemSnapshotVal(index, item)
	case "response.completed", "response.incomplete":
		response := field(root, "response")
		if t.target == wire.Anthropic || t.target == wire.Chat {
			if err := validateResponsesOutputValue(response); err != nil {
				return err
			}
		}
		output := field(response, "output")
		for index := range output.Len() {
			if err := t.responseItemSnapshotVal(index, output.Elem(index)); err != nil {
				return err
			}
		}
		return nil
	case "response.reasoning_summary_text.delta":
		outputIndex, summaryIndex := responseSummaryIndexes(root)
		return t.responseReasoningDelta(outputIndex, summaryIndex, valueStr(field(root, "delta")))
	case "response.reasoning_summary_text.done":
		outputIndex, summaryIndex := responseSummaryIndexes(root)
		return t.responseReasoningSnapshot(outputIndex, summaryIndex, valueStr(field(root, "text")))
	case "response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		outputIndex, summaryIndex := responseSummaryIndexes(root)
		part := field(root, "part")
		if valueStr(field(part, "type")) != "summary_text" {
			return nil
		}
		return t.responseReasoningSnapshot(outputIndex, summaryIndex, valueStr(field(part, "text")))
	case "response.refusal.delta":
		index, _ := valuePosition(field(root, "output_index"))
		return t.responseRefusalDelta(index, valueStr(field(root, "delta")))
	case "response.output_text.delta":
		index, _ := valuePosition(field(root, "output_index"))
		return t.responseTextDelta(index, valueStr(field(root, "delta")))
	case "response.output_item.added":
		item := field(root, "item")
		if item.Kind() == oif.Object && (t.target == wire.Anthropic || t.target == wire.Chat) {
			if err := validateResponsesItemValue(item); err != nil {
				return err
			}
		}
		if valueStr(field(item, "type")) == "reasoning" {
			index, _ := valuePosition(field(root, "output_index"))
			return t.responseReasoningItemSnapshot(index, item)
		}
		if valueStr(field(item, "type")) == "function_call" {
			index, _ := valuePosition(field(root, "output_index"))
			return t.toolDelta(index, valueStr(field(item, "call_id")), valueStr(field(item, "name")), valueStr(field(item, "arguments")))
		}
	case "response.function_call_arguments.delta":
		index, _ := valuePosition(field(root, "output_index"))
		return t.toolDelta(index, "", "", valueStr(field(root, "delta")))
	}
	return nil
}

func (t *streamTranslator) responseItemSnapshotVal(index int, item oif.Value) error {
	switch valueStr(field(item, "type")) {
	case "function_call":
		return t.responseToolSnapshotValues(index, valueStr(field(item, "call_id")), valueStr(field(item, "name")), valueStr(field(item, "arguments")))
	case "reasoning":
		return t.responseReasoningItemSnapshot(index, item)
	case "message":
		var text, refusal strings.Builder
		content := field(item, "content")
		for i := range content.Len() {
			part := content.Elem(i)
			switch valueStr(field(part, "type")) {
			case "output_text":
				text.WriteString(valueStr(field(part, "text")))
			case "refusal":
				refusal.WriteString(valueStr(field(part, "refusal")))
			}
		}
		return t.responseMessageSnapshotValues(index, text.String(), refusal.String())
	}
	return nil
}

func validateResponsesOutputValue(response oif.Value) error {
	output := field(response, "output")
	for i := range output.Len() {
		item := output.Elem(i)
		if item.Kind() != oif.Object {
			return protocolError("invalid translated output item")
		}
		if err := validateResponsesItemValue(item); err != nil {
			return err
		}
	}
	return nil
}

func validateResponsesItemValue(item oif.Value) error {
	switch valueStr(field(item, "type")) {
	case "reasoning":
		for i := range item.Len() {
			m := item.MemberAt(i)
			switch m.Name {
			case "type", "id", "status":
			case "encrypted_content":
				if m.Value.Kind() != oif.Null {
					return protocolError("unrepresentable translated reasoning state")
				}
			case "summary":
				if m.Value.Kind() != oif.Array {
					return protocolError("unrepresentable translated reasoning summary")
				}
				for i := range m.Value.Len() {
					if !validResponsesSummaryPart(m.Value.Elem(i)) {
						return protocolError("unrepresentable translated reasoning summary")
					}
				}
			default:
				return protocolError("unrepresentable translated reasoning state")
			}
		}
		return nil
	case "function_call":
		return nil
	case "message":
		content := field(item, "content")
		for i := range content.Len() {
			part := content.Elem(i)
			if part.Kind() != oif.Object {
				return protocolError("unrepresentable translated response content")
			}
			kind := valueStr(field(part, "type"))
			if kind != "output_text" && kind != "refusal" {
				return protocolError("unrepresentable translated response content")
			}
		}
		return nil
	default:
		return protocolError("unrepresentable translated output item")
	}
}

func (t *streamTranslator) anthropicFrameVal(root oif.Value) error {
	index, _ := valuePosition(field(root, "index"))
	switch valueStr(field(root, "type")) {
	case "message_start":
		m := field(root, "message")
		return t.start(valueStr(field(m, "id")))
	case "content_block_start":
		b := field(root, "content_block")
		switch valueStr(field(b, "type")) {
		case "text":
			return t.textDelta(valueStr(field(b, "text")))
		case "thinking":
			return t.reasoningDelta(valueStr(field(b, "thinking")))
		case "tool_use":
			input := ""
			if inVal := field(b, "input"); inVal.Kind() == oif.Object && inVal.Len() > 0 {
				input = inVal.Raw()
			}
			return t.toolDelta(index, valueStr(field(b, "id")), valueStr(field(b, "name")), input)
		}
	case "content_block_delta":
		d := field(root, "delta")
		switch valueStr(field(d, "type")) {
		case "text_delta":
			return t.textDelta(valueStr(field(d, "text")))
		case "thinking_delta":
			return t.reasoningDelta(valueStr(field(d, "thinking")))
		case "input_json_delta":
			return t.toolDelta(index, "", "", valueStr(field(d, "partial_json")))
		}
	}
	return nil
}

func (t *streamTranslator) geminiFrameVal(root oif.Value) error {
	if e := t.start(valueStr(field(root, "responseId"))); e != nil {
		return e
	}
	candidates := field(root, "candidates")
	for i := range candidates.Len() {
		candidate := candidates.Elem(i)
		index, _ := valuePosition(field(candidate, "index"))
		if index != 0 {
			return protocolError("translation requires one candidate")
		}
		if e := t.geminiCandidateVal(candidate); e != nil {
			return e
		}
	}
	return nil
}

func (t *streamTranslator) geminiCandidateVal(candidate oif.Value) error {
	content := field(candidate, "content")
	parts := field(content, "parts")
	for i := range parts.Len() {
		part := parts.Elem(i)
		if text := valueStr(field(part, "text")); text != "" {
			if field(part, "thought").Raw() == "true" {
				if e := t.reasoningDelta(text); e != nil {
					return e
				}
			} else if e := t.textDelta(text); e != nil {
				return e
			}
		}
		if call := field(part, "functionCall"); presentValue(call) {
			index := len(t.calls)
			id := valueStr(field(call, "id"))
			if id == "" {
				id = "call_" + strconv.Itoa(index)
			}
			args := "{}"
			if a := field(call, "args"); presentValue(a) {
				args = a.Raw()
			}
			if e := t.toolDelta(index, id, valueStr(field(call, "name")), args); e != nil {
				return e
			}
		}
	}
	return nil
}

func (t *streamTranslator) bedrockFrameVal(kind string, root oif.Value) error {
	index, _ := valuePosition(field(root, "contentBlockIndex"))
	switch kind {
	case "messageStart":
		return t.start("")
	case "contentBlockStart":
		start := field(root, "start")
		if call := field(start, "toolUse"); call.Kind() == oif.Object {
			return t.toolDelta(index, valueStr(field(call, "toolUseId")), valueStr(field(call, "name")), "")
		}
	case "contentBlockDelta":
		delta := field(root, "delta")
		if text := valueStr(field(delta, "text")); text != "" {
			if e := t.textDelta(text); e != nil {
				return e
			}
		}
		if reasoning := field(delta, "reasoningContent"); reasoning.Kind() == oif.Object {
			if e := t.reasoningDelta(valueStr(field(reasoning, "text"))); e != nil {
				return e
			}
		}
		if call := field(delta, "toolUse"); call.Kind() == oif.Object {
			return t.toolDelta(index, "", "", valueStr(field(call, "input")))
		}
	}
	return nil
}

func (t *streamTranslator) emitToolBlock(index int, call *streamCall, partial string) error {
	block, opened := t.blocks[index]
	if !opened {
		block = t.nextBlock
		t.nextBlock++
		t.blocks[index] = block
		switch t.target {
		case wire.Anthropic:
			if e := t.send("content_block_start", Object{"type": raw("content_block_start"), "index": raw(block), "content_block": raw(map[string]any{"type": "tool_use", "id": call.id, "name": call.name, "input": map[string]any{}})}); e != nil {
				return e
			}
		case wire.Responses:
			if e := t.send("response.output_item.added", Object{"type": raw("response.output_item.added"), "output_index": raw(block), "item": raw(map[string]any{"type": "function_call", "id": "fc_" + call.id, "call_id": call.id, "name": call.name, "arguments": "", "status": "in_progress"})}); e != nil {
				return e
			}
		}
	}
	if partial == "" {
		return nil
	}
	switch t.target {
	case wire.Anthropic:
		return t.emitAnthropicToolDelta(block, partial)
	case wire.Responses:
		return t.emitResponsesToolDelta(call.id, block, partial)
	}
	return nil
}

func (t *streamTranslator) finishAnthropic(summary *wire.Completion) error {
	for i := 0; i < t.nextBlock; i++ {
		if e := t.send("content_block_stop", Object{"type": raw("content_block_stop"), "index": raw(i)}); e != nil {
			return e
		}
	}
	reason := "end_turn"
	switch summary.FinishReason {
	case "tool_calls":
		reason = "tool_use"
	case "length":
		reason = "max_tokens"
	case "content_filter":
		reason = "refusal"
	}
	f := Object{"type": raw("message_delta"), "delta": raw(map[string]any{"stop_reason": reason, "stop_sequence": nil})}
	if summary.Usage != nil {
		f["usage"] = raw(buildRenderAnthUsage(summary.Usage))
	}
	if e := t.send("message_delta", f); e != nil {
		return e
	}
	return t.send("message_stop", Object{"type": raw("message_stop")})
}

func (t *streamTranslator) finishResponses(summary *wire.Completion) error {
	output := make([]Object, t.nextBlock)
	if t.textBlock != nil {
		index := *t.textBlock
		part := Object{"type": raw("output_text"), "text": raw(t.text.String()), "annotations": raw([]any{})}
		if e := t.send("response.output_text.done", Object{"type": raw("response.output_text.done"), "item_id": raw("msg_" + t.id), "output_index": raw(index), "content_index": raw(0), "text": raw(t.text.String())}); e != nil {
			return e
		}
		if e := t.send("response.content_part.done", Object{"type": raw("response.content_part.done"), "item_id": raw("msg_" + t.id), "output_index": raw(index), "content_index": raw(0), "part": raw(part)}); e != nil {
			return e
		}
		output[index] = Object{"id": raw("msg_" + t.id), "type": raw("message"), "role": raw("assistant"), "status": raw("completed"), "content": raw([]Object{part})}
	}
	for _, i := range slices.Sorted(maps.Keys(t.calls)) {
		call := t.calls[i]
		index := t.blocks[i]
		if e := t.send("response.function_call_arguments.done", Object{"type": raw("response.function_call_arguments.done"), "item_id": raw("fc_" + call.id), "output_index": raw(index), "arguments": raw(call.arguments.String())}); e != nil {
			return e
		}
		output[index] = Object{"id": raw("fc_" + call.id), "type": raw("function_call"), "status": raw("completed"), "call_id": raw(call.id), "name": raw(call.name), "arguments": raw(call.arguments.String())}
	}
	if e := t.finishRefusal(output); e != nil {
		return e
	}
	for i, item := range output {
		if e := t.send("response.output_item.done", Object{"type": raw("response.output_item.done"), "output_index": raw(i), "item": raw(item)}); e != nil {
			return e
		}
	}
	f, _ := object(renderCompletion(summary, t.target, t.route, t.showReasoning))
	f["output"] = raw(output)
	kind := "response." + str(f["status"])
	return t.send(kind, Object{"type": raw(kind), "response": raw(f)})
}
