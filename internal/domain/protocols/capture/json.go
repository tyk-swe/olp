package capture

import (
	"bytes"
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

type objectMap = map[string]json.RawMessage

func object(data []byte) (objectMap, error) {
	fields, err := openai.ParseObject(data)
	if err != nil {
		return nil, &wire.RequestError{Code: "unsupported_parameter", Message: err.Error()}
	}
	return fields, nil
}

func present(v json.RawMessage) bool {
	return len(v) > 0 && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

func geminiArguments(args json.RawMessage) json.RawMessage {
	if !present(args) {
		return json.RawMessage(`{}`)
	}
	return args
}

var captureLimits = oif.Limits{AllowDuplicateKeys: true, MaxBytes: 8 << 20, MaxDepth: 64, MaxNodes: 65536}

func validCaptureJSON(raw []byte) bool {
	_, err := captureDocument(raw)
	return err == nil
}

func captureDocument(raw []byte) (oif.Document, error) {
	return oif.ParseJSON(raw, captureLimits)
}

type captureReader struct{ invalid bool }

func (r *captureReader) captureObject(value oif.Value) oif.Value {
	if wire.Present(value) && value.Kind() != oif.Object {
		r.invalid = true
	}
	return value
}

func (r *captureReader) captureText(value oif.Value) string {
	text, ok := value.Chars()
	if !ok && wire.Present(value) {
		r.invalid = true
	}
	return text
}

func (r *captureReader) object(raw json.RawMessage) (objectMap, error) {
	value, err := object(raw)
	if err != nil && present(raw) {
		r.invalid = true
	}
	return value, err
}
func (r *captureReader) array(raw json.RawMessage) []json.RawMessage {
	var value []json.RawMessage
	if present(raw) && json.Unmarshal(raw, &value) != nil {
		r.invalid = true
	}
	return value
}
func (r *captureReader) str(raw json.RawMessage) string {
	var value string
	if present(raw) && json.Unmarshal(raw, &value) != nil {
		r.invalid = true
	}
	return value
}

func (s *Stream) cohere(root oif.Value) {
	typ := s.captureText(wire.Field(root, "type"))
	if typ == "debug" {
		return
	}
	_, id, hasID := captureValueIndex(wire.Field(root, "index"))
	d := s.captureObject(wire.Field(root, "delta"))
	m := s.captureObject(wire.Field(d, "message"))
	switch typ {
	case "content-start":
		if !hasID {
			s.invalid = true
			return
		}
		s.setGroup("text/"+id, false)
	case "content-delta":
		if !hasID || s.groups["text/"+id] {
			s.invalid = true
			return
		}
		s.setGroup("text/"+id, false)
		c := s.captureObject(wire.Field(m, "content"))
		if text := s.captureText(wire.Field(c, "text")); text != "" {
			s.add("text/"+id, text, false, false)
		}
	case "content-end":
		s.setGroup("text/"+id, true)
		s.done("text/" + id)
	case "tool-call-start", "tool-call-delta":
		if !hasID || s.groups["tool/"+id] {
			s.invalid = true
			return
		}
		s.setGroup("tool/"+id, false)
		call := s.captureObject(wire.Field(m, "tool_calls"))
		fn := s.captureObject(wire.Field(call, "function"))
		s.tool("tool/"+id, s.captureText(wire.Field(fn, "name")), s.captureText(wire.Field(fn, "arguments")), false, false)
	case "tool-call-end":
		s.setGroup("tool/"+id, true)
		s.done("tool/" + id)
	case "message-end":
		reason := s.captureText(wire.Field(d, "finish_reason"))
		if reason != "COMPLETE" && reason != "TOOL_CALL" && reason != "STOP_SEQUENCE" {
			s.invalid = true
		}
		s.terminal = true
	case "message-start", "citation-start", "citation-end", "tool-plan-delta":
	default:
		s.invalid = true
	}
}
