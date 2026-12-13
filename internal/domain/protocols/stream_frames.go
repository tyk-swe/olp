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
	t.turn.event(t.source, root, kind)
	switch t.source {
	case wire.Chat:
		return t.chatFrameVal(root)
	case wire.Responses:
		return t.responses.responsesFrameVal(t, root)
	case wire.Anthropic:
		return t.anthropicFrameVal(root)
	case wire.Gemini:
		return t.geminiFrameVal(root)
	case wire.Bedrock:
		return t.bedrockFrameVal(kind, root)
	}
	return nil
}

func (t *streamTranslator) chatFrameVal(root oif.Value) error {
	if e := t.start(wire.StringValue(wire.Field(root, "id"))); e != nil {
		return e
	}
	choices := wire.Field(root, "choices")
	for i := range choices.Len() {
		choice := choices.Elem(i)
		idx, _ := wire.Position(wire.Field(choice, "index"))
		if idx != 0 {
			return protocolError("translation requires one candidate")
		}
		if e := t.chatChoiceVal(choice); e != nil {
			return e
		}
		if t.bufferedTools() != nil && wire.StringValue(wire.Field(choice, "finish_reason")) != "" {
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
	delta := wire.Field(choice, "delta")
	if delta.Kind() != oif.Object {
		return nil
	}
	reasoning := wire.ChatReasoningText(delta)
	t.turn.chat(delta, reasoning)
	if reasoning != "" {
		if e := t.reasoningDelta(reasoning); e != nil {
			return e
		}
	}
	if refusal := wire.StringValue(wire.Field(delta, "refusal")); refusal != "" {
		if e := t.refusalDelta(refusal); e != nil {
			return e
		}
	}
	if content := wire.StringValue(wire.Field(delta, "content")); content != "" {
		if e := t.textDelta(content); e != nil {
			return e
		}
	}
	calls := wire.Field(delta, "tool_calls")
	for j := range calls.Len() {
		call := calls.Elem(j)
		index, _ := wire.Position(wire.Field(call, "index"))
		fun := wire.Field(call, "function")
		if e := t.toolDelta(index, wire.StringValue(wire.Field(call, "id")), wire.StringValue(wire.Field(fun, "name")), wire.StringValue(wire.Field(fun, "arguments"))); e != nil {
			return e
		}
	}
	return nil
}

type responsesStreamDecoder struct {
	texts, refusals map[int]*strings.Builder
	reasoning       map[responseSummaryKey]*strings.Builder
}

func (d *responsesStreamDecoder) responsesFrameVal(t *streamTranslator, root oif.Value) error {
	if response := wire.Field(root, "response"); wire.Present(response) {
		if response.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		if e := t.start(wire.StringValue(wire.Field(response, "id"))); e != nil {
			return e
		}
	}
	switch wire.StringValue(wire.Field(root, "type")) {
	case "response.function_call_arguments.done":
		index, _ := wire.Position(wire.Field(root, "output_index"))
		call, present := t.calls[index]
		if !present {
			return protocolError("Responses argument snapshot has no tool call")
		}
		return d.responseToolSnapshotValues(t, index, call.id, call.name, wire.StringValue(wire.Field(root, "arguments")))
	case "response.output_item.done":
		item := wire.Field(root, "item")
		if t.target != wire.Responses {
			if err := validateResponsesItemValue(item); err != nil {
				return err
			}
		}
		index, _ := wire.Position(wire.Field(root, "output_index"))
		return d.responseItemSnapshotVal(t, index, item)
	case "response.completed", "response.incomplete":
		response := wire.Field(root, "response")
		if t.target != wire.Responses {
			if err := validateResponsesOutputValue(response); err != nil {
				return err
			}
		}
		output := wire.Field(response, "output")
		for index := range output.Len() {
			if err := d.responseItemSnapshotVal(t, index, output.Elem(index)); err != nil {
				return err
			}
		}
		return nil
	case "response.reasoning_summary_text.delta":
		outputIndex, summaryIndex := responseSummaryIndexes(root)
		return d.responseReasoningDelta(t, responseSummaryKey{output: outputIndex, index: summaryIndex}, wire.StringValue(wire.Field(root, "delta")))
	case "response.reasoning_summary_text.done":
		outputIndex, summaryIndex := responseSummaryIndexes(root)
		return d.responseReasoningSnapshot(t, responseSummaryKey{output: outputIndex, index: summaryIndex}, wire.StringValue(wire.Field(root, "text")))
	case "response.reasoning_text.delta":
		outputIndex, contentIndex := responseReasoningIndexes(root, "content_index")
		return d.responseReasoningDelta(t, responseSummaryKey{output: outputIndex, index: contentIndex, content: true}, wire.StringValue(wire.Field(root, "delta")))
	case "response.reasoning_text.done":
		outputIndex, contentIndex := responseReasoningIndexes(root, "content_index")
		return d.responseReasoningSnapshot(t, responseSummaryKey{output: outputIndex, index: contentIndex, content: true}, wire.StringValue(wire.Field(root, "text")))
	case "response.reasoning_summary_part.added", "response.reasoning_summary_part.done":
		outputIndex, summaryIndex := responseSummaryIndexes(root)
		part := wire.Field(root, "part")
		if wire.StringValue(wire.Field(part, "type")) != "summary_text" {
			return nil
		}
		return d.responseReasoningSnapshot(t, responseSummaryKey{output: outputIndex, index: summaryIndex}, wire.StringValue(wire.Field(part, "text")))
	case "response.refusal.delta":
		index, _ := wire.Position(wire.Field(root, "output_index"))
		return d.responseRefusalDelta(t, index, wire.StringValue(wire.Field(root, "delta")))
	case "response.output_text.delta":
		index, _ := wire.Position(wire.Field(root, "output_index"))
		return d.responseTextDelta(t, index, wire.StringValue(wire.Field(root, "delta")))
	case "response.output_item.added":
		item := wire.Field(root, "item")
		if item.Kind() == oif.Object && t.target != wire.Responses {
			if err := validateResponsesItemValue(item); err != nil {
				return err
			}
		}
		if wire.StringValue(wire.Field(item, "type")) == "reasoning" {
			index, _ := wire.Position(wire.Field(root, "output_index"))
			return d.responseReasoningItemSnapshot(t, index, item)
		}
		if wire.StringValue(wire.Field(item, "type")) == "function_call" {
			index, _ := wire.Position(wire.Field(root, "output_index"))
			return t.toolDelta(index, wire.StringValue(wire.Field(item, "call_id")), wire.StringValue(wire.Field(item, "name")), wire.StringValue(wire.Field(item, "arguments")))
		}
	case "response.function_call_arguments.delta":
		index, _ := wire.Position(wire.Field(root, "output_index"))
		return t.toolDelta(index, "", "", wire.StringValue(wire.Field(root, "delta")))
	}
	return nil
}

func (d *responsesStreamDecoder) responseItemSnapshotVal(t *streamTranslator, index int, item oif.Value) error {
	switch wire.StringValue(wire.Field(item, "type")) {
	case "function_call":
		return d.responseToolSnapshotValues(t, index, wire.StringValue(wire.Field(item, "call_id")), wire.StringValue(wire.Field(item, "name")), wire.StringValue(wire.Field(item, "arguments")))
	case "reasoning":
		return d.responseReasoningItemSnapshot(t, index, item)
	case "message":
		var text, refusal strings.Builder
		content := wire.Field(item, "content")
		for i := range content.Len() {
			part := content.Elem(i)
			switch wire.StringValue(wire.Field(part, "type")) {
			case "output_text":
				text.WriteString(wire.StringValue(wire.Field(part, "text")))
			case "refusal":
				refusal.WriteString(wire.StringValue(wire.Field(part, "refusal")))
			}
		}
		return d.responseMessageSnapshotValues(t, index, text.String(), refusal.String())
	}
	return nil
}

func responseBuffer(buffers map[int]*strings.Builder, index int) *strings.Builder {
	buffer := buffers[index]
	if buffer == nil {
		buffer = &strings.Builder{}
		buffers[index] = buffer
	}
	return buffer
}

func (d *responsesStreamDecoder) responseToolSnapshotValues(t *streamTranslator, index int, id, name, arguments string) error {
	if id == "" || name == "" {
		return protocolError("incomplete translated tool identity")
	}
	if _, err := object([]byte(arguments)); err != nil {
		return protocolError("incomplete translated tool arguments")
	}
	call := t.calls[index]
	if call == nil {
		return t.toolDelta(index, id, name, arguments)
	}
	if call.id != id || call.name != name || !strings.HasPrefix(arguments, call.arguments.String()) {
		return protocolError("translated tool snapshot disagrees with deltas")
	}
	return t.toolDelta(index, "", "", strings.TrimPrefix(arguments, call.arguments.String()))
}

func (d *responsesStreamDecoder) responseTextDelta(t *streamTranslator, index int, text string) error {
	responseBuffer(d.texts, index).WriteString(text)
	return t.textDelta(text)
}

func (d *responsesStreamDecoder) responseRefusalDelta(t *streamTranslator, index int, text string) error {
	responseBuffer(d.refusals, index).WriteString(text)
	return t.refusalDelta(text)
}

func (d *responsesStreamDecoder) responseMessageSnapshotValues(t *streamTranslator, index int, text, refusal string) error {
	texts, refusals := responseBuffer(d.texts, index), responseBuffer(d.refusals, index)
	if !strings.HasPrefix(text, texts.String()) || !strings.HasPrefix(refusal, refusals.String()) {
		return protocolError("Responses message snapshot disagrees with streamed deltas")
	}
	if err := d.responseTextDelta(t, index, text[texts.Len():]); err != nil {
		return err
	}
	return d.responseRefusalDelta(t, index, refusal[refusals.Len():])
}

func validateResponsesOutputValue(response oif.Value) error {
	output := wire.Field(response, "output")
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
	switch wire.StringValue(wire.Field(item, "type")) {
	case "reasoning":
		for i := range item.Len() {
			m := item.MemberAt(i)
			switch m.Name {
			case "type", "id", "status":
			case "encrypted_content":
				if m.Value.Kind() != oif.Null && m.Value.Kind() != oif.String {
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
			case "content":
				if m.Value.Kind() != oif.Array {
					return protocolError("unrepresentable translated reasoning content")
				}
				for i := range m.Value.Len() {
					if !validResponsesReasoningTextPart(m.Value.Elem(i)) {
						return protocolError("unrepresentable translated reasoning content")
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
		content := wire.Field(item, "content")
		for i := range content.Len() {
			part := content.Elem(i)
			if part.Kind() != oif.Object {
				return protocolError("unrepresentable translated response content")
			}
			kind := wire.StringValue(wire.Field(part, "type"))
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
	index, _ := wire.Position(wire.Field(root, "index"))
	switch wire.StringValue(wire.Field(root, "type")) {
	case "message_start":
		m := wire.Field(root, "message")
		return t.start(wire.StringValue(wire.Field(m, "id")))
	case "content_block_start":
		b := wire.Field(root, "content_block")
		switch wire.StringValue(wire.Field(b, "type")) {
		case "text":
			return t.textDelta(wire.StringValue(wire.Field(b, "text")))
		case "thinking":
			return t.reasoningDelta(wire.StringValue(wire.Field(b, "thinking")))
		case "tool_use":
			input := ""
			if inVal := wire.Field(b, "input"); inVal.Kind() == oif.Object && inVal.Len() > 0 {
				input = inVal.Raw()
			}
			return t.toolDelta(index, wire.StringValue(wire.Field(b, "id")), wire.StringValue(wire.Field(b, "name")), input)
		}
	case "content_block_stop":
		return t.closeEmptyTool(index)
	case "content_block_delta":
		d := wire.Field(root, "delta")
		switch wire.StringValue(wire.Field(d, "type")) {
		case "text_delta":
			return t.textDelta(wire.StringValue(wire.Field(d, "text")))
		case "thinking_delta":
			return t.reasoningDelta(wire.StringValue(wire.Field(d, "thinking")))
		case "input_json_delta":
			return t.toolDelta(index, "", "", wire.StringValue(wire.Field(d, "partial_json")))
		}
	}
	return nil
}

func (t *streamTranslator) geminiFrameVal(root oif.Value) error {
	if e := t.start(wire.StringValue(wire.Field(root, "responseId"))); e != nil {
		return e
	}
	candidates := wire.Field(root, "candidates")
	for i := range candidates.Len() {
		candidate := candidates.Elem(i)
		index, _ := wire.Position(wire.Field(candidate, "index"))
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
	content := wire.Field(candidate, "content")
	parts := wire.Field(content, "parts")
	for i := range parts.Len() {
		part := parts.Elem(i)
		t.turn.gemini(part)
		t.geminiParts++
		if text := wire.StringValue(wire.Field(part, "text")); text != "" {
			if wire.Field(part, "thought").Raw() == "true" {
				if e := t.reasoningDelta(text); e != nil {
					return e
				}
			} else if e := t.textDelta(text); e != nil {
				return e
			}
		}
		if call := wire.Field(part, "functionCall"); wire.Present(call) {
			index := len(t.calls)
			id := wire.StringValue(wire.Field(call, "id"))
			if id == "" {
				id = "call_" + strconv.Itoa(t.geminiParts-1)
			}
			args := "{}"
			if a := wire.Field(call, "args"); wire.Present(a) {
				args = a.Raw()
			}
			if e := t.toolDelta(index, id, wire.StringValue(wire.Field(call, "name")), args); e != nil {
				return e
			}
		}
	}
	return nil
}

func (t *streamTranslator) bedrockFrameVal(kind string, root oif.Value) error {
	index, _ := wire.Position(wire.Field(root, "contentBlockIndex"))
	switch kind {
	case "messageStart":
		return t.start("")
	case "contentBlockStart":
		start := wire.Field(root, "start")
		if call := wire.Field(start, "toolUse"); call.Kind() == oif.Object {
			return t.toolDelta(index, wire.StringValue(wire.Field(call, "toolUseId")), wire.StringValue(wire.Field(call, "name")), "")
		}
	case "contentBlockStop":
		return t.closeEmptyTool(index)
	case "contentBlockDelta":
		delta := wire.Field(root, "delta")
		if text := wire.StringValue(wire.Field(delta, "text")); text != "" {
			if e := t.textDelta(text); e != nil {
				return e
			}
		}
		if reasoning := wire.Field(delta, "reasoningContent"); reasoning.Kind() == oif.Object {
			if e := t.reasoningDelta(wire.StringValue(wire.Field(reasoning, "text"))); e != nil {
				return e
			}
		}
		if call := wire.Field(delta, "toolUse"); call.Kind() == oif.Object {
			return t.toolDelta(index, "", "", wire.StringValue(wire.Field(call, "input")))
		}
	}
	return nil
}
