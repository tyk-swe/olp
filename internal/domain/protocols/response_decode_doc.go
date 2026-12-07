package protocols

import (
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/gemini"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func hasMultipleCandidates(encodedWire wire.Format, root oif.Value) bool {
	if root.Kind() != oif.Object {
		return true
	}
	v, ok := root.Lookup(candidateField(encodedWire))
	return ok && v.Kind() == oif.Array && v.Len() >= 2
}

func decodeAnthropicDoc(doc oif.Document, route string, target wire.Format) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("message is not an object")
	}
	typ := wire.StringValue(wire.Field(root, "type"))
	if typ == "error" {
		if upstream := openai.ParseErrorBody(doc.Bytes()); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	if typ != "message" || wire.StringValue(wire.Field(root, "role")) != "assistant" {
		return nil, protocolError("invalid Anthropic message")
	}
	reason := wire.StringValue(wire.Field(root, "stop_reason"))
	if reason == "" {
		return nil, protocolError("message has no stop reason")
	}
	c := &wire.Completion{
		UpstreamID:    wire.StringValue(wire.Field(root, "id")),
		ProviderModel: wire.StringValue(wire.Field(root, "model")),
		FinishReason:  anthropicFinish(reason),
	}
	if err := anthropicContentValue(c, wire.Field(root, "content")); err != nil {
		return nil, err
	}
	var err error
	c.Usage, err = anthropicUsageValue(wire.Field(root, "usage"))
	if err != nil {
		return nil, err
	}
	if target == wire.Anthropic || target.Operation() != "generation" {
		c.Body = wire.SortedJSON(doc.Raw(), root, "model", wire.QuoteJSON(route), true, "")
	}
	return c, nil
}

func anthropicContentValue(c *wire.Completion, content oif.Value) error {
	if content.Kind() != oif.Array {
		return protocolError("message content is not an array")
	}
	var textBuf, reasoningBuf strings.Builder
	for i := range content.Len() {
		p := content.Elem(i)
		if p.Kind() != oif.Object {
			return protocolError("invalid message content")
		}
		switch wire.StringValue(wire.Field(p, "type")) {
		case "text":
			text, ok := wire.Field(p, "text").Chars()
			if !ok {
				return protocolError("invalid text block")
			}
			textBuf.WriteString(text)
		case "thinking":
			reasoningBuf.WriteString(wire.StringValue(wire.Field(p, "thinking")))
		case "tool_use":
			id := wire.StringValue(wire.Field(p, "id"))
			name := wire.StringValue(wire.Field(p, "name"))
			if id == "" || name == "" {
				return protocolError("incomplete tool call")
			}
			input := wire.Field(p, "input")
			if input.Kind() != oif.Object {
				return protocolError("invalid tool input")
			}
			c.ToolCalls = append(c.ToolCalls, wire.ToolCall{ID: id, Name: name, Arguments: input.Raw()})
		}
	}
	c.OutputText = textBuf.String()
	c.ReasoningText = reasoningBuf.String()
	return nil
}

func anthropicUsageValue(usageVal oif.Value) (*wire.Usage, error) {
	if !wire.Present(usageVal) {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	var st anthropicUsageState
	st.applyUsage(usageVal, false, false)
	return st.usage()
}

func decodeGeminiDoc(doc oif.Document, route string, target wire.Format, partial bool) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("generation is not an object")
	}
	if wire.Present(wire.Field(root, "error")) {
		if upstream := openai.ParseErrorBody(doc.Bytes()); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	candidates := wire.Field(root, "candidates")
	candLen := 0
	if candidates.Kind() == oif.Array {
		candLen = candidates.Len()
	}
	hasPromptFeedback := wire.Present(wire.Field(root, "promptFeedback"))
	if candLen == 0 && !hasPromptFeedback && !partial {
		return nil, protocolError("generation has no candidates")
	}
	c := &wire.Completion{
		UpstreamID:    wire.StringValue(wire.Field(root, "responseId")),
		ProviderModel: wire.StringValue(wire.Field(root, "modelVersion")),
	}
	var seen map[int64]bool
	if candLen > 1 {
		seen = make(map[int64]bool, candLen)
	}
	for i := range candLen {
		dest := c
		if i > 0 {
			dest = &wire.Completion{}
		}
		if err := decodeGeminiCandidateValue(candidates.Elem(i), i, partial, seen, dest); err != nil {
			return nil, err
		}
	}
	if candLen == 0 && hasPromptFeedback {
		c.FinishReason = "content_filter"
	}
	var err error
	c.Usage, err = geminiUsageValue(wire.Field(root, "usageMetadata"))
	if err != nil {
		return nil, err
	}
	if !partial && c.Usage != nil {
		queries, err := geminiGroundingQueriesValue(candidates)
		if err != nil {
			return nil, err
		}
		c.Usage.ToolCalls = gemini.SearchToolCalls(queries)
	}
	if target == wire.Gemini || target == wire.GeminiStream || target.Operation() != "generation" {
		_, hasModel := root.Lookup("modelVersion")
		if hasModel {
			c.Body = wire.SortedJSON(doc.Raw(), root, "modelVersion", wire.QuoteJSON(route), false, "")
		} else {
			c.Body = wire.SortedJSON(doc.Raw(), root, "", "", false, "")
		}
	}
	return c, nil
}

