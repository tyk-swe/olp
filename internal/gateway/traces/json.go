package traces

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func decodeOTLPJSON(body []byte) (*collector.ExportTraceServiceRequest, error) {
	walk := traceJSON{Decoder: json.NewDecoder(bytes.NewReader(body)), body: body}
	if err := walk.object("request"); err != nil {
		return nil, err
	}
	walk.normalized.Write(body[walk.copied:])
	request := &collector.ExportTraceServiceRequest{}
	err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(walk.normalized.Bytes(), request)
	return request, err
}

type traceJSON struct {
	*json.Decoder
	body       []byte
	normalized bytes.Buffer
	copied     int64
}

func (j *traceJSON) optionalObject(kind string) error {
	start, err := j.Token()
	if err != nil || start == nil {
		return err
	}
	if start != json.Delim('{') {
		return errors.New("expected OTLP object")
	}
	return j.objectFields(kind)
}

func (j *traceJSON) object(kind string) error {
	start, err := j.Token()
	if err != nil {
		return err
	}
	if start != json.Delim('{') {
		return errors.New("expected OTLP object")
	}
	return j.objectFields(kind)
}

func (j *traceJSON) objectFields(kind string) error {
	for j.More() {
		token, err := j.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok {
			return errors.New("expected OTLP field name")
		}
		if err := j.field(kind, key); err != nil {
			return err
		}
	}
	_, err := j.Token()
	return err
}

func (j *traceJSON) field(kind, key string) error {
	switch {
	case kind == "request" && key == "resourceSpans":
		return j.objects("resource")
	case kind == "request" && key == "resource_spans":
		return errors.New("expected OTLP camelCase field name")
	case kind == "resource" && key == "scopeSpans":
		return j.objects("scope")
	case kind == "resource" && key == "scope_spans":
		return errors.New("expected OTLP camelCase field name")
	case kind == "scope" && key == "spans":
		return j.objects("span")
	case kind == "span" && key == "links":
		return j.objects("link")
	case kind == "span" && key == "status":
		return j.optionalObject("status")
	}
	var raw json.RawMessage
	if err := j.Decode(&raw); err != nil {
		return err
	}
	if kind == "status" && key == "code" {
		if len(raw) == 0 || (raw[0] < '0' || raw[0] > '9') && raw[0] != '-' {
			return errors.New("expected numeric OTLP status code")
		}
		return nil
	}
	if kind != "span" && kind != "link" {
		return nil
	}
	switch key {
	case "trace_id", "span_id", "parent_span_id":
		return errors.New("expected OTLP camelCase identifier")
	case "traceId":
		return j.id(raw, 16, false)
	case "spanId":
		return j.id(raw, 8, false)
	case "parentSpanId":
		if kind == "span" {
			return j.id(raw, 8, true)
		}
	}
	return nil
}

func (j *traceJSON) objects(kind string) error {
	start, err := j.Token()
	if err != nil || start == nil {
		return err
	}
	if start != json.Delim('[') {
		return errors.New("expected OTLP array")
	}
	for j.More() {
		if err := j.object(kind); err != nil {
			return err
		}
	}
	_, err = j.Token()
	return err
}

func (j *traceJSON) id(raw json.RawMessage, size int, optional bool) error {
	if len(raw) == 0 || raw[0] != '"' {
		return errors.New("expected hexadecimal OTLP identifier")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if optional && value == "" {
		return nil
	}
	if len(value) != 2*size {
		return errors.New("incorrect OTLP identifier length")
	}
	id, err := hex.DecodeString(value)
	if err != nil {
		return err
	}
	end := j.InputOffset()
	j.normalized.Write(j.body[j.copied : end-int64(len(raw))])
	j.normalized.WriteByte('"')
	j.normalized.WriteString(base64.StdEncoding.EncodeToString(id))
	j.normalized.WriteByte('"')
	j.copied = end
	return nil
}
