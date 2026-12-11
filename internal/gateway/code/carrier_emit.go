package code

import (
	"bytes"
	"fmt"
	"strconv"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func carrierItem(client wire.Format, envelope string) string {
	if client == wire.Anthropic {
		return `{"type":"thinking","thinking":"","signature":` + wire.QuoteJSON(envelope) + "}"
	}
	return `{"id":"rs_olp_carrier","type":"reasoning","summary":[],"encrypted_content":` + wire.QuoteJSON(envelope) + "}"
}

func appendCarrier(doc oif.Document, path, item string) oif.Change {
	array, _ := doc.Lookup(path)
	return mappedField(path, arrayJSON(append(rawElements(array), item)))
}

func (c *reasoningCapture) reply(body []byte) ([]byte, error) {
	envelope, ok := c.seal()
	if !ok {
		return body, nil
	}
	doc, err := oif.ParseJSON(body, oif.Limits{})
	if err != nil {
		return nil, err
	}
	path := "/output"
	if c.client == wire.Anthropic {
		path = "/content"
	}
	result, err := oif.Apply(doc, []oif.Change{appendCarrier(doc, path, carrierItem(c.client, envelope))})
	return result.Bytes(), err
}

func (c *reasoningCapture) emitter(emit wire.Emit) wire.Emit {
	if c == nil {
		return emit
	}
	var nextIndex, nextSequence int64
	return func(frame []byte) error {
		_, data, ok := bytes.Cut(frame, []byte("\ndata: "))
		if !ok {
			return emit(frame)
		}
		doc, err := oif.ParseJSON(data, oif.Limits{})
		if err != nil {
			return err
		}
		root := doc.Root()
		kind, _ := wire.FieldString(root, "type")
		switch kind {
		case "message_delta", "response.completed", "response.incomplete":
			envelope, ok := c.seal()
			if !ok {
				return emit(frame)
			}
			if c.client == wire.Anthropic {
				if err := emitThinkingCarrier(emit, nextIndex, envelope); err != nil {
					return err
				}
				return emit(frame)
			}
			return emitResponsesCarrier(emit, doc, kind, nextIndex, nextSequence, envelope)
		}
		indexField := "output_index"
		if c.client == wire.Anthropic {
			indexField = "index"
		}
		if index, ok := wire.FieldCount(root, indexField); ok {
			nextIndex = max(nextIndex, index+1)
		}
		if seq, ok := wire.FieldCount(root, "sequence_number"); ok {
			nextSequence = max(nextSequence, seq+1)
		}
		return emit(frame)
	}
}

func emitThinkingCarrier(emit wire.Emit, index int64, envelope string) error {
	for _, event := range []struct{ kind, fields string }{
		{"content_block_start", `,"content_block":{"type":"thinking","thinking":"","signature":""}`},
		{"content_block_delta", `,"delta":{"type":"signature_delta","signature":` + wire.QuoteJSON(envelope) + "}"},
		{"content_block_stop", ""},
	} {
		raw := fmt.Sprintf(`{"type":"%s","index":%d%s}`, event.kind, index, event.fields)
		if err := emit(wire.SSEFrame(event.kind, raw)); err != nil {
			return err
		}
	}
	return nil
}

func emitResponsesCarrier(emit wire.Emit, doc oif.Document, terminal string, index, sequence int64, envelope string) error {
	item := carrierItem(wire.Responses, envelope)
	for i, kind := range []string{"response.output_item.added", "response.output_item.done"} {
		raw := fmt.Sprintf(`{"type":"%s","sequence_number":%d,"output_index":%d,"item":%s}`, kind, sequence+int64(i), index, item)
		if err := emit(wire.SSEFrame(kind, raw)); err != nil {
			return err
		}
	}
	result, err := oif.Apply(doc, []oif.Change{appendCarrier(doc, "/response/output", item), mappedField("/sequence_number", strconv.FormatInt(sequence+2, 10))})
	if err != nil {
		return err
	}
	return emit(wire.SSEFrame(terminal, result.Raw()))
}
