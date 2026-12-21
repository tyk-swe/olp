package protocols

import (
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
	"slices"
	"strings"
)

type outputChannel struct {
	index int
	kind  wire.OutputKind
	text  strings.Builder
}

func (t *streamBlocks) channel(kind wire.OutputKind) (*outputChannel, bool) {
	if n := len(t.channels); n > 0 {
		last := t.channels[n-1]
		if last.kind == kind && last.index == t.nextBlock-1 {
			return last, true
		}
	}
	c := &outputChannel{index: t.nextBlock, kind: kind}
	t.channels = append(t.channels, c)
	t.nextBlock++
	return c, false
}

func (t *streamBlocks) firstReasoning() *outputChannel {
	for _, c := range t.channels {
		if c.kind == wire.Reasoning {
			return c
		}
	}
	return nil
}

func (t *anthropicEmitter) reasoningDelta(text string) error {
	channel, opened := t.channel(wire.Reasoning)
	if !opened {
		if err := t.stopPrevious(channel.index); err != nil {
			return err
		}
		if err := t.send("content_block_start", Object{"type": raw("content_block_start"), "index": raw(channel.index), "content_block": raw(thinkingBlock("", ""))}); err != nil {
			return err
		}
	}
	if text == "" {
		return nil
	}
	return t.emitAnthropicDelta(channel.index, "thinking", "thinking_delta", text)
}

func (t *anthropicEmitter) completeThinking(state string) error {
	if state == "" {
		return nil
	}
	if err := t.reasoningDelta(""); err != nil {
		return err
	}
	return t.emitAnthropicDelta(t.nextBlock-1, "signature", "signature_delta", state)
}

func (t *responsesEmitter) reasoningDelta(text string) error {
	c, opened := t.channel(wire.Reasoning)
	id := indexedID("rs_", t.id, c.index)
	if !opened {
		if err := t.send("response.output_item.added", Object{"type": raw("response.output_item.added"), "output_index": raw(c.index), "sequence_number": raw(t.nextSequence()), "item": raw(reasoningItem(id, "", ""))}); err != nil {
			return err
		}
		if text != "" {
			if err := t.summaryEvent("response.reasoning_summary_part.added", id, c.index, Object{"type": raw("summary_text"), "text": raw("")}); err != nil {
				return err
			}
		}
	}
	if text == "" {
		return nil
	}
	c.text.WriteString(text)
	return t.emitResponsesDelta("response.reasoning_summary_text.delta", "\"summary_index\":0,", id, c.index, text)
}

func (t *responsesEmitter) summaryEvent(kind, id string, index int, value Object) error {
	return t.send(kind, Object{"type": raw(kind), "item_id": raw(id), "sequence_number": raw(t.nextSequence()), "output_index": raw(index), "summary_index": raw(0), "part": raw(value)})
}

func (t *responsesEmitter) finishChannels(state string) ([]Object, error) {
	if state != "" && t.firstReasoning() == nil {
		if err := t.reasoningDelta(""); err != nil {
			return nil, err
		}
	}
	output := make([]Object, t.nextBlock)
	for _, c := range t.channels {
		index, text := c.index, c.text.String()
		if c.kind == wire.Reasoning {
			id := indexedID("rs_", t.id, index)
			if text != "" {
				if err := t.send("response.reasoning_summary_text.done", Object{"type": raw("response.reasoning_summary_text.done"), "item_id": raw(id), "sequence_number": raw(t.nextSequence()), "output_index": raw(index), "summary_index": raw(0), "text": raw(text)}); err != nil {
					return nil, err
				}
				if err := t.summaryEvent("response.reasoning_summary_part.done", id, index, Object{"type": raw("summary_text"), "text": raw(text)}); err != nil {
					return nil, err
				}
			}
			output[index] = reasoningItem(id, text, state)
			state = ""
			continue
		}
		id := indexedID("msg_", t.id, index)
		part := renderRespTextPart{Type: "output_text", Text: text}
		if err := t.send("response.output_text.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.output_text.done"), "item_id": raw(id), "output_index": raw(index), "content_index": raw(0), "logprobs": raw(part.Logprobs), "text": raw(text)}); err != nil {
			return nil, err
		}
		if err := t.send("response.content_part.done", Object{"sequence_number": raw(t.nextSequence()), "type": raw("response.content_part.done"), "item_id": raw(id), "output_index": raw(index), "content_index": raw(0), "part": raw(part)}); err != nil {
			return nil, err
		}
		output[index] = Object{"id": raw(id), "type": raw("message"), "role": raw("assistant"), "status": raw("completed"), "content": raw([]renderRespTextPart{part})}
	}
	return output, nil
}

