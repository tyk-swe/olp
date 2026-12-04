package estimate

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func (w walker) dialectMessages(n node) {
	w.dialect(n)
	for _, n := range n.elements() {
		if item := n.object(); item.exists() {
			w.in.messages++
			if role, ok := roleOf(item.get("role")); ok {
				w.in.roles = append(w.in.roles, role)
			}
		}
	}
}

func (w walker) dialectSystem(n node) {
	w.dialect(n)
	if n.present() && !n.isNull() {
		w.in.messages++
		w.in.roles = append(w.in.roles, "system")
	}
}

func (w walker) dialectRequest(n node) {
	w.dialect(n)
	inner := n.object()
	w.with(toolSchemas).schema(inner.get("tools"))
	w.with(unclassified).generationConfig(inner.get("generationConfig"))
	for _, n := range inner.get("contents").elements() {
		if item := n.object(); item.exists() {
			w.in.messages++
			if role, ok := roleOf(item.get("role")); ok {
				w.in.roles = append(w.in.roles, role)
			}
		}
	}
	if n := inner.get("systemInstruction"); n.present() && !n.isNull() {
		w.in.messages++
		w.in.roles = append(w.in.roles, "system")
	}
}

func (w walker) dialect(n node) {
	if !n.present() || w.text(n) {
		return
	}
	if items, ok := n.array(); ok {
		for _, item := range items {
			w.dialect(item)
		}
		return
	}
	f := n.object()
	if !f.exists() {
		return
	}
	if f.get("inlineData").present() || f.get("fileData").present() || f.get("type").source() == `"image"` {
		w.in.addMedia(ImageTokens)
		return
	}
	switch f.get("type").source() {
	case `"thinking"`:
		w.with(unclassified).toolText(f.get("thinking"))
		w.in.approx = true
		return
	case `"redacted_thinking"`:
		w.in.approx = true
		return
	case `"document"`:
		w.document(f)
		return
	}
	part := dialectCategory(w.category, f)
	if isNativeToolBlock(f) {
		w.in.approx = true
	}
	for _, key := range [...]string{"text", "content", "parts", "contents", "systemInstruction", "functionResponse", "functionCall", "input", "output"} {
		if value := f.get(key); value.present() {
			switch key {
			case "functionResponse", "functionCall", "input", "output":
				w.in.approx = true
				w.with(toolCallsResults).dialect(value)
			case "systemInstruction":
				w.with(instructions).dialect(value)
			default:
				w.with(part).dialect(value)
			}
		}
	}
}

func (w walker) document(block object) {
	source := block.get("source").object()
	switch source.get("type").source() {
	case `"text"`:
		w.toolText(source.get("data"))
	case `"content"`:
		w.dialect(source.get("content"))
	default:
		w.in.addMedia(MediaTokens)
		return
	}
	w.in.approx = true
}

func OutputBounds(request *wire.Request, defaults map[string]json.RawMessage) (output *int64, candidates int64) {
	field := func(name string) json.RawMessage { return fieldOf(request, defaults, name) }
	candidates = 1
	outputFields := []string{"max_completion_tokens", "max_tokens"}
	if request != nil && request.Family == wire.Completions {
		outputFields = []string{"max_tokens"}
	}
	if request != nil && request.Family == wire.Responses {
		outputFields = []string{"max_output_tokens"}
	}
	for _, name := range outputFields {
		if value, ok := integerValue(field(name)); ok {
			output = &value
			break
		}
	}
	if request != nil && request.Family == wire.Bedrock {
		if value, ok := integerValue(jsonObject(field("inferenceConfig"))["maxTokens"]); ok {
			output = &value
		}
	}
	if request != nil && request.Family.Surface() == "gemini" {
		config := jsonObject(field("generationConfig"))
		if v, ok := integerValue(config["maxOutputTokens"]); ok {
			output = &v
		}
		if v, ok := integerValue(config["candidateCount"]); ok {
			candidates = v
		}
	}
	if request == nil || request.Family == wire.Chat || request.Family == wire.Completions {
		if value, ok := integerValue(field("n")); ok {
			candidates = value
		}
	}
	if request != nil && request.Family == wire.Completions {
		if best, ok := integerValue(field("best_of")); ok {
			candidates = max(candidates, best)
		}
		var prompts []json.RawMessage
		if json.Unmarshal(field("prompt"), &prompts) == nil && len(prompts) > 0 && len(prompts[0]) > 0 && (prompts[0][0] == '"' || prompts[0][0] == '[') {
			candidates = multiplyBounded(candidates, int64(len(prompts)))
		}
	}
	return output, candidates
}

func fieldOf(request *wire.Request, defaults map[string]json.RawMessage, name string) json.RawMessage {
	if request != nil {
		if raw := request.Field(name); len(raw) > 0 {
			return raw
		}
		if request.Family == wire.Chat &&
			((name == "max_tokens" && len(request.Field("max_completion_tokens")) > 0) ||
				(name == "max_completion_tokens" && len(request.Field("max_tokens")) > 0)) {
			return nil
		}
	}
	return defaults[name]
}

func textOf(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}

func jsonObject(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

func integerValue(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var value *int64
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return 0, false
	}
	return *value, true
}

func multiplyBounded(a, b int64) int64 {
	if a > MaxTokens/b {
		return MaxTokens
	}
	return a * b
}

func addBounded(a, b int64) int64 {
	if a > MaxTokens-b {
		return MaxTokens
	}
	return a + b
}
