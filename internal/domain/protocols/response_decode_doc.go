package protocols

import (
	"math"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/geminilifecycle"
	"github.com/tyk-swe/olp/internal/domain/oif"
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
	typ := valueStr(field(root, "type"))
	if typ == "error" {
		if upstream := openai.ParseErrorBody(doc.Bytes()); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	if typ != "message" || valueStr(field(root, "role")) != "assistant" {
		return nil, protocolError("invalid Anthropic message")
	}
	reason := valueStr(field(root, "stop_reason"))
	if reason == "" {
		return nil, protocolError("message has no stop reason")
	}
	c := &wire.Completion{
		UpstreamID:    valueStr(field(root, "id")),
		ProviderModel: valueStr(field(root, "model")),
		FinishReason:  anthropicFinish(reason),
	}
	if err := anthropicContentValue(c, field(root, "content")); err != nil {
		return nil, err
	}
	var err error
	c.Usage, err = anthropicUsageValue(field(root, "usage"))
	if err != nil {
		return nil, err
	}
	if target == wire.Anthropic || target.Operation() != "generation" {
		c.Body = spliceFieldBody(doc.Raw(), root, "model", quoteJSONString(route), true)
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
		switch valueStr(field(p, "type")) {
		case "text":
			text, ok := field(p, "text").Chars()
			if !ok {
				return protocolError("invalid text block")
			}
			textBuf.WriteString(text)
		case "thinking":
			reasoningBuf.WriteString(valueStr(field(p, "thinking")))
		case "tool_use":
			id := valueStr(field(p, "id"))
			name := valueStr(field(p, "name"))
			if id == "" || name == "" {
				return protocolError("incomplete tool call")
			}
			input := field(p, "input")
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
	if !presentValue(usageVal) {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	for _, k := range [...]string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"} {
		if v := field(usageVal, k); presentValue(v) {
			if _, ok := valueCount(v); !ok {
				return nil, protocolError("invalid usage count")
			}
		}
	}
	i, hasIn := valueCount(field(usageVal, "input_tokens"))
	o, hasOut := valueCount(field(usageVal, "output_tokens"))
	if !hasIn || !hasOut {
		return nil, nil
	}
	if i > math.MaxInt64-o {
		return nil, protocolError("usage count overflow")
	}
	u := &wire.Usage{InputTokens: i, OutputTokens: o, TotalTokens: i + o}
	if n, ok := valueCount(field(usageVal, "cache_read_input_tokens")); ok {
		u.CachedInputTokens = &n
		if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
			return nil, protocolError("usage count overflow")
		}
		u.InputTokens += n
	}
	if err := applyAnthropicUsageExtrasValue(u, usageVal); err != nil {
		return nil, err
	}
	return u, nil
}

func applyAnthropicUsageExtrasValue(u *wire.Usage, usageVal oif.Value) error {
	n, hasCreation := valueCount(field(usageVal, "cache_creation_input_tokens"))
	creation := field(usageVal, "cache_creation")
	if presentValue(creation) {
		if creation.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		detail, hasDetail := int64(0), false
		for _, pair := range [...]struct {
			key  string
			slot **int64
		}{
			{"ephemeral_5m_input_tokens", &u.CacheWrite5MInputTokens},
			{"ephemeral_1h_input_tokens", &u.CacheWrite1HInputTokens},
		} {
			val := field(creation, pair.key)
			if v, ok := valueCount(val); ok {
				if v > math.MaxInt64-detail {
					return protocolError("usage count overflow")
				}
				*pair.slot = &v
				detail += v
				hasDetail = true
			} else if presentValue(val) {
				return protocolError("invalid usage count")
			}
		}
		if hasDetail && !hasCreation {
			return protocolError("cache write detail without total")
		}
		if detail > n {
			return protocolError("cache write detail exceeds total")
		}
	}
	if hasCreation {
		u.CacheWriteInputTokens = &n
	}
	if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
		return protocolError("usage count overflow")
	}
	u.InputTokens += n
	u.TotalTokens = u.InputTokens + u.OutputTokens
	tools := field(usageVal, "server_tool_use")
	if presentValue(tools) {
		if tools.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		for _, pair := range anthropicServerToolKeys {
			val := field(tools, pair.key)
			if v, ok := valueCount(val); ok {
				if v > 0 {
					if u.ToolCalls == nil {
						u.ToolCalls = map[string]int64{}
					}
					u.ToolCalls[pair.name] = v
				}
			} else if presentValue(val) {
				return protocolError("invalid usage count")
			}
		}
	}
	return nil
}

func decodeGeminiDoc(doc oif.Document, route string, target wire.Format, partial bool) (*wire.Completion, error) {
	root := doc.Root()
	if root.Kind() != oif.Object {
		return nil, protocolError("generation is not an object")
	}
	if presentValue(field(root, "error")) {
		if upstream := openai.ParseErrorBody(doc.Bytes()); upstream != nil {
			return nil, upstream
		}
		return nil, protocolError("invalid native error envelope")
	}
	candidates := field(root, "candidates")
	candLen := 0
	if candidates.Kind() == oif.Array {
		candLen = candidates.Len()
	}
	hasPromptFeedback := presentValue(field(root, "promptFeedback"))
	if candLen == 0 && !hasPromptFeedback && !partial {
		return nil, protocolError("generation has no candidates")
	}
	c := &wire.Completion{
		UpstreamID:    valueStr(field(root, "responseId")),
		ProviderModel: valueStr(field(root, "modelVersion")),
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
	c.Usage, err = geminiUsageValue(field(root, "usageMetadata"))
	if err != nil {
		return nil, err
	}
	if !partial && c.Usage != nil {
		queries, err := geminiGroundingQueriesValue(candidates)
		if err != nil {
			return nil, err
		}
		c.Usage.ToolCalls = geminilifecycle.SearchToolCalls(queries)
	}
	if target == wire.Gemini || target == wire.GeminiStream || target.Operation() != "generation" {
		_, hasModel := root.Lookup("modelVersion")
		if hasModel {
			c.Body = spliceFieldBody(doc.Raw(), root, "modelVersion", quoteJSONString(route), false)
		} else {
			c.Body = spliceFieldBody(doc.Raw(), root, "", "", false)
		}
	}
	return c, nil
}

func decodeGeminiCandidateValue(candidate oif.Value, i int, partial bool, seen map[int64]bool, c *wire.Completion) error {
	if candidate.Kind() != oif.Object {
		return protocolError("invalid candidate")
	}
	idxVal := field(candidate, "index")
	idx, ok := valueCount(idxVal)
	if !ok {
		if presentValue(idxVal) {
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
	reason := valueStr(field(candidate, "finishReason"))
	if !partial && reason == "" {
		return protocolError("candidate has no finish reason")
	}
	content := field(candidate, "content")
	if presentValue(content) {
		if content.Kind() != oif.Object {
			return protocolError("expected response object")
		}
		parts := field(content, "parts")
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
	if textVal := field(p, "text"); presentValue(textVal) {
		text, ok := textVal.Chars()
		if !ok {
			return protocolError("invalid candidate text")
		}
		if field(p, "thought").Raw() == "true" {
			reasoningBuf.WriteString(text)
		} else {
			textBuf.WriteString(text)
		}
	}
	if call := field(p, "functionCall"); presentValue(call) {
		if call.Kind() != oif.Object {
			return protocolError("invalid function call")
		}
		id := valueStr(field(call, "id"))
		if id == "" {
			id = "call_" + strconv.Itoa(j)
		}
		name := valueStr(field(call, "name"))
		if name == "" {
			return protocolError("function call has no name")
		}
		if presentValue(field(call, "partialArgs")) || presentValue(field(call, "willContinue")) {
			return protocolError("partial function arguments are unsupported")
		}
		args := field(call, "args")
		argsRaw := "{}"
		if presentValue(args) {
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
	output := field(root, "output")
	if output.Kind() != oif.Object {
		return nil, protocolError("missing Converse output")
	}
	message := field(output, "message")
	if message.Kind() != oif.Object || valueStr(field(message, "role")) != "assistant" {
		return nil, protocolError("invalid Converse message")
	}
	stopReason := valueStr(field(root, "stopReason"))
	if stopReason == "" {
		return nil, protocolError("missing Converse stop reason")
	}
	c := &wire.Completion{ProviderModel: route, FinishReason: bedrockFinish(stopReason)}
	content := field(message, "content")
	if content.Kind() == oif.Array {
		var textBuf, reasoningBuf strings.Builder
		for i := range content.Len() {
			part := content.Elem(i)
			if part.Kind() != oif.Object {
				return nil, protocolError("invalid Converse content")
			}
			textBuf.WriteString(valueStr(field(part, "text")))
			if reasoning := field(part, "reasoningContent"); reasoning.Kind() == oif.Object {
				if text := field(reasoning, "reasoningText"); text.Kind() == oif.Object {
					reasoningBuf.WriteString(valueStr(field(text, "text")))
				}
			}
			if call := field(part, "toolUse"); presentValue(call) {
				if call.Kind() != oif.Object {
					return nil, protocolError("invalid Converse tool call")
				}
				id := valueStr(field(call, "toolUseId"))
				name := valueStr(field(call, "name"))
				if id == "" || name == "" {
					return nil, protocolError("invalid Converse tool call")
				}
				input := field(call, "input")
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
	c.Usage, err = bedrockUsageValue(field(root, "usage"))
	return c, err
}
