package connectors

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"

	"github.com/aws/smithy-go/eventstream"

	"github.com/tyk-swe/olp/internal/domain/protocols/awsframe"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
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
	return &anthropicInvokeReader{reader: reader, limit: maxEventBytes}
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
	reader io.Reader
	limit  int
	frame  *bytes.Reader
}

func (r *anthropicInvokeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.frame != nil && r.frame.Len() > 0 {
		return r.frame.Read(p)
	}
	var prelude [12]byte
	if _, err := io.ReadFull(r.reader, prelude[:]); err != nil {
		return 0, err
	}
	total := binary.BigEndian.Uint32(prelude[:4])
	if total < 16 || uint64(total) > uint64(r.limit) {
		return 0, errors.New("Bedrock event exceeds the configured event limit")
	}
	// Inspect original header entries before the SDK decoder's map-like Set
	// operation can collapse duplicate pseudo-headers.
	headerBytes := binary.BigEndian.Uint32(prelude[4:8])
	if headerBytes > total-16 {
		return 0, errors.New("malformed Bedrock event headers")
	}
	frameBytes := make([]byte, int(total))
	copy(frameBytes, prelude[:])
	if _, err := io.ReadFull(r.reader, frameBytes[12:]); err != nil {
		return 0, err
	}
	if err := awsframe.ValidateHeaders(frameBytes[12 : 12+headerBytes]); err != nil {
		return 0, err
	}
	message, err := eventstream.NewDecoder().Decode(bytes.NewReader(frameBytes), nil)
	if err != nil {
		return 0, errors.New("malformed Bedrock event framing")
	}
	messageType, eventType := "", ""
	seenHeaders := map[string]bool{}
	for _, header := range message.Headers {
		if header.Name == ":message-type" || header.Name == ":event-type" {
			if seenHeaders[header.Name] {
				return 0, errors.New("ambiguous Bedrock event header")
			}
			seenHeaders[header.Name] = true
		}
		if header.Name == ":message-type" {
			messageType = header.Value.String()
		}
		if header.Name == ":event-type" {
			eventType = header.Value.String()
		}
	}
	if messageType != "event" || eventType != "chunk" {
		return 0, errors.New("unexpected Bedrock event or upstream exception")
	}
	if _, err := oif.ParseJSON(message.Payload, oif.Limits{MaxBytes: r.limit, AllowDuplicateKeys: true}); err != nil {
		return 0, errors.New("invalid or ambiguous Bedrock chunk envelope")
	}
	var envelope struct {
		Bytes string `json:"bytes"`
	}
	if err := json.Unmarshal(message.Payload, &envelope); err != nil || envelope.Bytes == "" {
		return 0, errors.New("invalid Bedrock chunk envelope")
	}
	payload, err := base64.StdEncoding.DecodeString(envelope.Bytes)
	if err != nil || len(payload) > r.limit {
		return 0, errors.New("invalid Bedrock chunk payload")
	}
	var native struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &native) != nil || native.Type == "" || len(native.Type) > 128 || strings.ContainsAny(native.Type, "\r\n\x00") {
		return 0, errors.New("native Bedrock chunk has no valid event identity")
	}
	// Anthropic payload objects cannot contain literal newlines inside strings;
	// JSON whitespace outside strings is compacted only for safe SSE framing.
	var compact bytes.Buffer
	if json.Compact(&compact, payload) != nil {
		return 0, errors.New("invalid native Bedrock event")
	}
	frame := []byte("event: " + native.Type + "\ndata: ")
	frame = append(frame, compact.Bytes()...)
	frame = append(frame, '\n', '\n')
	if len(frame) > r.limit {
		return 0, errors.New("unwrapped event exceeds the configured event limit")
	}
	r.frame = bytes.NewReader(frame)
	return r.frame.Read(p)
}
