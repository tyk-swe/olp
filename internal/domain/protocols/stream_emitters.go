package protocols

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type streamEmitter interface {
	start(id string) error
	textDelta(text string) error
	reasoningDelta(text string) error
	toolDelta(index int, call *streamCall, fragment wire.ToolCall) error
	finish(summary *wire.Completion, calls map[int]*streamCall) error
}

type streamOutput struct {
	emit               wire.Emit
	route, quotedRoute string
	id, quotedID       string
}

func (t *streamOutput) setID(id string) {
	t.id = id
	t.quotedID = wire.QuoteJSON(id)
}

func (t *streamOutput) send(event string, fields Object) error {
	return t.emit(eventFrame(event, fields))
}

func newStreamEmitter(target wire.Format, route string, includeUsage bool, emit wire.Emit, projection streamProjection, candidateIndex int, suppressDone bool) streamEmitter {
	output := streamOutput{emit: emit, route: route, quotedRoute: wire.QuoteJSON(route)}
	switch target {
	case wire.Chat:
		return &chatEmitter{
			streamOutput: output, candidateIndex: candidateIndex, includeUsage: includeUsage,
			suppressDone: suppressDone, toolPositions: map[int]int{},
		}
	case wire.Anthropic:
		return &anthropicEmitter{streamOutput: output, streamBlocks: streamBlocks{blocks: map[int]int{}}}
	case wire.Responses:
		return &responsesEmitter{caller: projection.caller, streamOutput: output, streamBlocks: streamBlocks{blocks: map[int]int{}}}
	default:
		return &geminiEmitter{
			streamOutput: output, candidateIndex: candidateIndex, showReasoning: projection.visible,
			emitThoughts: target == wire.Gemini || target == wire.GeminiStream,
		}
	}
}

type chatEmitter struct {
	streamOutput
	toolPositions  map[int]int
	candidateIndex int
	includeUsage   bool
	suppressDone   bool
}

func (t *chatEmitter) start(id string) error {
	t.setID(id)
	return t.emitChatRoleStart()
}

func (t *chatEmitter) textDelta(text string) error {
	return t.emitChatDeltaString("content", text)
}

func (t *chatEmitter) reasoningDelta(text string) error {
	return t.emitChatDeltaString("reasoning_content", text)
}

func (t *chatEmitter) toolDelta(index int, _ *streamCall, fragment wire.ToolCall) error {
	if fragment.ID == "" && fragment.Name == "" && fragment.Arguments == "" {
		return nil
	}
	position, ok := t.toolPositions[index]
	if !ok {
		position = len(t.toolPositions)
		t.toolPositions[index] = position
	}
	return t.emitChatToolDelta(position, fragment.ID, fragment.Name, fragment.Arguments)
}

func (t *chatEmitter) appendChatChunkEnd(out []byte) []byte {
	out = append(out, ",\"logprobs\":null}],\"created\":0,\"id\":"...)
	out = append(out, t.quotedID...)
	out = append(out, ",\"model\":"...)
	out = append(out, t.quotedRoute...)
	return append(out, ",\"object\":\"chat.completion.chunk\"}\n\n"...)
}

func (t *chatEmitter) emitChatRoleStart() error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+128)
	out = append(out, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"},\"finish_reason\":null,\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	return t.emit(t.appendChatChunkEnd(out))
}

func (t *chatEmitter) emitChatDeltaString(field, text string) error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(text)+140)
	out = append(out, "data: {\"choices\":[{\"delta\":{\""...)
	out = append(out, field...)
	out = append(out, "\":"...)
	out = wire.AppendJSONString(out, text)
	out = append(out, "},\"finish_reason\":null,\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	return t.emit(t.appendChatChunkEnd(out))
}

