package capture

import (
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type responseCapturer struct {
	r      *captureReader
	output bool
	tools  bool
	texts  []string
	calls  []json.RawMessage
	err    error
}

func (c *responseCapturer) add(value oif.Value) {
	if !c.output || !wire.Present(value) {
		return
	}
	values, e := captureResponseTextValue(value)
	if e != nil {
		c.err = e
		return
	}
	c.texts = append(c.texts, values...)
}

// Response extracts only complete, inspectable selected surfaces. Unlike
// serving rewrites it is read-only, including on strict native routes.
func Response(family wire.Format, body []byte, output, tools bool) (string, []json.RawMessage, error) {
	c := &responseCapturer{r: &captureReader{}, output: output, tools: tools}
	doc, err := captureDocument(body)
	if err != nil || doc.Root().Kind() != oif.Object {
		return "", nil, errCaptureStream
	}
	c.captureFamily(family, doc.Root())
	if c.r.invalid {
		c.err = errCaptureStream
	}
	for _, call := range c.calls {
		if !validCaptureCall(family, call) {
			c.err = errCaptureStream
		}
	}
	return strings.Join(c.texts, "\n"), c.calls, c.err
}

func (c *responseCapturer) captureFamily(family wire.Format, root oif.Value) {
	switch family {
	case wire.Completions:
		c.captureCompletions(family, root)
	case wire.Chat, wire.MistralFIM:
		c.captureChat(family, root)
	case wire.Responses:
		c.captureResponses(root)
	case wire.Anthropic:
		c.captureAnthropic(family, root)
	case wire.Gemini, wire.GeminiStream:
		c.captureGemini(family, root)
	case wire.Bedrock:
		c.captureBedrock(family, root)
	case wire.CohereChat:
		if !captureCompleteReason(family, c.r.captureText(wire.Field(root, "finish_reason"))) {
			c.err = errCaptureStream
		}
		m := c.r.captureObject(wire.Field(root, "message"))
		if c.tools {
			toolCalls := c.r.captureArray(wire.Field(m, "tool_calls"))
			for i := range toolCalls.Len() {
				c.calls = append(c.calls, toolCalls.Elem(i).Bytes())
			}
		}
		if m.Kind() != oif.Object {
			c.err = errCaptureStream
		}
		c.add(wire.Field(m, "content"))
	default:
		c.err = errCaptureStream
	}
}

func (c *responseCapturer) captureCompletions(family wire.Format, root oif.Value) {
	choices := c.r.captureArray(wire.Field(root, "choices"))
	if choices.Kind() != oif.Array || choices.Len() == 0 {
		c.err = errCaptureStream
		return
	}
	for i := range choices.Len() {
		choice := c.r.captureObject(choices.Elem(i))
		if !captureCompleteReason(family, c.r.captureText(wire.Field(choice, "finish_reason"))) {
			c.err = errCaptureStream
		}
		textVal := wire.Field(choice, "text")
		text := c.r.captureText(textVal)
		if !wire.Present(textVal) {
			c.err = errCaptureStream
		}
		if c.output {
			c.texts = append(c.texts, text)
		}
	}
}

func (c *responseCapturer) captureChat(family wire.Format, root oif.Value) {
	choices := c.r.captureArray(wire.Field(root, "choices"))
	if choices.Kind() != oif.Array || choices.Len() == 0 {
		c.err = errCaptureStream
		return
	}
	for i := range choices.Len() {
		choice := c.r.captureObject(choices.Elem(i))
		if !captureCompleteReason(family, c.r.captureText(wire.Field(choice, "finish_reason"))) {
			c.err = errCaptureStream
		}
		m := c.r.captureObject(wire.Field(choice, "message"))
		if m.Kind() != oif.Object {
			c.err = errCaptureStream
		}
		if c.tools {
			toolCalls := c.r.captureArray(wire.Field(m, "tool_calls"))
			for j := range toolCalls.Len() {
				c.calls = append(c.calls, toolCalls.Elem(j).Bytes())
			}
			if fn := wire.Field(m, "function_call"); wire.Present(fn) {
				c.calls = append(c.calls, rawJSONFunction(fn.Bytes()))
			}
		}
		c.add(wire.Field(m, "content"))
		c.add(wire.Field(m, "refusal"))
		if c.output && wire.Present(wire.Field(m, "audio")) {
			c.err = errCaptureStream
		}
	}
}

func (c *responseCapturer) captureResponses(root oif.Value) {
	output := wire.Field(root, "output")
	status := wire.Field(root, "status")
	if !wire.Present(output) || (wire.Present(status) && c.r.captureText(status) != "completed") {
		c.err = errCaptureStream
	}
	items := c.r.captureArray(output)
	if items.Kind() != oif.Array {
		return
	}
	for i := range items.Len() {
		raw := items.Elem(i)
		item := c.r.captureObject(raw)
		switch c.r.captureText(wire.Field(item, "type")) {
		case "message":
			c.add(wire.Field(item, "content"))
		case "function_call":
			if c.tools {
				c.calls = append(c.calls, raw.Bytes())
			}
		case "reasoning":
		default:
			c.err = errCaptureStream
		}
	}
}

func (c *responseCapturer) captureAnthropic(family wire.Format, root oif.Value) {
	content := wire.Field(root, "content")
	if !wire.Present(content) || !captureCompleteReason(family, c.r.captureText(wire.Field(root, "stop_reason"))) {
		c.err = errCaptureStream
	}
	c.add(content)
	if c.tools {
		blocks := c.r.captureArray(content)
		if blocks.Kind() == oif.Array {
			for i := range blocks.Len() {
				raw := blocks.Elem(i)
				block := c.r.captureObject(raw)
				if c.r.captureText(wire.Field(block, "type")) == "tool_use" {
					c.calls = append(c.calls, raw.Bytes())
				}
			}
		}
	}
}

func (c *responseCapturer) captureGemini(family wire.Format, root oif.Value) {
	candidates := c.r.captureArray(wire.Field(root, "candidates"))
	if candidates.Kind() != oif.Array || candidates.Len() == 0 {
		c.err = errCaptureStream
		return
	}
	for i := range candidates.Len() {
		cand := c.r.captureObject(candidates.Elem(i))
		if !captureCompleteReason(family, c.r.captureText(wire.Field(cand, "finishReason"))) {
			c.err = errCaptureStream
		}
		content := c.r.captureObject(wire.Field(cand, "content"))
		parts := c.r.captureArray(wire.Field(content, "parts"))
		if parts.Kind() != oif.Array {
			continue
		}
		for j := range parts.Len() {
			p := c.r.captureObject(parts.Elem(j))
			fnCall := wire.Field(p, "functionCall")
			if c.tools && wire.Present(fnCall) {
				c.calls = append(c.calls, fnCall.Bytes())
			}
			if wire.Field(p, "thought").Raw() == "true" {
				continue
			}
			if text := wire.Field(p, "text"); wire.Present(text) {
				c.add(text)
			} else if !wire.Present(fnCall) && c.output {
				c.err = errCaptureStream
			}
		}
	}
}

func (c *responseCapturer) captureBedrock(family wire.Format, root oif.Value) {
	if !captureCompleteReason(family, c.r.captureText(wire.Field(root, "stopReason"))) {
		c.err = errCaptureStream
	}
	out := c.r.captureObject(wire.Field(root, "output"))
	m := c.r.captureObject(wire.Field(out, "message"))
	if m.Kind() != oif.Object {
		c.err = errCaptureStream
	}
	blocks := c.r.captureArray(wire.Field(m, "content"))
	if blocks.Kind() != oif.Array {
		return
	}
	for i := range blocks.Len() {
		p := c.r.captureObject(blocks.Elem(i))
		toolUse := wire.Field(p, "toolUse")
		if c.tools && wire.Present(toolUse) {
			c.calls = append(c.calls, toolUse.Bytes())
		}
		if text := wire.Field(p, "text"); wire.Present(text) {
			c.add(text)
		} else if !wire.Present(toolUse) && !wire.Present(wire.Field(p, "reasoningContent")) && c.output {
			c.err = errCaptureStream
		}
	}
}

func captureCompleteReason(family wire.Format, reason string) bool {
	switch family {
	case wire.Completions:
		return reason == "stop" || reason == "eos_token" || reason == "stop_sequence"
	case wire.Chat, wire.MistralFIM:
		return reason == "stop" || reason == "tool_calls" || reason == "function_call"
	case wire.Anthropic, wire.Bedrock:
		return reason == "end_turn" || reason == "tool_use" || reason == "stop_sequence"
	case wire.Gemini, wire.GeminiStream:
		return reason == "STOP"
	case wire.CohereChat:
		return reason == "COMPLETE" || reason == "TOOL_CALL" || reason == "STOP_SEQUENCE"
	default:
		return false
	}
}

func captureResponseTextValue(value oif.Value) ([]string, error) {
	if !wire.Present(value) {
		return nil, nil
	}
	if value.Kind() == oif.String {
		text, _ := value.Text()
		return []string{text}, nil
	}
	if value.Kind() != oif.Array {
		return nil, errCaptureStream
	}
	var texts []string
	for i := range value.Len() {
		p := value.Elem(i)
		if p.Kind() != oif.Object {
			return nil, errCaptureStream
		}
		typ, ok := wire.Field(p, "type").Chars()
		if !ok {
			return nil, errCaptureStream
		}
		switch typ {
		case "text", "output_text":
			tv := wire.Field(p, "text")
			if tv.Kind() != oif.String {
				return nil, errCaptureStream
			}
			text, _ := tv.Text()
			texts = append(texts, text)
		case "refusal":
			rv := wire.Field(p, "refusal")
			if rv.Kind() != oif.String {
				return nil, errCaptureStream
			}
			text, _ := rv.Text()
			texts = append(texts, text)
		case "tool_use", "thinking", "redacted_thinking":
		default:
			return nil, errCaptureStream
		}
	}
	return texts, nil
}

func rawJSONFunction(fn json.RawMessage) json.RawMessage {
	raw, _ := json.Marshal(map[string]json.RawMessage{"function": fn})
	return raw
}

func validCaptureCall(family wire.Format, raw json.RawMessage) bool {
	r := &captureReader{}
	call, err := r.object(raw)
	if err != nil {
		return false
	}
	var name string
	var args json.RawMessage
	switch family {
	case wire.Chat, wire.MistralFIM, wire.CohereChat:
		fn, _ := r.object(call["function"])
		name = r.str(fn["name"])
		args = []byte(r.str(fn["arguments"]))
	case wire.Responses:
		name = r.str(call["name"])
		args = []byte(r.str(call["arguments"]))
	case wire.Anthropic, wire.Bedrock:
		name = r.str(call["name"])
		args = call["input"]
	case wire.Gemini, wire.GeminiStream:
		name = r.str(call["name"])
		if present(call["partialArgs"]) || present(call["willContinue"]) {
			return false
		}
		args = geminiArguments(call["args"])
	default:
		return false
	}
	return !r.invalid && name != "" && validCaptureJSON(args)
}
