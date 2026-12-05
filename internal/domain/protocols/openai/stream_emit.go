package openai

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/jsonshape"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

func valueString(obj oif.Value, name string) (string, bool) {
	v, ok := obj.Lookup(name)
	if !ok || v.Kind() != oif.String {
		return "", false
	}
	return v.Chars()
}

func valueInt64(v oif.Value) (int64, bool) {
	if v.Kind() != oif.Number {
		return 0, false
	}
	n, err := strconv.ParseInt(v.Raw(), 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func fieldInt64(obj oif.Value, name string) (int64, bool) {
	v, ok := obj.Lookup(name)
	if !ok || v.Kind() == oif.Null {
		return 0, false
	}
	return valueInt64(v)
}

func errorObjectValue(v oif.Value) *wire.UpstreamError {
	if v.Kind() == oif.Absent || v.Kind() == oif.Null {
		return nil
	}
	if s, ok := v.Text(); ok {
		return &wire.UpstreamError{Message: s}
	}
	if v.Kind() != oif.Object {
		return nil
	}
	typ, _ := valueString(v, "type")
	if typ == "" {
		typ, _ = valueString(v, "status")
	}
	if typ == "" {
		typ, _ = valueString(v, "name")
	}
	msg, _ := valueString(v, "message")
	code := ""
	if codeVal, ok := v.Lookup("code"); ok && codeVal.Kind() != oif.Null {
		if text, ok := codeVal.Text(); ok {
			code = text
		} else {
			code = strings.Clone(codeVal.Raw())
		}
	}
	return &wire.UpstreamError{Type: strings.Clone(typ), Code: code, Message: strings.Clone(msg)}
}

func chatUsageValue(usageVal oif.Value, exactTotal bool) (*wire.Usage, error) {
	if usageVal.Kind() == oif.Absent || usageVal.Kind() == oif.Null {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "usage is not an object"}
	}
	u := &wire.Usage{}
	var ok bool
	if u.InputTokens, ok = fieldInt64(usageVal, "prompt_tokens"); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.prompt_tokens is not a non-negative integer"}
	}
	if u.OutputTokens, ok = fieldInt64(usageVal, "completion_tokens"); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.completion_tokens is not a non-negative integer"}
	}
	if exactTotal {
		if u.OutputTokens > math.MaxInt64-u.InputTokens {
			return nil, &wire.ProtocolError{Detail: "usage token total overflows"}
		}
		u.TotalTokens = u.InputTokens + u.OutputTokens
		if total, present := usageVal.Lookup("total_tokens"); present && total.Kind() != oif.Null {
			value, valid := valueInt64(total)
			if !valid || value != u.TotalTokens {
				return nil, &wire.ProtocolError{Detail: "usage.total_tokens is inconsistent"}
			}
		}
	} else if u.TotalTokens, ok = fieldInt64(usageVal, "total_tokens"); !ok {
		if u.OutputTokens > math.MaxInt64-u.InputTokens {
			return nil, &wire.ProtocolError{Detail: "usage token total overflows"}
		}
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if details, present := usageVal.Lookup("prompt_tokens_details"); present && details.Kind() != oif.Null {
		if details.Kind() != oif.Object {
			return nil, &wire.ProtocolError{Detail: "usage.prompt_tokens_details is not an object"}
		}
		if n, ok := fieldInt64(details, "cached_tokens"); ok {
			if n > u.InputTokens {
				return nil, &wire.ProtocolError{Detail: "usage.prompt_tokens_details.cached_tokens exceeds prompt_tokens"}
			}
			u.CachedInputTokens = &n
		}
		if cw, present := details.Lookup("cache_write_tokens"); present && cw.Kind() != oif.Null {
			count, valid := valueInt64(cw)
			if !valid || count > u.InputTokens || u.CachedInputTokens != nil && *u.CachedInputTokens > u.InputTokens-count {
				return nil, &wire.ProtocolError{Detail: "usage.prompt_tokens_details.cache_write_tokens is inconsistent"}
			}
			u.CacheWriteInputTokens = &count
		}
		if n, ok := fieldInt64(details, "audio_tokens"); ok {
			u.AudioInputTokens = &n
		}
	}
	if details, present := usageVal.Lookup("completion_tokens_details"); present && details.Kind() == oif.Object {
		if n, ok := fieldInt64(details, "audio_tokens"); ok {
			u.AudioOutputTokens = &n
		}
		if n, ok := fieldInt64(details, "reasoning_tokens"); ok {
			u.ReasoningTokens = &n
		}
	}
	return u, nil
}