func (t *chatEmitter) emitChatToolDelta(position int, id, name, args string) error {
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(id)+len(name)+len(args)+180)
	out = append(out, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{"...)
	out = append(out, `"arguments":`...)
	out = wire.AppendJSONString(out, args)
	if name != "" {
		out = append(out, `,"name":`...)
		out = wire.AppendJSONString(out, name)
	}
	out = append(out, '}')
	if id != "" {
		out = append(out, ",\"id\":"...)
		out = wire.AppendJSONString(out, id)
	}
	out = append(out, ",\"index\":"...)
	out = strconv.AppendInt(out, int64(position), 10)
	if id != "" {
		out = append(out, ",\"type\":\"function\""...)
	}
	out = append(out, "}]},\"finish_reason\":null,\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	return t.emit(t.appendChatChunkEnd(out))
}

func (t *chatEmitter) chat(delta Object, finish *string, usage *wire.Usage) error {
	choices := []Object{}
	if delta != nil || finish != nil {
		choices = append(choices, Object{"index": raw(t.candidateIndex), "delta": raw(delta), "finish_reason": raw(finish), "logprobs": raw(nil)})
	}
	f := Object{"id": raw(t.id), "object": raw("chat.completion.chunk"), "created": raw(0), "model": raw(t.route), "choices": raw(choices)}
	if usage != nil {
		f["usage"] = raw(buildRenderChatUsage(usage))
	}
	return t.send("", f)
}

func (t *chatEmitter) finish(summary *wire.Completion, _ map[int]*streamCall) error {
	if summary.ReasoningState != "" {
		if err := t.chat(Object{"olp": raw(chatReplay{State: summary.ReasoningState})}, nil, nil); err != nil {
			return err
		}
	}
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
}

type streamBlocks struct {
	blocks    map[int]int
	channels  []*outputChannel
	nextBlock int
}

func (t *streamBlocks) toolOpened(index int) bool {
	_, opened := t.blocks[index]
	return opened
}

func (t *streamBlocks) openToolBlock(index int) (int, bool) {
	if block, opened := t.blocks[index]; opened {
		return block, true
	}
	block := t.nextBlock
	t.nextBlock++
	t.blocks[index] = block
	return block, false
}

func (t *streamBlocks) toolPartial(index int, call *streamCall, arguments string) (string, bool) {
	if call.id == "" || call.name == "" || call.arguments.Len() == 0 {
		return "", false
	}
	if !t.toolOpened(index) {
		return call.arguments.String(), true
	}
	return arguments, true
}

type anthropicEmitter struct {
	streamOutput
	streamBlocks
	activeTool    *streamCall
	deferredTools bool
}

func (t *anthropicEmitter) stopPrevious(next int) error {
	t.activeTool = nil
	if next == 0 {
		return nil
	}
	return t.send("content_block_stop", Object{"type": raw("content_block_stop"), "index": raw(next - 1)})
}

func (t *anthropicEmitter) start(id string) error {
	t.setID(id)
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+192)
	out = append(out, "event: message_start\ndata: {\"message\":{\"content\":[],\"id\":"...)
	out = append(out, t.quotedID...)
	out = append(out, ",\"model\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"role\":\"assistant\",\"stop_reason\":null,\"stop_sequence\":null,\"type\":\"message\",\"usage\":{\"input_tokens\":0,\"output_tokens\":0}},\"type\":\"message_start\"}\n\n"...)
	return t.emit(out)
}

func (t *anthropicEmitter) textDelta(text string) error {
	block, opened := t.channel(wire.Answer)
	if !opened {
		index := block.index
		if err := t.stopPrevious(index); err != nil {
			return err
		}
		out := make([]byte, 0, 128)
		out = append(out, "event: content_block_start\ndata: {\"content_block\":{\"text\":\"\",\"type\":\"text\"},\"index\":"...)
		out = strconv.AppendInt(out, int64(index), 10)
		out = append(out, ",\"type\":\"content_block_start\"}\n\n"...)
		if e := t.emit(out); e != nil {
			return e
		}
	}
	return t.emitAnthropicTextDelta(block.index, text)
}

func (t *anthropicEmitter) emitAnthropicDelta(block int, field, kind, text string) error {
	out := make([]byte, 0, len(text)+128)
	out = append(out, "event: content_block_delta\ndata: {\"delta\":{\""...)
	out = append(out, field...)
	out = append(out, "\":"...)
	out = wire.AppendJSONString(out, text)
	out = append(out, ",\"type\":\""...)
	out = append(out, kind...)
	out = append(out, "\"},\"index\":"...)
	out = strconv.AppendInt(out, int64(block), 10)
	out = append(out, ",\"type\":\"content_block_delta\"}\n\n"...)
	return t.emit(out)
}

func (t *anthropicEmitter) emitAnthropicTextDelta(block int, text string) error {
	return t.emitAnthropicDelta(block, "text", "text_delta", text)
}

func (t *anthropicEmitter) emitAnthropicToolDelta(block int, partial string) error {
	return t.emitAnthropicDelta(block, "partial_json", "input_json_delta", partial)
}

func (t *anthropicEmitter) toolDelta(index int, call *streamCall, fragment wire.ToolCall) error {
	partial, ready := t.toolPartial(index, call, fragment.Arguments)
	if !ready {
		return nil
	}
	if !t.toolOpened(index) && t.activeTool != nil && (t.deferredTools || !json.Valid([]byte(t.activeTool.arguments.String()))) {
		t.deferredTools = true
		return nil
	}
	return t.emitToolBlock(index, call, partial)
}

func (t *anthropicEmitter) emitToolBlock(index int, call *streamCall, partial string) error {
	block, opened := t.openToolBlock(index)
	if !opened {
		if err := t.stopPrevious(block); err != nil {
			return err
		}
		t.activeTool = call
		if e := t.send("content_block_start", Object{"type": raw("content_block_start"), "index": raw(block), "content_block": raw(map[string]any{"type": "tool_use", "id": call.id, "name": call.name, "input": map[string]any{}})}); e != nil {
			return e
		}
	}
	if partial == "" {
		return nil
	}
	if block != t.nextBlock-1 {
		return protocolError("tool delta after content block stop")
	}
	return t.emitAnthropicToolDelta(block, partial)
}

func (t *anthropicEmitter) finish(summary *wire.Completion, calls map[int]*streamCall) error {
	if t.deferredTools {
		for _, index := range slices.Sorted(maps.Keys(calls)) {
			if t.toolOpened(index) {
				continue
			}
			call := calls[index]
			if err := t.emitToolBlock(index, call, call.arguments.String()); err != nil {
				return err
			}
		}
	}
	if err := t.completeThinking(summary.ReasoningState); err != nil {
		return err
	}
	if err := t.stopPrevious(t.nextBlock); err != nil {
		return err
	}
	reason := toAnthropicFinish(summary.FinishReason, summary.Refusal)
	f := Object{"type": raw("message_delta"), "delta": raw(map[string]any{"stop_reason": reason, "stop_sequence": nil})}
	f["usage"] = raw(buildRenderAnthUsage(summary.Usage))
	if e := t.send("message_delta", f); e != nil {
		return e
	}
	return t.send("message_stop", Object{"type": raw("message_stop")})
}

type responsesEmitter struct {
	caller *wire.Request
	streamOutput
	streamBlocks
	text         strings.Builder
	refusalBlock *int
	sequence     int
}

func (t *responsesEmitter) nextSequence() int {
	sequence := t.sequence
	t.sequence++
	return sequence
}

func (t *responsesEmitter) start(id string) error {
	t.setID(id)
	response := responsesEnvelope(t.caller, id, t.route, "in_progress", []any{}, nil, nil)
	if err := t.responseEvent("response.created", response); err != nil {
		return err
	}
	return t.responseEvent("response.in_progress", response)
}

func (t *responsesEmitter) responseEvent(kind string, response renderRespOut) error {
	return t.send(kind, Object{"sequence_number": raw(t.nextSequence()), "type": raw(kind), "response": raw(response)})
}

func (t *responsesEmitter) textDelta(text string) error {
	block, opened := t.channel(wire.Answer)
	id := indexedID("msg_", t.id, block.index)
	if !opened {
		index := block.index
		if e := t.send("response.output_item.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.output_item.added"), "output_index": raw(index), "item": raw(map[string]any{"id": id, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}})}); e != nil {
			return e
		}
		if e := t.send("response.content_part.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.content_part.added"), "item_id": raw(id), "output_index": raw(index), "content_index": raw(0), "part": raw(renderRespTextPart{Type: "output_text"})}); e != nil {
			return e
		}
	}
	t.text.WriteString(text)
	block.text.WriteString(text)
	return t.emitResponsesDelta("response.output_text.delta", "\"content_index\":0,\"logprobs\":[],", id, block.index, text)
}

