package protocols

import (
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/oif/canonical"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/vendors"
)

const MaxReplayBytes = 256 << 10

type ReplayTurn struct {
	Items        []json.RawMessage `json:"items"`
	VisibleBytes int               `json:"-"`
	Echo         [32]byte          `json:"echo"`
}

type ReasoningReplay interface {
	Seal(ReplayTurn) string
	Drop(string)
	ChatHistory() vendors.ReasoningHistory
}

type assistantTurn struct {
	parts       []wire.OutputPart
	calls       []wire.ToolCall
	items       []json.RawMessage
	private     bool
	unsupported bool
}

func (a *assistantTurn) text(kind wire.OutputKind, text string) {
	if text != "" {
		a.parts = append(a.parts, wire.OutputPart{Kind: kind, Text: text})
	}
}

func (a *assistantTurn) call(id, name, arguments string) {
	a.parts = append(a.parts, wire.OutputPart{Kind: wire.Function, Call: len(a.calls)})
	a.calls = append(a.calls, wire.ToolCall{ID: id, Name: name, Arguments: arguments})
}

func decodeAssistant(c *wire.Completion, family wire.Format, array oif.Value) error {
	var turn assistantTurn
	for i, block := range array.Elements() {
		if err := turn.block(family, block, i); err != nil {
			return err
		}
	}
	c.OutputParts = turn.parts
	c.ToolCalls = turn.calls
	c.OutputText = turn.join(wire.Answer)
	c.ReasoningText = turn.join(wire.Reasoning)
	if turn.private {
		c.ReplayStatus = wire.Replayable
		if turn.unsupported {
			c.ReplayStatus = wire.IncompleteReplay
		}
	}
	return nil
}

