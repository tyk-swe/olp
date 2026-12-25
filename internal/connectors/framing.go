package connectors

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"

	"github.com/aws/smithy-go/eventstream"

	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func (c Config) EventStream() bool {
	return c.traits().eventStream
}

func (c Config) StreamPayload(reader io.Reader, maxEventBytes int) io.Reader {
	if c.Plugin != nil {
		return c.Plugin.streamPayload(reader, maxEventBytes)
	}
	if c.Kind == KindWatsonx {
		return &watsonxStream{events: sse.NewDecoder(reader, maxEventBytes)}
	}
	if c.Hosting() != "bedrock-anthropic-invoke" {
		return reader
	}
	return &anthropicInvokeReader{
		reader:  reader,
		decoder: eventstream.NewDecoder(),
		limit:   maxEventBytes,
	}
}

func (c Config) WrapRequest(body []byte, model string) []byte {
	switch c.Kind {
	case KindSageMaker:
		return sagemakerBody(body)
	case KindWatsonx:
		return watsonxBody(body, c.CloudProject)
	case KindVertexAI:
		if c.Hosting() == "vertex-google" {
			return vertexGoogleBody(body)
		}
	}
	e := c.Plugin.requestEnvelope()
	if e == nil {
		return body
	}
	return e.wrap(body, c.PluginOptions, c.Model(model))
}

func vertexGoogleBody(body []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields == nil {
		return body
	}
	rawReq, ok := fields["generateContentRequest"]
	if !ok {
		return body
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(rawReq, &inner) != nil || inner == nil {
		return body
	}
	delete(inner, "model")
	out, err := json.Marshal(inner)
	if err != nil {
		return body
	}
	return out
}

func (c Config) UnwrapResponse(body []byte) []byte {
	if c.Kind == KindWatsonx {
		result, _ := watsonxResult(body, "chat.completion")
		return result
	}
	return c.Plugin.unwrapResponse(body)
}

func (c Config) Rewrite(prepared oif.Prepared) (oif.Prepared, error) {
	return c.Plugin.rewrite(prepared, c.ProfileID)
}

type anthropicInvokeReader struct {
	reader  io.Reader
	decoder *eventstream.Decoder
	limit   int
	frame   *bytes.Reader
}

func (r *anthropicInvokeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.frame != nil && r.frame.Len() > 0 {
		return r.frame.Read(p)
	}
	if r.decoder == nil {
		r.decoder = eventstream.NewDecoder()
	}
	message, _, err := awsframe.ReadEventWith(r.decoder, r.reader, r.limit)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return 0, io.EOF
		}
		if errors.Is(err, wire.ErrEventTooLarge) {
			return 0, err
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, &wire.ProtocolError{Detail: "truncated AWS event", Truncated: true}
		}
		if _, ok := errors.AsType[*wire.ProtocolError](err); ok {
			return 0, err
		}
		return 0, &wire.ProtocolError{Detail: "malformed Bedrock event framing"}
	}
	if awsframe.Header(message, ":message-type") != "event" {
		return 0, awsframe.StreamError(message, r.limit)
	}
	if awsframe.Header(message, ":event-type") != "chunk" {
		return 0, &wire.ProtocolError{Detail: "unexpected Bedrock event type"}
	}
	if _, err := oif.ParseJSON(message.Payload, oif.Limits{MaxBytes: r.limit, AllowDuplicateKeys: true}); err != nil {
		return 0, &wire.ProtocolError{Detail: "invalid or ambiguous Bedrock chunk envelope"}
	}
	var envelope struct {
		Bytes string `json:"bytes"`
	}
	if err := json.Unmarshal(message.Payload, &envelope); err != nil || envelope.Bytes == "" {
		return 0, &wire.ProtocolError{Detail: "invalid Bedrock chunk envelope"}
	}
	payload, err := base64.StdEncoding.DecodeString(envelope.Bytes)
	if err != nil {
		return 0, &wire.ProtocolError{Detail: "invalid Bedrock chunk payload"}
	}
	if len(payload) > r.limit {
		return 0, wire.ErrEventTooLarge
	}
	var native struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &native) != nil || native.Type == "" || len(native.Type) > 128 || strings.ContainsAny(native.Type, "\r\n\x00") {
		return 0, &wire.ProtocolError{Detail: "native Bedrock chunk has no valid event identity"}
	}
	// Anthropic payload objects cannot contain literal newlines inside strings;
	// JSON whitespace outside strings is compacted only for safe SSE framing.
	var compact bytes.Buffer
	if json.Compact(&compact, payload) != nil {
		return 0, &wire.ProtocolError{Detail: "invalid native Bedrock event"}
	}
	frame := []byte("event: " + native.Type + "\ndata: ")
	frame = append(frame, compact.Bytes()...)
	frame = append(frame, '\n', '\n')
	if len(frame) > r.limit {
		return 0, wire.ErrEventTooLarge
	}
	r.frame = bytes.NewReader(frame)
	return r.frame.Read(p)
}
