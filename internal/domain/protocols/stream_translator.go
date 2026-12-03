package protocols

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type streamCall struct {
	id, name  string
	arguments strings.Builder
}

type streamTranslator struct {
	source, target            wire.Format
	route, quotedRoute        string
	limit                     int
	includeUsage              bool
	candidateIndex            int
	suppressDone              bool
	emit                      wire.Emit
	started                   bool
	id, quotedID              string
	text                      strings.Builder
	calls                     map[int]*streamCall
	responseTexts             map[int]*strings.Builder
	responseRefusals          map[int]*strings.Builder
	blocks                    map[int]int
	textBlock                 *int
	refusalBlock              *int
	refusal                   strings.Builder
	refused                   bool
	sequence, nextBlock, size int
	retained                  *int
}

func newStreamTranslator(source, target wire.Format, route string, limit int, includeUsage bool, emit wire.Emit) *streamTranslator {
	return &streamTranslator{
		source: source, target: target, route: route, quotedRoute: quoteJSONString(route),
		limit: limit, includeUsage: includeUsage, emit: emit,
		calls: map[int]*streamCall{}, responseTexts: map[int]*strings.Builder{},
		responseRefusals: map[int]*strings.Builder{}, blocks: map[int]int{},
	}
}

func responseBuffer(buffers map[int]*strings.Builder, index int) *strings.Builder {
	buffer := buffers[index]
	if buffer == nil {
		buffer = &strings.Builder{}
		buffers[index] = buffer
	}
	return buffer
}

func (t *streamTranslator) send(event string, f Object) error {
	if t.target == wire.Responses {
		f["sequence_number"] = raw(t.sequence)
		t.sequence++
	}
	return t.emit(eventFrame(event, f))
}

func (t *streamTranslator) start(id string) error {
	if t.started {
		return nil
	}
	t.started = true
	if id == "" {
		t.id = "olp_stream"
	} else {
		t.id = strings.Clone(id)
	}
	t.quotedID = quoteJSONString(t.id)
	if t.quotedRoute == "" {
		t.quotedRoute = quoteJSONString(t.route)
	}
	switch t.target {
	case wire.Chat:
		return t.emitChatRoleStart()
	case wire.Anthropic:
		out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+192)
		out = append(out, "event: message_start\ndata: {\"message\":{\"content\":[],\"id\":"...)
		out = append(out, t.quotedID...)
		out = append(out, ",\"model\":"...)
		out = append(out, t.quotedRoute...)
		out = append(out, ",\"role\":\"assistant\",\"stop_reason\":null,\"stop_sequence\":null,\"type\":\"message\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0}},\"type\":\"message_start\"}\n\n"...)
		return t.emit(out)
	case wire.Responses:
		seq := t.sequence
		t.sequence++
		out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+192)
		out = append(out, "event: response.created\ndata: {\"response\":{\"created_at\":0,\"id\":"...)
		out = append(out, t.quotedID...)
		out = append(out, ",\"model\":"...)
		out = append(out, t.quotedRoute...)
		out = append(out, ",\"object\":\"response\",\"output\":[],\"status\":\"in_progress\"},\"sequence_number\":"...)
		out = strconv.AppendInt(out, int64(seq), 10)
		out = append(out, ",\"type\":\"response.created\"}\n\n"...)
		return t.emit(out)
	}
	return nil
}