func (t *responsesEmitter) emitResponsesDelta(event, prefix, itemID string, block int, delta string) error {
	seq := t.nextSequence()
	out := make([]byte, 0, len(itemID)+len(delta)+len(event)+160)
	out = append(out, "event: "...)
	out = append(out, event...)
	out = append(out, "\ndata: {"...)
	out = append(out, prefix...)
	out = append(out, "\"delta\":"...)
	out = wire.AppendJSONString(out, delta)
	out = append(out, ",\"item_id\":"...)
	out = wire.AppendJSONString(out, itemID)
	out = append(out, ",\"output_index\":"...)
	out = strconv.AppendInt(out, int64(block), 10)
	out = append(out, ",\"sequence_number\":"...)
	out = strconv.AppendInt(out, int64(seq), 10)
	out = append(out, ",\"type\":\""...)
	out = append(out, event...)
	out = append(out, "\"}\n\n"...)
	return t.emit(out)
}

func (t *responsesEmitter) emitResponsesToolDelta(callID string, block int, partial string) error {
	return t.emitResponsesDelta("response.function_call_arguments.delta", "", "fc_"+callID, block, partial)
}

func (t *responsesEmitter) toolDelta(index int, call *streamCall, fragment wire.ToolCall) error {
	partial, ready := t.toolPartial(index, call, fragment.Arguments)
	if !ready {
		return nil
	}
	return t.emitToolBlock(index, call, partial)
}