func decodeGeminiCandidateValue(candidate oif.Value, i int, partial bool, seen map[int64]bool, c *wire.Completion) error {
	if candidate.Kind() != oif.Object {
		return protocolError("invalid candidate")
	}
	idxVal := wire.Field(candidate, "index")
	idx, ok := wire.Count(idxVal)
	if !ok {
		if wire.Present(idxVal) {
			return protocolError("invalid candidate index")
		}
		idx = int64(i)
	}
	if seen != nil {
		if seen[idx] {
			return protocolError("duplicate candidate index")
		}
		seen[idx] = true
	}
	reason := wire.StringValue(wire.Field(candidate, "finishReason"))
	if !partial && reason == "" {
		return protocolError("candidate has no finish reason")
	}
	content := wire.Field(candidate, "content")
	if wire.Present(content) {
		if content.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		parts := wire.Field(content, "parts")
		if parts.Kind() == oif.Array {
			var textBuf, reasoningBuf strings.Builder
			for j := range parts.Len() {
				if err := decodeGeminiCandidatePartValue(parts.Elem(j), j, &textBuf, &reasoningBuf, c); err != nil {
					return err
				}
			}
			c.OutputText += textBuf.String()
			c.ReasoningText += reasoningBuf.String()
		}
	}
	if reason != "" {
		c.FinishReason = geminiFinish(reason)
		if c.FinishReason == "stop" && len(c.ToolCalls) > 0 {
			c.FinishReason = "tool_calls"
		}
	}
	return nil
}

func decodeGeminiCandidatePartValue(p oif.Value, j int, textBuf, reasoningBuf *strings.Builder, c *wire.Completion) error {
	if p.Kind() != oif.Object {
		return protocolError("invalid candidate part")
	}
	if textVal := wire.Field(p, "text"); wire.Present(textVal) {
		text, ok := textVal.Chars()
		if !ok {
			return protocolError("invalid candidate text")
		}
		if wire.Field(p, "thought").Raw() == "true" {
			reasoningBuf.WriteString(text)
		} else {
			textBuf.WriteString(text)
		}
	}
	if call := wire.Field(p, "functionCall"); wire.Present(call) {
		if call.Kind() != oif.Object {
			return protocolError("invalid function call")
		}
		id := wire.StringValue(wire.Field(call, "id"))
		if id == "" {
			id = "call_" + strconv.Itoa(j)
		}
		name := wire.StringValue(wire.Field(call, "name"))
		if name == "" {
			return protocolError("function call has no name")
		}
		if wire.Present(wire.Field(call, "partialArgs")) || wire.Present(wire.Field(call, "willContinue")) {
			return protocolError("partial function arguments are unsupported")
		}
		args := wire.Field(call, "args")
		argsRaw := "{}"
		if wire.Present(args) {
			if args.Kind() != oif.Object {
				return protocolError("invalid function arguments")
			}
			argsRaw = args.Raw()
		}
		c.ToolCalls = append(c.ToolCalls, wire.ToolCall{ID: id, Name: name, Arguments: argsRaw})
	}
	return nil
}

func decodeBedrockDoc(doc oif.Document, route string) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("invalid Converse result")
	}
	output := wire.Field(root, "output")
	if output.Kind() != oif.Object {
		return nil, protocolError("missing Converse output")
	}
	message := wire.Field(output, "message")
	if message.Kind() != oif.Object || wire.StringValue(wire.Field(message, "role")) != "assistant" {
		return nil, protocolError("invalid Converse message")
	}
	stopReason := wire.StringValue(wire.Field(root, "stopReason"))
	if stopReason == "" {
		return nil, protocolError("missing Converse stop reason")
	}
	c := &wire.Completion{ProviderModel: route, FinishReason: bedrockFinish(stopReason)}
	content := wire.Field(message, "content")
	if content.Kind() == oif.Array {
		var textBuf, reasoningBuf strings.Builder
		for i := range content.Len() {
			part := content.Elem(i)
			if part.Kind() != oif.Object {
				return nil, protocolError("invalid Converse content")
			}
			textBuf.WriteString(wire.StringValue(wire.Field(part, "text")))
			if reasoning := wire.Field(part, "reasoningContent"); reasoning.Kind() == oif.Object {
				if text := wire.Field(reasoning, "reasoningText"); text.Kind() == oif.Object {
					reasoningBuf.WriteString(wire.StringValue(wire.Field(text, "text")))
				}
			}
			if call := wire.Field(part, "toolUse"); wire.Present(call) {
				if call.Kind() != oif.Object {
					return nil, protocolError("invalid Converse tool call")
				}
				id := wire.StringValue(wire.Field(call, "toolUseId"))
				name := wire.StringValue(wire.Field(call, "name"))
				if id == "" || name == "" {
					return nil, protocolError("invalid Converse tool call")
				}
				input := wire.Field(call, "input")
				if input.Kind() != oif.Object {
					return nil, protocolError("invalid Converse tool input")
				}
				c.ToolCalls = append(c.ToolCalls, wire.ToolCall{ID: id, Name: name, Arguments: input.Raw()})
			}
		}
		c.OutputText = textBuf.String()
		c.ReasoningText = reasoningBuf.String()
	}
	var err error
	c.Usage, err = bedrockUsageValue(wire.Field(root, "usage"))
	return c, err
}
