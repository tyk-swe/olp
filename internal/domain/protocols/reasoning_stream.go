package protocols

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

type turnStream struct {
	replay             ReasoningReplay
	display            strings.Builder
	blocks             map[int]*turnBlock
	size               int
	overflow, hasState bool
}

type turnBlock struct {
	item                  json.RawMessage
	kind, id, name        string
	verification          strings.Builder
	text, signature, args strings.Builder
	redacted              bytes.Buffer
}

func newTurnStream(replay ReasoningReplay, aggregate bool) *turnStream {
	if replay == nil && !aggregate {
		return nil
	}
	return &turnStream{replay: replay, blocks: map[int]*turnBlock{}}
}

func (s *turnStream) get(index int) *turnBlock {
	if b := s.blocks[index]; b != nil {
		return b
	}
	b := &turnBlock{}
	s.blocks[index] = b
	s.size += 128
	return b
}

func (s *turnStream) grow(n int) bool {
	s.size += n
	if s.size <= MaxReplayBytes {
		return true
	}
	s.overflow = true
	s.blocks = nil
	return false
}

func (s *turnStream) event(source wire.Format, root oif.Value, event string) {
	if s == nil {
		return
	}
	if source == wire.Responses {
		response := wire.Field(root, "response")
		observeTransformations(response, s.replay)
		switch fieldText(root, "type") {
		case "response.output_item.done":
			index, _ := wire.Position(wire.Field(root, "output_index"))
			s.responseItem(index, wire.Field(root, "item"))
		case "response.completed", "response.incomplete", "response.cancelled":
			for index, item := range wire.Field(response, "output").Elements() {
				s.responseItem(index, item)
			}
		}
		return
	}
	if source == wire.Anthropic {
		observeTransformations(wire.Field(root, "message"), s.replay)
		observeTransformations(root, s.replay)
		s.anthropic(root)
	}
	if source == wire.Bedrock {
		s.bedrock(root, event)
	}
}

func (s *turnStream) responseItem(index int, item oif.Value) {
	s.hasState = s.hasState || fieldText(item, "encrypted_content") != ""
	if s.overflow {
		return
	}
	b := s.get(index)
	if b.kind == "encrypted" {
		return
	}
	if fieldText(item, "encrypted_content") != "" {
		b.kind = "encrypted"
	}
	if s.grow(len(item.Raw()) - len(b.item)) {
		b.item = item.Bytes()
	}
}

func (s *turnStream) anthropic(root oif.Value) {
	index, ok := wire.Position(wire.Field(root, "index"))
	if !ok {
		return
	}
	switch fieldText(root, "type") {
	case "content_block_start":
		v := wire.Field(root, "content_block")
		kind := fieldText(v, "type")
		s.hasState = s.hasState || kind == "redacted_thinking" || fieldText(v, "signature") != ""
		if !s.grow(len(v.Raw())) {
			return
		}
		b := s.get(index)
		b.kind = strings.Clone(kind)
		b.item = v.Bytes()
		b.text.WriteString(fieldText(v, "text"))
		b.text.WriteString(fieldText(v, "thinking"))
		b.signature.WriteString(fieldText(v, "signature"))
	case "content_block_delta":
		d := wire.Field(root, "delta")
		s.hasState = s.hasState || fieldText(d, "signature") != ""
		if s.overflow {
			return
		}
		b := s.get(index)
		switch fieldText(d, "type") {
		case "thinking_delta":
			s.append(&b.text, fieldText(d, "thinking"))
		case "signature_delta":
			s.append(&b.signature, fieldText(d, "signature"))
		case "text_delta":
			s.append(&b.text, fieldText(d, "text"))
		case "input_json_delta":
			s.append(&b.args, fieldText(d, "partial_json"))
		}
	}
}

func (s *turnStream) append(b *strings.Builder, text string) {
	if s.grow(len(text)) {
		b.WriteString(text)
	}
}

func (s *turnStream) bedrock(root oif.Value, event string) {
	index, ok := wire.Position(wire.Field(root, "contentBlockIndex"))
	if !ok {
		return
	}
	delta := wire.Field(root, "delta")
	reason := wire.Field(delta, "reasoningContent")
	s.hasState = s.hasState || fieldText(reason, "signature") != "" || fieldText(reason, "redactedContent") != ""
	if s.overflow {
		return
	}
	b := s.get(index)
	switch event {
	case "contentBlockStart":
		call := wire.Field(wire.Field(root, "start"), "toolUse")
		if wire.Present(call) && s.grow(len(call.Raw())) {
			b.kind = "toolUse"
			b.id = strings.Clone(fieldText(call, "toolUseId"))
			b.name = strings.Clone(fieldText(call, "name"))
		}
	case "contentBlockDelta":
		switch {
		case wire.Present(reason):
			b.kind = "reasoningContent"
			s.append(&b.text, fieldText(reason, "text"))
			s.append(&b.signature, fieldText(reason, "signature"))
			if blob := fieldText(reason, "redactedContent"); blob != "" && s.grow(len(blob)) {
				data, err := base64.StdEncoding.DecodeString(blob)
				if err != nil {
					b.kind = "invalid"
					return
				}
				b.redacted.Write(data)
			}
		case wire.Present(wire.Field(delta, "text")):
			b.kind = "text"
			s.append(&b.text, fieldText(delta, "text"))
		case wire.Present(wire.Field(delta, "toolUse")):
			s.append(&b.args, fieldText(wire.Field(delta, "toolUse"), "input"))
		}
	}
}