func (t *responsesEmitter) emitToolBlock(index int, call *streamCall, partial string) error {
	block, opened := t.openToolBlock(index)
	if !opened {
		if e := t.send("response.output_item.added", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.output_item.added"), "output_index": raw(block), "item": raw(map[string]any{"type": "function_call", "id": "fc_" + call.id, "call_id": call.id, "name": call.name, "arguments": "", "status": "in_progress"})}); e != nil {
			return e
		}
	}
	if partial == "" {
		return nil
	}
	return t.emitResponsesToolDelta(call.id, block, partial)
}

func (t *responsesEmitter) finish(summary *wire.Completion, calls map[int]*streamCall) error {
	output, err := t.finishChannels(summary.ReasoningState)
	if err != nil {
		return err
	}
	for _, i := range slices.Sorted(maps.Keys(calls)) {
		call := calls[i]
		index := t.blocks[i]
		if e := t.send("response.function_call_arguments.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.function_call_arguments.done"), "item_id": raw("fc_" + call.id), "output_index": raw(index), "name": raw(call.name), "arguments": raw(call.arguments.String())}); e != nil {
			return e
		}
		output[index] = Object{"id": raw("fc_" + call.id), "type": raw("function_call"), "status": raw("completed"), "call_id": raw(call.id), "name": raw(call.name), "arguments": raw(call.arguments.String())}
	}
	if t.refusalBlock != nil {
		index := *t.refusalBlock
		item, err := t.finishRefusal(index, summary.Refusal)
		if err != nil {
			return err
		}
		output[index] = item
	}
	for i, item := range output {
		if e := t.send("response.output_item.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.output_item.done"), "output_index": raw(i), "item": raw(item)}); e != nil {
			return e
		}
	}
	items := make([]any, len(output))
	for i, item := range output {
		if item != nil {
			items[i] = item
		}
	}
	status, incomplete := toResponsesStatus(summary.FinishReason)
	response := responsesEnvelope(t.caller, summary.UpstreamID, t.route, status, items, incomplete, summary.Usage)
	return t.responseEvent("response."+status, response)
}

