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
		doc, err := p.ParseBytesView(data, oif.Limits{AllowDuplicateKeys: true}, false)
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
		delta := wire.Field(root, "delta")
		block := wire.Field(root, "content_block")
		return wire.StringValue(wire.Field(delta, "text")) != "" ||
			wire.StringValue(wire.Field(delta, "partial_json")) != "" ||
			wire.StringValue(wire.Field(block, "text")) != "" ||
			wire.StringValue(wire.Field(block, "type")) == "tool_use"
	case "gemini":
		candidates := wire.Field(root, "candidates")
		for i := range candidates.Len() {
			content := wire.Field(candidates.Elem(i), "content")
			parts := wire.Field(content, "parts")
			for j := range parts.Len() {
				part := parts.Elem(j)
				if wire.Field(part, "thought").Raw() != "true" &&
					(wire.StringValue(wire.Field(part, "text")) != "" || wire.Present(wire.Field(part, "functionCall"))) {
					return true
				}
			}
		}
		return false
	default:
		if family == wire.Responses {
			if wire.StringValue(wire.Field(root, "delta")) != "" {
				return true
			}
			return wire.StringValue(wire.Field(wire.Field(root, "item"), "type")) == "function_call"
		}
		choices := wire.Field(root, "choices")
		for i := range choices.Len() {
			choice := choices.Elem(i)
			if family == wire.Completions && wire.StringValue(wire.Field(choice, "text")) != "" {
				return true
			}
			delta := wire.Field(choice, "delta")
			if wire.StringValue(wire.Field(delta, "content")) != "" ||
				wire.StringValue(wire.Field(delta, "refusal")) != "" ||
				wire.Field(delta, "tool_calls").Len() > 0 {
				return true
			}
		}
		return false
	}
}