func ReasoningVisibility(target wire.Format, caller *wire.Request) bool {
	switch target {
	case wire.Chat, wire.Responses, wire.Anthropic, wire.Gemini, wire.GeminiStream:
	default:
		return false
	}
	if caller == nil || caller.Family != target {
		return true
	}
	doc := caller.OIF().Document()
	switch target {
	case wire.Chat:
		return wire.StringValue(wire.Field(doc.Root(), "reasoning_effort")) != "none"
	case wire.Responses:
		reasoning, _ := doc.Lookup("/reasoning")
		return wire.StringValue(wire.Field(reasoning, "effort")) != "none"
	case wire.Anthropic:
		thinking, _ := doc.Lookup("/thinking")
		return wire.StringValue(wire.Field(thinking, "type")) != "disabled" && wire.StringValue(wire.Field(thinking, "display")) != "omitted"
	default:
		thinking, _ := doc.Lookup("/generationConfig/thinkingConfig")
		budget, set := wire.Count(wire.Field(thinking, "thinkingBudget"))
		return wire.Field(thinking, "includeThoughts").Raw() != "false" && (!set || budget != 0 || wire.Present(wire.Field(thinking, "thinkingLevel")))
	}
}

func HasReplayOutput(family wire.Format, root oif.Value, vendor string) bool {
	switch family {
	case wire.Chat:
		for _, choice := range wire.Field(root, "choices").Elements() {
			for _, key := range []string{"message", "delta"} {
				v := wire.Field(choice, key)
				if wire.Present(wire.Field(v, "encrypted_content")) || wire.Present(wire.Field(v, "reasoning_details")) || vendors.ChatReasoning(vendor) != vendors.NoReasoningHistory && wire.Present(wire.Field(v, "reasoning_content")) {
					return true
				}
			}
		}
	case wire.Responses:
		if wire.Present(wire.Field(wire.Field(root, "item"), "encrypted_content")) {
			return true
		}
		for _, v := range []oif.Value{root, wire.Field(root, "response")} {
			for _, item := range wire.Field(v, "output").Elements() {
				if wire.Present(wire.Field(item, "encrypted_content")) {
					return true
				}
			}
		}
	case wire.Anthropic:
		if wire.Present(wire.Field(wire.Field(root, "delta"), "signature")) {
			return true
		}
		signed := func(b oif.Value) bool {
			return fieldText(b, "type") == "redacted_thinking" || wire.Present(wire.Field(b, "signature"))
		}
		return signed(wire.Field(root, "content_block")) || slices.ContainsFunc(wire.Field(root, "content").Elements(), signed)
	case wire.Gemini:
		for _, candidate := range wire.Field(root, "candidates").Elements() {
			for _, part := range wire.Field(wire.Field(candidate, "content"), "parts").Elements() {
				if wire.Present(wire.Field(part, "thoughtSignature")) || wire.Present(wire.Field(part, "thought_signature")) {
					return true
				}
			}
		}
	case wire.Bedrock:
		signed := func(b oif.Value) bool { return wire.Present(wire.Field(b, "reasoningContent")) }
		message := wire.Field(wire.Field(root, "output"), "message")
		return signed(wire.Field(root, "delta")) || slices.ContainsFunc(wire.Field(message, "content").Elements(), signed)
	}
	return false
}