func (t *streamTranslator) emitChatRoleStart() error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+128)
	out = append(out, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null,\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	out = append(out, "}],\"created\":0,\"id\":"...)
	out = append(out, t.quotedID...)
	out = append(out, ",\"model\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"object\":\"chat.completion.chunk\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitChatDeltaString(field, text string) error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(text)+140)
	out = append(out, "data: {\"choices\":[{\"delta\":{\""...)
	out = append(out, field...)
	out = append(out, "\":"...)
	out = appendJSONString(out, text)
	out = append(out, "},\"finish_reason\":null,\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	out = append(out, "}],\"created\":0,\"id\":"...)
	out = append(out, t.quotedID...)
	out = append(out, ",\"model\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"object\":\"chat.completion.chunk\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitChatToolDelta(position int, id, name, args string) error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(id)+len(name)+len(args)+180)
	out = append(out, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{"...)
	first := true
	if args != "" {
		out = append(out, "\"arguments\":"...)
		out = appendJSONString(out, args)
		first = false
	}
	if name != "" {
		if !first {
			out = append(out, ',')
		}
		out = append(out, "\"name\":"...)
		out = appendJSONString(out, name)
	}
	out = append(out, '}')
	if id != "" {
		out = append(out, ",\"id\":"...)
		out = appendJSONString(out, id)
	}
	out = append(out, ",\"index\":"...)
	out = strconv.AppendInt(out, int64(position), 10)
	if id != "" {
		out = append(out, ",\"type\":\"function\""...)
	}
	out = append(out, "}]},\"finish_reason\":null,\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	out = append(out, "}],\"created\":0,\"id\":"...)
	out = append(out, t.quotedID...)
	out = append(out, ",\"model\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"object\":\"chat.completion.chunk\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitAnthropicTextDelta(block int, text string) error {
	out := make([]byte, 0, len(text)+112)
	out = append(out, "event: content_block_delta\ndata: {\"delta\":{\"text\":"...)
	out = appendJSONString(out, text)
	out = append(out, ",\"type\":\"text_delta\"},\"index\":"...)
	out = strconv.AppendInt(out, int64(block), 10)
	out = append(out, ",\"type\":\"content_block_delta\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitAnthropicToolDelta(block int, partial string) error {
	out := make([]byte, 0, len(partial)+128)
	out = append(out, "event: content_block_delta\ndata: {\"delta\":{\"partial_json\":"...)
	out = appendJSONString(out, partial)
	out = append(out, ",\"type\":\"input_json_delta\"},\"index\":"...)
	out = strconv.AppendInt(out, int64(block), 10)
	out = append(out, ",\"type\":\"content_block_delta\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitResponsesTextDelta(block int, text string) error {
	seq := t.sequence
	t.sequence++
	out := make([]byte, 0, len(t.id)+len(text)+148)
	out = append(out, "event: response.output_text.delta\ndata: {\"content_index\":0,\"delta\":"...)
	out = appendJSONString(out, text)
	out = append(out, ",\"item_id\":"...)
	out = appendJSONString(out, "msg_"+t.id)
	out = append(out, ",\"output_index\":"...)
	out = strconv.AppendInt(out, int64(block), 10)
	out = append(out, ",\"sequence_number\":"...)
	out = strconv.AppendInt(out, int64(seq), 10)
	out = append(out, ",\"type\":\"response.output_text.delta\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitResponsesToolDelta(callID string, block int, partial string) error {
	seq := t.sequence
	t.sequence++
	out := make([]byte, 0, len(callID)+len(partial)+160)
	out = append(out, "event: response.function_call_arguments.delta\ndata: {\"delta\":"...)
	out = appendJSONString(out, partial)
	out = append(out, ",\"item_id\":"...)
	out = appendJSONString(out, "fc_"+callID)
	out = append(out, ",\"output_index\":"...)
	out = strconv.AppendInt(out, int64(block), 10)
	out = append(out, ",\"sequence_number\":"...)
	out = strconv.AppendInt(out, int64(seq), 10)
	out = append(out, ",\"type\":\"response.function_call_arguments.delta\"}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) emitGeminiTextDelta(text string) error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(text)+128)
	out = append(out, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":"...)
	out = appendJSONString(out, text)
	out = append(out, "}],\"role\":\"model\"},\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	out = append(out, "}],\"modelVersion\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"responseId\":"...)
	out = append(out, t.quotedID...)
	out = append(out, "}\n\n"...)
	return t.emit(out)
}

func (t *streamTranslator) reserve(n int) error {
	used := &t.size
	if t.retained != nil {
		used = t.retained
	}
	*used += n
	if *used > t.limit {
		return wire.ErrEventTooLarge
	}
	return nil
}

func (t *streamTranslator) textDelta(text string) error {
	if text == "" {
		return nil
	}
	if e := t.start(""); e != nil {
		return e
	}
	if t.source == wire.Responses && t.target != wire.Responses {
		if err := t.reserve(len(text)); err != nil {
			return err
		}
		t.text.WriteString(text)
	}
	switch t.target {
	case wire.Chat:
		return t.emitChatDeltaString("content", text)
	case wire.Anthropic:
		if t.textBlock == nil {
			index := t.nextBlock
			t.nextBlock++
			t.textBlock = &index
			out := make([]byte, 0, 128)
			out = append(out, "event: content_block_start\ndata: {\"content_block\":{\"text\":\"\",\"type\":\"text\"},\"index\":"...)
			out = strconv.AppendInt(out, int64(index), 10)
			out = append(out, ",\"type\":\"content_block_start\"}\n\n"...)
			if e := t.emit(out); e != nil {
				return e
			}
		}
		return t.emitAnthropicTextDelta(*t.textBlock, text)
	case wire.Responses:
		if e := t.reserve(len(text)); e != nil {
			return e
		}
		if t.textBlock == nil {
			index := t.nextBlock
			t.nextBlock++
			t.textBlock = &index
			if e := t.send("response.output_item.added", Object{"type": raw("response.output_item.added"), "output_index": raw(index), "item": raw(map[string]any{"id": "msg_" + t.id, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}})}); e != nil {
				return e
			}
			if e := t.send("response.content_part.added", Object{"type": raw("response.content_part.added"), "item_id": raw("msg_" + t.id), "output_index": raw(index), "content_index": raw(0), "part": raw(map[string]any{"type": "output_text", "text": "", "annotations": []any{}})}); e != nil {
				return e
			}
		}
		t.text.WriteString(text)
		return t.emitResponsesTextDelta(*t.textBlock, text)
	default:
		return t.emitGeminiTextDelta(text)
	}
}

func (t *streamTranslator) toolDelta(index int, id, name, args string) error {
	if e := t.start(""); e != nil {
		return e
	}
	call := t.calls[index]
	if call == nil {
		if e := t.reserve(64); e != nil {
			return e
		}
		call = &streamCall{}
		t.calls[index] = call
	}
	if id != "" {
		if call.id == "" {
			call.id = strings.Clone(id)
		} else {
			call.id += id
		}
	}
	if name != "" {
		if call.name == "" {
			call.name = strings.Clone(name)
		} else {
			call.name += name
		}
	}
	if e := t.reserve(len(args) + len(id) + len(name)); e != nil {
		return e
	}
	call.arguments.WriteString(args)
	if t.target == wire.Chat {
		position, ok := t.blocks[index]
		if !ok {
			position = len(t.blocks)
			t.blocks[index] = position
		}
		return t.emitChatToolDelta(position, id, name, args)
	}
	if call.id == "" || call.name == "" || call.arguments.Len() == 0 {
		return nil
	}
	block, opened := t.blocks[index]
	if t.source == wire.Chat && (t.target == wire.Responses || t.target == wire.Anthropic) && (id != "" || name != "") {
		if opened {
			return protocolError("tool identity changed after the translated tool started")
		}
		return nil
	}
	partial := args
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
		partial = call.arguments.String()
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

func (t *streamTranslator) chat(delta Object, finish *string, usage *wire.Usage) error {
	choices := []Object{}
	if delta != nil || finish != nil {
		choices = append(choices, Object{"index": raw(t.candidateIndex), "delta": raw(delta), "finish_reason": raw(finish)})
	}
	f := Object{"id": raw(t.id), "object": raw("chat.completion.chunk"), "created": raw(0), "model": raw(t.route), "choices": raw(choices)}
	if usage != nil {
		f["usage"] = raw(chatUsage(usage))
	}
	return t.send("", f)
}

func (t *streamTranslator) responseToolSnapshotValues(index int, id, name, arguments string) error {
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

func (t *streamTranslator) responseTextDelta(index int, text string) error {
	responseBuffer(t.responseTexts, index).WriteString(text)
	return t.textDelta(text)
}

func (t *streamTranslator) responseRefusalDelta(index int, text string) error {
	responseBuffer(t.responseRefusals, index).WriteString(text)
	return t.refusalDelta(text)
}

func (t *streamTranslator) responseMessageSnapshotValues(index int, text, refusal string) error {
	texts, refusals := responseBuffer(t.responseTexts, index), responseBuffer(t.responseRefusals, index)
	if !strings.HasPrefix(text, texts.String()) || !strings.HasPrefix(refusal, refusals.String()) {
		return protocolError("Responses message snapshot disagrees with streamed deltas")
	}
	if err := t.responseTextDelta(index, text[texts.Len():]); err != nil {
		return err
	}
	return t.responseRefusalDelta(index, refusal[refusals.Len():])
}

func (t *streamTranslator) summary(c *wire.Completion) (*wire.Completion, error) {
	summary := *c
	summary.UpstreamID = t.id
	summary.OutputText = t.text.String()
	summary.Refusal = t.refusal.String()
	if t.refused && summary.FinishReason == "stop" && t.target.Surface() != "openai" {
		summary.FinishReason = "content_filter"
	}
	summary.ToolCalls = nil
	for _, i := range slices.Sorted(maps.Keys(t.calls)) {
		call := t.calls[i]
		if call.id == "" || call.name == "" {
			return nil, protocolError("incomplete translated tool call")
		}
		_, opened := t.blocks[i]
		if call.arguments.Len() == 0 || !opened {
			arguments := ""
			if call.arguments.Len() == 0 {
				arguments = "{}"
			}
			if err := t.toolDelta(i, "", "", arguments); err != nil {
				return nil, err
			}
		}
		if _, e := object([]byte(call.arguments.String())); e != nil {
			return nil, protocolError("incomplete translated tool arguments")
		}
		summary.ToolCalls = append(summary.ToolCalls, wire.ToolCall{ID: call.id, Name: call.name, Arguments: call.arguments.String()})
	}
	if len(summary.ToolCalls) > 0 && summary.FinishReason == "stop" {
		summary.FinishReason = "tool_calls"
	}
	return &summary, nil
}

func (t *streamTranslator) finish(c *wire.Completion) error {
	if e := t.start(c.UpstreamID); e != nil {
		return e
	}
	summary, err := t.summary(c)
	if err != nil {
		return err
	}
	switch t.target {
	case wire.Chat:
		if e := t.chat(Object{}, &summary.FinishReason, nil); e != nil {
			return e
		}
		if t.includeUsage && summary.Usage != nil {
			if e := t.chat(nil, nil, summary.Usage); e != nil {
				return e
			}
		}
		if t.suppressDone {
			return nil
		}
		return t.emit([]byte("data: [DONE]\n\n"))
	case wire.Anthropic:
		return t.finishAnthropic(summary)
	case wire.Responses:
		return t.finishResponses(summary)
	default:
		summary.OutputText = ""
		body := renderCompletion(summary, t.target, t.route)
		if t.candidateIndex == 0 {
			return t.emit(sseFrameBytes("", string(body)))
		}
		f, _ := object(body)
		candidates := arr(f["candidates"])
		for i, v := range candidates {
			entry, _ := object(v)
			entry["index"] = raw(t.candidateIndex)
			candidates[i] = raw(entry)
		}
		f["candidates"] = raw(candidates)
		return t.send("", f)
	}
}