func (s *turnStream) gemini(part oif.Value) {
	if s == nil {
		return
	}
	s.hasState = s.hasState || fieldText(part, "thoughtSignature") != "" || fieldText(part, "thought_signature") != ""
	if s.grow(len(part.Raw())) {
		s.get(len(s.blocks)).item = part.Bytes()
	}
}

func (s *turnStream) chat(delta oif.Value, display string) {
	if s == nil || s.replay == nil || s.replay.ChatHistory() == vendors.NoReasoningHistory {
		return
	}
	value := fieldText(delta, "reasoning_content")
	encrypted := fieldText(delta, "encrypted_content")
	details := wire.Field(delta, "reasoning_details")
	s.hasState = s.hasState || value != "" || encrypted != "" || details.Len() > 0
	if !s.grow(len(display) + len(value) + len(encrypted) + len(details.Raw())) {
		return
	}
	s.display.WriteString(display)
	main := s.get(-1)
	main.text.WriteString(value)
	main.signature.WriteString(encrypted)
	for i, v := range details.Elements() {
		index, ok := wire.Position(wire.Field(v, "index"))
		if !ok {
			index = i
		}
		d := s.get(index)
		if d.item == nil {
			d.item = v.Bytes()
		}
		d.text.WriteString(fieldText(v, "text"))
		d.args.WriteString(fieldText(v, "summary"))
		d.signature.WriteString(fieldText(v, "data"))
		d.verification.WriteString(fieldText(v, "signature"))
	}
}

func (b *turnBlock) native(source wire.Format) json.RawMessage {
	if source == wire.Anthropic {
		f, err := object(b.item)
		if err != nil {
			return nil
		}
		switch b.kind {
		case "thinking":
			f["thinking"] = raw(b.text.String())
			f["signature"] = raw(b.signature.String())
		case "text":
			f["text"] = raw(b.text.String())
		case "tool_use":
			if b.args.Len() > 0 {
				f["input"] = json.RawMessage(b.args.String())
			} else if !present(f["input"]) {
				f["input"] = json.RawMessage("{}")
			}
		}
		return raw(f)
	}
	if source == wire.Bedrock {
		switch b.kind {
		case "reasoningContent":
			state := Object{"reasoningText": raw(Object{"text": raw(b.text.String()), "signature": raw(b.signature.String())})}
			if b.redacted.Len() > 0 {
				state = Object{"redactedContent": raw(b.redacted.Bytes())}
			}
			return raw(Object{"reasoningContent": raw(state)})
		case "toolUse":
			args := b.args.String()
			if args == "" {
				args = "{}"
			}
			return raw(bedrockToolUsePart{ToolUse: bedrockToolUse{ToolUseID: b.id, Name: b.name, Input: json.RawMessage(args)}})
		case "text":
			return raw(bedrockTextPart{Text: b.text.String()})
		}
		return nil
	}
	return b.item
}

func (s *turnStream) chatTurn(c *wire.Completion) assistantTurn {
	state := Object{}
	var details []Object
	for _, i := range slices.Sorted(maps.Keys(s.blocks)) {
		b := s.blocks[i]
		if i == -1 {
			if b.text.Len() > 0 {
				state["reasoning_content"] = raw(b.text.String())
			}
			if b.signature.Len() > 0 {
				state["encrypted_content"] = raw(b.signature.String())
			}
			continue
		}
		d, _ := object(b.item)
		if d == nil {
			continue
		}
		if b.text.Len() > 0 {
			d["text"] = raw(b.text.String())
		}
		if b.args.Len() > 0 {
			d["summary"] = raw(b.args.String())
		}
		if b.signature.Len() > 0 {
			d["data"] = raw(b.signature.String())
		}
		if b.verification.Len() > 0 {
			d["signature"] = raw(b.verification.String())
		}
		details = append(details, d)
	}
	if len(details) > 0 {
		state["reasoning_details"] = raw(details)
	}
	doc, _ := oif.ParseJSON(raw(state), oif.Limits{})
	var turn assistantTurn
	turn.chatState(doc.Root(), s.replay.ChatHistory())
	turn.text(wire.Reasoning, s.display.String())
	turn.text(wire.Answer, c.OutputText)
	for _, call := range c.ToolCalls {
		turn.call(call.ID, call.Name, call.Arguments)
	}
	return turn
}

func (s *turnStream) project(c *wire.Completion, source, client wire.Format, show bool) {
	if s == nil {
		return
	}
	if s.overflow {
		if s.hasState && s.replay != nil {
			s.replay.Drop("oversize")
		}
		return
	}
	if source == wire.Chat {
		if s.replay != nil && s.hasState {
			s.chatTurn(c).project(c, client, s.replay, show)
		}
		return
	}
	var turn assistantTurn
	for _, index := range slices.Sorted(maps.Keys(s.blocks)) {
		item := s.blocks[index].native(source)
		doc, err := oif.ParseJSON(item, oif.Limits{})
		if err != nil {
			turn.unsupported = true
			continue
		}
		if err := turn.block(source, doc.Root(), index); err != nil {
			turn.unsupported = true
		}
		turn.items = append(turn.items, item)
	}
	if len(turn.calls) != len(c.ToolCalls) || c.OutputText != "" && turn.join(wire.Answer) != c.OutputText || c.ReasoningText != "" && turn.join(wire.Reasoning) != c.ReasoningText {
		turn.unsupported = true
	}
	turn.project(c, client, s.replay, show)
}