func responseUsageValue(usageVal oif.Value) (*wire.Usage, error) {
	if usageVal.Kind() == oif.Absent || usageVal.Kind() == oif.Null {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "usage is not an object"}
	}
	u := &wire.Usage{}
	var ok bool
	if u.InputTokens, ok = fieldInt64(usageVal, "input_tokens"); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.input_tokens is not a non-negative integer"}
	}
	if u.OutputTokens, ok = fieldInt64(usageVal, "output_tokens"); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.output_tokens is not a non-negative integer"}
	}
	if total, present := usageVal.Lookup("total_tokens"); present && total.Kind() != oif.Null {
		if u.TotalTokens, ok = valueInt64(total); !ok {
			return nil, &wire.ProtocolError{Detail: "usage.total_tokens is not a non-negative integer"}
		}
	} else {
		if u.InputTokens > math.MaxInt64-u.OutputTokens {
			return nil, &wire.ProtocolError{Detail: "usage token total is out of range"}
		}
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	var err error
	if u.CachedInputTokens, err = responseDetailValue(usageVal, "input_tokens_details", "cached_tokens"); err != nil {
		return nil, err
	}
	if u.CachedInputTokens != nil && *u.CachedInputTokens > u.InputTokens {
		return nil, &wire.ProtocolError{Detail: "usage cached input exceeds input tokens"}
	}
	if u.ReasoningTokens, err = responseDetailValue(usageVal, "output_tokens_details", "reasoning_tokens"); err != nil {
		return nil, err
	}
	if u.ReasoningTokens != nil && *u.ReasoningTokens > u.OutputTokens {
		return nil, &wire.ProtocolError{Detail: "usage reasoning tokens exceed output tokens"}
	}
	return u, nil
}

func responseDetailValue(usageVal oif.Value, parent, name string) (*int64, error) {
	details, present := usageVal.Lookup(parent)
	if !present || details.Kind() == oif.Null {
		return nil, nil
	}
	if details.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "usage." + parent + " is not an object"}
	}
	val, present := details.Lookup(name)
	if !present || val.Kind() == oif.Null {
		return nil, nil
	}
	n, ok := valueInt64(val)
	if !ok {
		return nil, &wire.ProtocolError{Detail: "usage." + parent + "." + name + " is not a non-negative integer"}
	}
	return &n, nil
}

func spliceChatFrame(raw string, root oif.Value, quotedRoute string, dropUsage bool) []byte {
	hasNewline := strings.IndexByte(raw, '\n') >= 0 || strings.IndexByte(raw, '\r') >= 0
	drop := ""
	if dropUsage {
		drop = "usage"
	}
	body := jsonshape.Sorted(raw, root, "model", quotedRoute, false, drop)
	if hasNewline {
		return compactSSEData(body)
	}
	out := make([]byte, 0, len(body)+8)
	out = append(out, "data: "...)
	out = append(out, body...)
	return append(out, '\n', '\n')
}

func spliceModelBody(raw string, root oif.Value, quotedRoute string, setIfAbsent bool) []byte {
	return jsonshape.Sorted(raw, root, "model", quotedRoute, setIfAbsent, "")
}

func compactSSEData(raw []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(raw) + 8)
	buf.WriteString("data: ")
	if json.Compact(&buf, raw) != nil {
		buf.Reset()
		buf.WriteString("data: ")
		buf.Write(bytes.ReplaceAll(raw, []byte("\n"), []byte(" ")))
	}
	buf.WriteString("\n\n")
	return buf.Bytes()
}

func quoteJSON(s string) string {
	encoded, _ := json.Marshal(s)
	return string(encoded)
}

func encodeResponsesSSEFrame(f sse.Frame, kind string, encoded string) []byte {
	frame := make([]byte, 0, len(kind)+len(encoded)+24)
	if f.ID != nil {
		frame = append(frame, "id: "...)
		frame = append(frame, *f.ID...)
		frame = append(frame, '\n')
	}
	if f.RetryMS != nil {
		frame = append(frame, "retry: "...)
		frame = strconv.AppendUint(frame, *f.RetryMS, 10)
		frame = append(frame, '\n')
	}
	frame = append(frame, "event: "...)
	frame = append(frame, kind...)
	frame = append(frame, "\ndata: "...)
	if strings.IndexByte(encoded, '\n') >= 0 {
		frame = append(frame, strings.ReplaceAll(encoded, "\n", " ")...)
	} else {
		frame = append(frame, encoded...)
	}
	return append(frame, '\n', '\n')
}
