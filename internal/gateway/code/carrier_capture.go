package code

import (
	"crypto/cipher"
	"encoding/json"
	"strings"

	"github.com/tyk-swe/olp/internal/code/carrier"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type reasoningCapture struct {
	key      cipher.AEAD
	source   wire.Format
	client   wire.Format
	payload  carrier.Payload
	waiting  []json.RawMessage
	thinking map[int]*thinkingBlock
	size     int
	streamed bool
}

const thinkingEnvelope = `{"type":"thinking","thinking":"","signature":""}`

type thinkingBlock struct {
	text      strings.Builder
	signature string
}

func (a *codeAttempt) reasoningCapture(source, client wire.Format, p codePayload) *reasoningCapture {
	if p.carrierKey == nil || client != wire.Anthropic && !(client == wire.Responses && p.includeReasoning) {
		return nil
	}
	return &reasoningCapture{key: p.carrierKey, source: source, client: client, payload: carrier.Payload{Account: a.permit.Account.ID, Model: a.model}, thinking: make(map[int]*thinkingBlock)}
}

func (c *reasoningCapture) seal() (string, bool) {
	if c == nil || c.size > carrier.MaxPayload {
		return "", false
	}
	return carrier.Seal(c.key, c.payload)
}

func (c *reasoningCapture) grow(n int) bool {
	c.size += n
	if c.size <= carrier.MaxPayload {
		return true
	}
	c.payload.Items, c.waiting, c.thinking = nil, nil, map[int]*thinkingBlock{}
	return false
}

func (c *reasoningCapture) keep(native json.RawMessage) {
	if c.grow(len(native)) {
		c.waiting = append(c.waiting, native)
	}
}

func (c *reasoningCapture) anchor(item oif.Value, field string) {
	id, ok := wire.FieldString(item, field)
	if !ok || id == "" || !c.grow(len(id)) {
		return
	}
	before := strings.Clone(id)
	for _, native := range c.waiting {
		c.payload.Items = append(c.payload.Items, carrier.Item{Native: native, Before: before})
	}
	c.waiting = nil
}

func (c *reasoningCapture) unary(body []byte) {
	if c == nil {
		return
	}
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return
	}
	path := "/content"
	if c.source == wire.Responses {
		path = "/output"
	}
	c.items(doc, path)
}

func (c *reasoningCapture) items(doc oif.Document, path string) {
	array, _ := doc.Lookup(path)
	for _, item := range array.Elements() {
		c.item(item)
	}
}

func (c *reasoningCapture) item(item oif.Value) {
	kind, _ := wire.FieldString(item, "type")
	if c.source == wire.Anthropic {
		switch kind {
		case "tool_use":
			c.anchor(item, "id")
		case "thinking", "redacted_thinking":
			c.keep(item.Bytes())
		}
		return
	}
	switch kind {
	case "function_call":
		c.anchor(item, "call_id")
	case "reasoning":
		if encrypted, _ := wire.FieldString(item, "encrypted_content"); encrypted == "" {
			return
		}
		doc, err := oif.ParseJSONString(item.Raw(), oif.Limits{})
		if err != nil {
			return
		}
		if raw, err := json.Marshal(doc.FieldsWithout("id")); err == nil {
			c.keep(raw)
		}
	}
}

func (c *reasoningCapture) event(doc oif.Document) {
	if c == nil || c.size > carrier.MaxPayload {
		return
	}
	root := doc.Root()
	kind, _ := wire.FieldString(root, "type")
	if c.source == wire.Responses {
		switch kind {
		case "response.output_item.done":
			c.streamed = true
			c.item(wire.Field(root, "item"))
		case "response.completed", "response.incomplete":
			if !c.streamed {
				c.items(doc, "/response/output")
			}
		}
		return
	}
	index, ok := wire.Position(wire.Field(root, "index"))
	if !ok {
		return
	}
	switch kind {
	case "content_block_start":
		block := wire.Field(root, "content_block")
		if wire.StringValue(wire.Field(block, "type")) != "thinking" {
			c.item(block)
			return
		}
		signature, text := wire.StringValue(wire.Field(block, "signature")), wire.StringValue(wire.Field(block, "thinking"))
		if !c.grow(len(thinkingEnvelope) + len(signature) + len(text)) {
			return
		}
		pending := &thinkingBlock{signature: strings.Clone(signature)}
		pending.text.WriteString(text)
		c.thinking[index] = pending
	case "content_block_delta":
		block := c.thinking[index]
		if block == nil {
			return
		}
		delta := wire.Field(root, "delta")
		switch wire.StringValue(wire.Field(delta, "type")) {
		case "thinking_delta":
			text := wire.StringValue(wire.Field(delta, "thinking"))
			if c.grow(len(text)) {
				block.text.WriteString(text)
			}
		case "signature_delta":
			signature := wire.StringValue(wire.Field(delta, "signature"))
			if c.grow(len(signature)) {
				block.signature = strings.Clone(signature)
			}
		}
	case "content_block_stop":
		if block := c.thinking[index]; block != nil {
			delete(c.thinking, index)
			c.waiting = append(c.waiting, json.RawMessage(`{"type":"thinking","thinking":`+wire.QuoteJSON(block.text.String())+`,"signature":`+wire.QuoteJSON(block.signature)+"}"))
		}
	}
}
