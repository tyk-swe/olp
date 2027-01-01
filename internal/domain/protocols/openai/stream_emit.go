package openai

import (
	"math"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/domain/ptr"
)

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
	typ, _ := wire.FieldString(v, "type")
	if typ == "" {
		typ, _ = wire.FieldString(v, "status")
	}
	if typ == "" {
		typ, _ = wire.FieldString(v, "name")
	}
	msg, _ := wire.FieldString(v, "message")
	code := errorCodeValue(v)
	param, _ := wire.FieldString(v, "param")
	return &wire.UpstreamError{Type: strings.Clone(typ), Code: code, Message: strings.Clone(msg), Param: strings.Clone(param)}
}

func errorCodeValue(v oif.Value) string {
	if codeVal, ok := v.Lookup("code"); ok && codeVal.Kind() != oif.Null {
		if text, ok := codeVal.Text(); ok {
			return text
		}
		return strings.Clone(codeVal.Raw())
	}
	return ""
}

func responsesErrorEventValue(root oif.Value) *wire.UpstreamError {
	code := errorCodeValue(root)
	msg, _ := wire.FieldString(root, "message")
	param, _ := wire.FieldString(root, "param")
	if code != "" || msg != "" || param != "" {
		return &wire.UpstreamError{
			Code:    code,
			Message: strings.Clone(msg),
			Param:   strings.Clone(param),
		}
	}
	errVal, _ := root.Lookup("error")
	return errorObjectValue(errVal)
}

// DecodeChatUsage decodes a Chat Completions usage JSON object into wire.Usage.
func DecodeChatUsage(usageVal oif.Value) (*wire.Usage, error) {
	return chatUsageValue(usageVal)
}

// DecodeResponseUsage decodes an OpenAI Responses usage JSON object into wire.Usage.
func DecodeResponseUsage(usageVal oif.Value) (*wire.Usage, error) {
	return responseUsageValue(usageVal)
}

func chatUsageValue(usageVal oif.Value) (*wire.Usage, error) {
	if usageVal.Kind() == oif.Absent || usageVal.Kind() == oif.Null {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, &wire.ProtocolError{Detail: "usage is not an object"}
	}
	promptVal, hasPrompt := usageVal.Lookup("prompt_tokens")
	compVal, hasComp := usageVal.Lookup("completion_tokens")
	if !hasPrompt || promptVal.Kind() == oif.Null || !hasComp || compVal.Kind() == oif.Null {
		return nil, nil
	}
	u := &wire.Usage{}
	var ok bool
	if u.InputTokens, ok = wire.Count(promptVal); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.prompt_tokens is not a non-negative integer"}
	}
	if u.OutputTokens, ok = wire.Count(compVal); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.completion_tokens is not a non-negative integer"}
	}
	if total, present := usageVal.Lookup("total_tokens"); present && total.Kind() != oif.Null {
		if value, valid := wire.Count(total); valid {
			u.TotalTokens = value
		} else {
			if u.OutputTokens > math.MaxInt64-u.InputTokens {
				return nil, &wire.ProtocolError{Detail: "usage token total overflows"}
			}
			u.TotalTokens = u.InputTokens + u.OutputTokens
		}
	} else {
		if u.OutputTokens > math.MaxInt64-u.InputTokens {
			return nil, &wire.ProtocolError{Detail: "usage token total overflows"}
		}
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if details, present := usageVal.Lookup("prompt_tokens_details"); present && details.Kind() != oif.Null {
		if details.Kind() != oif.Object {
			return nil, &wire.ProtocolError{Detail: "usage.prompt_tokens_details is not an object"}
		}
		if n, ok := wire.FieldCount(details, "cached_tokens"); ok {
			clamped := min(n, u.InputTokens)
			u.CachedInputTokens = &clamped
		}
		written, err := responseDetailValue(usageVal, "prompt_tokens_details", "cache_write_tokens", u.InputTokens-ptr.Value(u.CachedInputTokens))
		if err != nil {
			return nil, err
		}
		u.CacheWriteInputTokens = written
		if n, ok := wire.FieldCount(details, "audio_tokens"); ok {
			u.AudioInputTokens = &n
		}
	}
	if details, present := usageVal.Lookup("completion_tokens_details"); present && details.Kind() == oif.Object {
		if n, ok := wire.FieldCount(details, "audio_tokens"); ok {
			u.AudioOutputTokens = &n
		}
		if n, ok := wire.FieldCount(details, "reasoning_tokens"); ok {
			u.ReasoningTokens = new(min(n, u.OutputTokens))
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
	inVal, hasIn := usageVal.Lookup("input_tokens")
	outVal, hasOut := usageVal.Lookup("output_tokens")
	if !hasIn || inVal.Kind() == oif.Null || !hasOut || outVal.Kind() == oif.Null {
		return nil, nil
	}
	u := &wire.Usage{}
	var ok bool
	if u.InputTokens, ok = wire.Count(inVal); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.input_tokens is not a non-negative integer"}
	}
	if u.OutputTokens, ok = wire.Count(outVal); !ok {
		return nil, &wire.ProtocolError{Detail: "usage.output_tokens is not a non-negative integer"}
	}
	if total, present := usageVal.Lookup("total_tokens"); present && total.Kind() != oif.Null {
		if u.TotalTokens, ok = wire.Count(total); !ok {
			return nil, &wire.ProtocolError{Detail: "usage.total_tokens is not a non-negative integer"}
		}
	} else {
		if u.InputTokens > math.MaxInt64-u.OutputTokens {
			return nil, &wire.ProtocolError{Detail: "usage token total is out of range"}
		}
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	var err error
	if u.CachedInputTokens, err = responseDetailValue(usageVal, "input_tokens_details", "cached_tokens", u.InputTokens); err != nil {
		return nil, err
	}
	if u.CacheWriteInputTokens, err = responseDetailValue(usageVal, "input_tokens_details", "cache_write_tokens", u.InputTokens-ptr.Value(u.CachedInputTokens)); err != nil {
		return nil, err
	}
	if u.ReasoningTokens, err = responseDetailValue(usageVal, "output_tokens_details", "reasoning_tokens", u.OutputTokens); err != nil {
		return nil, err
	}
	return u, nil
}

func responseDetailValue(usageVal oif.Value, parent, name string, limit int64) (*int64, error) {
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
	n, ok := wire.Count(val)
	if !ok {
		return nil, &wire.ProtocolError{Detail: "usage." + parent + "." + name + " is not a non-negative integer"}
	}
	return new(min(n, limit)), nil
}

func spliceChatFrame(raw string, root oif.Value, quotedRoute string, dropUsage bool) []byte {
	drop := ""
	if dropUsage {
		drop = "usage"
	}
	body := wire.SortedJSON(raw, root, "model", quotedRoute, false, drop)
	return wire.SSEFrame("", string(body))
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
