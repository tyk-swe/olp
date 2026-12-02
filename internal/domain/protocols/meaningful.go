package protocols

import (
	"bytes"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

var meaningfulParserPool = sync.Pool{
	New: func() any { return new(oif.Parser) },
}

// MeaningfulFrame distinguishes model output from protocol setup, heartbeats,
// and usage-only events. Performance measurements use delivered output only.
func MeaningfulFrame(family wire.Format, frame []byte) bool {
	p, _ := meaningfulParserPool.Get().(*oif.Parser)
	defer meaningfulParserPool.Put(p)
	remaining := frame
	for len(remaining) > 0 {
		var line []byte
		if nl := bytes.IndexByte(remaining, '\n'); nl >= 0 {
			line = remaining[:nl]
			remaining = remaining[nl+1:]
		} else {
			line = remaining
			remaining = nil
		}
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := bytes.TrimSpace(line[5:])
		if len(data) == 0 || data[0] != '{' {
			continue
		}
		doc, err := p.ParseBytesView(data, oif.Limits{}, false)
		if err != nil || doc.Root().Kind() != oif.Object {
			continue
		}
		if meaningfulObject(family, doc.Root()) {
			return true
		}
	}
	return false
}

func meaningfulObject(family wire.Format, root oif.Value) bool {
	switch family.Surface() {
	case "anthropic":
		delta := field(root, "delta")
		block := field(root, "content_block")
		return valueStr(field(delta, "text")) != "" ||
			valueStr(field(delta, "partial_json")) != "" ||
			valueStr(field(block, "text")) != "" ||
			valueStr(field(block, "type")) == "tool_use"
	case "gemini":
		candidates := field(root, "candidates")
		for i := range candidates.Len() {
			content := field(candidates.Elem(i), "content")
			parts := field(content, "parts")
			for j := range parts.Len() {
				part := parts.Elem(j)
				if field(part, "thought").Raw() != "true" &&
					(valueStr(field(part, "text")) != "" || presentValue(field(part, "functionCall"))) {
					return true
				}
			}
		}
		return false
	default:
		if family == wire.Responses {
			if valueStr(field(root, "delta")) != "" {
				return true
			}
			return valueStr(field(field(root, "item"), "type")) == "function_call"
		}
		choices := field(root, "choices")
		for i := range choices.Len() {
			choice := choices.Elem(i)
			if family == wire.Completions && valueStr(field(choice, "text")) != "" {
				return true
			}
			delta := field(choice, "delta")
			if valueStr(field(delta, "content")) != "" ||
				valueStr(field(delta, "refusal")) != "" ||
				field(delta, "tool_calls").Len() > 0 {
				return true
			}
		}
		return false
	}
}