func (a assistantTurn) join(kind wire.OutputKind) string {
	var text strings.Builder
	for _, part := range a.parts {
		if part.Kind == kind {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func (a *assistantTurn) block(source wire.Format, v oif.Value, index int) error {
	switch source {
	case wire.Responses:
		a.responseItem(v)
	case wire.Anthropic:
		return a.anthropicBlock(v)
	case wire.Gemini:
		return a.geminiPart(v, index)
	case wire.Bedrock:
		return a.bedrockBlock(v)
	}
	return nil
}

func (a *assistantTurn) responseItem(v oif.Value) {
	switch fieldText(v, "type") {
	case "reasoning":
		a.private = a.private || fieldText(v, "encrypted_content") != ""
		var text strings.Builder
		for _, key := range []string{"summary", "content"} {
			for _, p := range wire.Field(v, key).Elements() {
				text.WriteString(fieldText(p, "text"))
			}
		}
		a.text(wire.Reasoning, text.String())
	case "function_call":
		a.call(fieldText(v, "call_id"), fieldText(v, "name"), fieldText(v, "arguments"))
	case "message", "":
		if fieldText(v, "role") != "assistant" {
			a.unsupported = true
		}
		for _, p := range wire.Field(v, "content").Elements() {
			if fieldText(p, "type") != "output_text" {
				a.unsupported = true
			}
			a.text(wire.Answer, fieldText(p, "text"))
		}
	default:
		a.unsupported = true
	}
}

func (a *assistantTurn) anthropicBlock(v oif.Value) error {
	if v.Kind() != oif.Object {
		return protocolError("invalid message content")
	}
	switch fieldText(v, "type") {
	case "thinking":
		a.text(wire.Reasoning, fieldText(v, "thinking"))
		a.private = a.private || fieldText(v, "signature") != ""
		if fieldText(v, "signature") == "" {
			a.unsupported = true
		}
	case "redacted_thinking":
		a.private = true
		if fieldText(v, "data") == "" {
			a.unsupported = true
		}
	case "text":
		text, ok := wire.FieldString(v, "text")
		if !ok {
			return protocolError("invalid text block")
		}
		a.text(wire.Answer, text)
	case "tool_use":
		id, name := fieldText(v, "id"), fieldText(v, "name")
		if id == "" || name == "" {
			return protocolError("incomplete tool call")
		}
		input := wire.Field(v, "input")
		if input.Kind() != oif.Object {
			return protocolError("invalid tool input")
		}
		a.call(id, name, input.Raw())
	default:
		a.unsupported = true
	}

	return nil
}

func (a *assistantTurn) geminiPart(v oif.Value, index int) error {
	if v.Kind() != oif.Object {
		return protocolError("invalid candidate part")
	}
	signed := fieldText(v, "thoughtSignature") != "" || fieldText(v, "thought_signature") != ""
	a.private = a.private || signed
	if text := wire.Field(v, "text"); wire.Present(text) {
		value, ok := text.Chars()
		if !ok {
			return protocolError("invalid candidate text")
		}
		if wire.Field(v, "thought").Raw() == "true" {
			a.text(wire.Reasoning, value)
		} else {
			a.text(wire.Answer, value)
		}
	}
	fc := wire.Field(v, "functionCall")
	if !wire.Present(fc) {
		if !signed && !wire.Present(wire.Field(v, "text")) {
			a.unsupported = true
		}
		return nil
	}
	if fc.Kind() != oif.Object {
		return protocolError("invalid function call")
	}
	name, id := fieldText(fc, "name"), fieldText(fc, "id")
	if name == "" {
		return protocolError("function call has no name")
	}
	if wire.Present(wire.Field(fc, "partialArgs")) || wire.Present(wire.Field(fc, "willContinue")) {
		return protocolError("partial function arguments are unsupported")
	}
	if id == "" {
		id = "call_" + strconv.Itoa(index)
	}
	args := "{}"
	if arg := wire.Field(fc, "args"); wire.Present(arg) {
		if arg.Kind() != oif.Object {
			return protocolError("invalid function arguments")
		}
		args = arg.Raw()
	}
	a.call(id, name, args)
	return nil
}

func (a *assistantTurn) bedrockBlock(v oif.Value) error {
	if v.Kind() != oif.Object {
		return protocolError("invalid Converse content")
	}
	a.text(wire.Answer, fieldText(v, "text"))
	if state := wire.Field(v, "reasoningContent"); state.Kind() == oif.Object {
		reason := wire.Field(state, "reasoningText")
		a.text(wire.Reasoning, fieldText(reason, "text"))
		a.private = a.private || fieldText(reason, "signature") != "" || fieldText(state, "redactedContent") != ""
	}
	if call := wire.Field(v, "toolUse"); wire.Present(call) {
		if call.Kind() != oif.Object {
			return protocolError("invalid Converse tool call")
		}
		id, name := fieldText(call, "toolUseId"), fieldText(call, "name")
		if id == "" || name == "" {
			return protocolError("invalid Converse tool call")
		}
		input := wire.Field(call, "input")
		if input.Kind() != oif.Object {
			return protocolError("invalid Converse tool input")
		}
		a.call(id, name, input.Raw())
	}
	return nil
}

func fieldText(v oif.Value, key string) string { return wire.StringValue(wire.Field(v, key)) }

func (a *assistantTurn) chat(message oif.Value, profile vendors.ReasoningHistory) {
	a.text(wire.Reasoning, wire.ChatReasoningText(message))
	content := wire.Field(message, "content")
	a.text(wire.Answer, wire.StringValue(content))
	for _, part := range content.Elements() {
		a.text(wire.Answer, fieldText(part, "text"))
	}
	for _, call := range wire.Field(message, "tool_calls").Elements() {
		fn := wire.Field(call, "function")
		a.call(fieldText(call, "id"), fieldText(fn, "name"), fieldText(fn, "arguments"))
	}
	a.chatState(message, profile)
}

func (a *assistantTurn) chatState(message oif.Value, profile vendors.ReasoningHistory) {
	state := Object{}
	switch profile {
	case vendors.EncryptedReasoning:
		if encrypted := fieldText(message, "encrypted_content"); encrypted != "" {
			state["encrypted_content"] = raw(encrypted)
		}
		fallthrough
	case vendors.ReasoningContent:
		if reasoning := fieldText(message, "reasoning_content"); reasoning != "" {
			state["reasoning_content"] = raw(reasoning)
		}
	case vendors.ReasoningDetails:
		if details := wire.Field(message, "reasoning_details"); details.Kind() == oif.Array && details.Len() > 0 {
			state["reasoning_details"] = details.Bytes()
		}
	}
	if len(state) > 0 {
		a.items = []json.RawMessage{raw(state)}
		a.private = true
	}
}

func (a assistantTurn) echo(client wire.Format, display string) [32]byte {
	type piece struct {
		Text string
		ID   string
		Name string
		Args string
	}
	var parts, calls []piece
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			parts = append(parts, piece{Text: text.String()})
			text.Reset()
		}
	}
	for _, part := range a.parts {
		switch part.Kind {
		case wire.Answer:
			text.WriteString(part.Text)
		case wire.Function:
			call := a.calls[part.Call]
			args := call.Arguments
			if doc, err := oif.ParseJSONString(args, oif.Limits{}); err == nil {
				args = string(canonical.Encode(doc.Root()))
			}
			p := piece{ID: call.ID, Name: call.Name, Args: args}
			if client == wire.Chat {
				calls = append(calls, p)
				continue
			}
			flush()
			parts = append(parts, p)
		}
	}
	flush()
	return sha256.Sum256(raw(struct {
		Parts   []piece
		Display string
	}{append(parts, calls...), display}))
}

func (a assistantTurn) project(c *wire.Completion, client wire.Format, replay ReasoningReplay, show bool) {
	if !a.unsupported && len(a.parts) > 0 && len(a.calls) == len(c.ToolCalls) {
		c.OutputParts = a.parts
	}
	if replay == nil || !a.private {
		return
	}
	if a.unsupported || len(a.items) == 0 || c.Refusal != "" || c.FinishReason == "length" || c.FinishReason == "content_filter" {
		replay.Drop("incomplete")
		return
	}
	visible := 0
	for _, part := range a.parts {
		visible += len(part.Text)
	}
	for _, call := range a.calls {
		visible += len(call.Name) + len(call.ID) + len(call.Arguments)
	}
	display := ""
	if show {
		display = a.join(wire.Reasoning)
	}
	c.ReasoningState = replay.Seal(ReplayTurn{Items: a.items, Echo: a.echo(client, display), VisibleBytes: visible})
}

func projectTurn(c *wire.Completion, source, client wire.Format, root oif.Value, replay ReasoningReplay, show bool) {
	var array oif.Value
	switch source {
	case wire.Responses:
		array = wire.Field(root, "output")
	case wire.Anthropic:
		array = wire.Field(root, "content")
	case wire.Gemini:
		array = wire.Field(wire.Field(root, "content"), "parts")
	case wire.Bedrock:
		array = wire.Field(wire.Field(wire.Field(root, "output"), "message"), "content")
	case wire.Chat:
		if replay != nil {
			var turn assistantTurn
			turn.chat(wire.Field(root, "message"), replay.ChatHistory())
			turn.project(c, client, replay, show)
		}
		return
	default:
		return
	}
	turn := assistantTurn{parts: c.OutputParts, calls: c.ToolCalls, private: c.ReplayStatus != wire.NoReplay, unsupported: c.ReplayStatus == wire.IncompleteReplay}
	if source == wire.Responses {
		turn = assistantTurn{}
		for _, block := range array.Elements() {
			turn.responseItem(block)
		}
	}
	if turn.private && replay != nil {
		if len(array.Raw()) > MaxReplayBytes {
			replay.Drop("oversize")
			replay = nil
		} else {
			for _, block := range array.Elements() {
				turn.items = append(turn.items, block.Bytes())
			}
		}
	}
	turn.project(c, client, replay, show)
}

func observeTransformations(root oif.Value, replay ReasoningReplay) {
	if replay == nil {
		return
	}
	for _, t := range wire.Field(root, "input_transformations").Elements() {
		kind := fieldText(t, "type")
		if kind == "reasoning" && fieldText(t, "action") == "removed" || kind == "thinking_dropped" {
			replay.Drop("provider_removed")
			return
		}
	}
}
