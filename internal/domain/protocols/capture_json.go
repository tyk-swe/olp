package protocols

import (
	"encoding/json"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

var captureLimits = oif.Limits{MaxBytes: 8 << 20, MaxDepth: 64, MaxNodes: 65536}

// Capture parsing refuses duplicate keys, invalid Unicode and malformed native
// field types instead of silently omitting an uninspectable selected field.
func validCaptureJSON(raw []byte) bool {
	_, err := captureDocument(raw)
	return err == nil
}

func captureDocument(raw []byte) (oif.Document, error) {
	return oif.ParseJSON(raw, captureLimits)
}

type captureReader struct{ invalid bool }

func (r *captureReader) captureObject(value oif.Value) oif.Value {
	if presentValue(value) && value.Kind() != oif.Object {
		r.invalid = true
	}
	return value
}

func (r *captureReader) captureText(value oif.Value) string {
	text, ok := value.Chars()
	if !ok && presentValue(value) {
		r.invalid = true
	}
	return text
}

func (r *captureReader) object(raw json.RawMessage) (Object, error) {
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

func (s *CaptureStream) cohere(root oif.Value) {
	typ := s.captureText(field(root, "type"))
	if typ == "debug" {
		return
	}
	_, id, hasID := captureValueIndex(field(root, "index"))
	d := s.captureObject(field(root, "delta"))
	m := s.captureObject(field(d, "message"))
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
		c := s.captureObject(field(m, "content"))
		if text := s.captureText(field(c, "text")); text != "" {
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
		call := s.captureObject(field(m, "tool_calls"))
		fn := s.captureObject(field(call, "function"))
		s.tool("tool/"+id, s.captureText(field(fn, "name")), s.captureText(field(fn, "arguments")), false, false)
	case "tool-call-end":
		s.setGroup("tool/"+id, true)
		s.done("tool/" + id)
	case "message-end":
		reason := s.captureText(field(d, "finish_reason"))
		if reason != "COMPLETE" && reason != "TOOL_CALL" && reason != "STOP_SEQUENCE" {
			s.invalid = true
		}
		s.terminal = true
	case "message-start", "citation-start", "citation-end", "tool-plan-delta":
	default:
		s.invalid = true
	}
}