type geminiEmitter struct {
	streamOutput
	candidateIndex int
	showReasoning  bool
	emitThoughts   bool
	pending        map[int]*streamCall
}

func (t *geminiEmitter) start(id string) error {
	t.setID(id)
	return nil
}

func (t *geminiEmitter) textDelta(text string) error {
	return t.emitGeminiTextDelta(text, false)
}

func (t *geminiEmitter) reasoningDelta(text string) error {
	if !t.emitThoughts {
		return nil
	}
	return t.emitGeminiTextDelta(text, true)
}

func (t *geminiEmitter) toolDelta(index int, call *streamCall, fragment wire.ToolCall) error {
	if fragment == (wire.ToolCall{}) {
		return nil
	}
	if t.pending == nil {
		t.pending = make(map[int]*streamCall)
	}
	t.pending[index] = call
	return nil
}

func (t *geminiEmitter) pendingCalls() []wire.ToolCall {
	calls := make([]wire.ToolCall, 0, len(t.pending))
	for _, i := range slices.Sorted(maps.Keys(t.pending)) {
		call := t.pending[i]
		calls = append(calls, wire.ToolCall{ID: call.id, Name: call.name, Arguments: call.arguments.String()})
	}
	return calls
}

func (t *geminiEmitter) flushCalls() error {
	calls := t.pendingCalls()
	for _, call := range calls {
		if call.ID == "" || call.Name == "" {
			return nil
		}
		if _, err := object([]byte(call.Arguments)); err != nil {
			return nil
		}
	}
	candidate := renderGeminiCandidate(&wire.Completion{ToolCalls: calls}, t.candidateIndex, false)
	candidate.FinishReason = ""
	frame := renderGeminiCandidates(t.id, t.route, nil, []renderGemCand{candidate})
	t.pending = nil
	return t.emit(wire.SSEFrame("", string(frame)))
}

func (t *geminiEmitter) emitGeminiTextDelta(text string, thought bool) error {
	if len(t.pending) > 0 {
		if err := t.flushCalls(); err != nil {
			return err
		}
	}
	out := make([]byte, 0, len(t.quotedID)+len(t.quotedRoute)+len(text)+148)
	out = append(out, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":"...)
	out = wire.AppendJSONString(out, text)
	if thought {
		out = append(out, ",\"thought\":true"...)
	}
	out = append(out, "}],\"role\":\"model\"},\"index\":"...)
	out = strconv.AppendInt(out, int64(t.candidateIndex), 10)
	out = append(out, "}],\"modelVersion\":"...)
	out = append(out, t.quotedRoute...)
	out = append(out, ",\"responseId\":"...)
	out = append(out, t.quotedID...)
	out = append(out, "}\n\n"...)
	return t.emit(out)
}

func (t *geminiEmitter) finish(summary *wire.Completion, _ map[int]*streamCall) error {
	completion := *summary
	completion.OutputText = ""
	completion.ReasoningText = ""
	completion.OutputParts = nil
	completion.ToolCalls = t.pendingCalls()
	body := renderGeminiCandidateCompletion(&completion, t.id, t.route, t.candidateIndex, t.showReasoning)
	return t.emit(wire.SSEFrame("", string(body)))
}
