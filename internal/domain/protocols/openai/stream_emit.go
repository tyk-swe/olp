package openai

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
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

func sortedMemberOrder(root oif.Value, buf []int) []int {
	n := root.Len()
	var order []int
	if n <= len(buf) {
		order = buf[:n]
	} else {
		order = make([]int, n)
	}
	for i := range n {
		order[i] = i
	}
	for i := 1; i < n; i++ {
		cur := order[i]
		curName, _, _, _, _, _ := root.MemberEntry(cur)
		j := i - 1
		for j >= 0 {
			prevName, _, _, _, _, _ := root.MemberEntry(order[j])
			if prevName <= curName {
				break
			}
			order[j+1] = order[j]
			j--
		}
		order[j+1] = cur
	}
	return order
}

func spliceChatFrame(raw string, root oif.Value, quotedRoute string, dropUsage bool) []byte {
	hasNewline := strings.IndexByte(raw, '\n') >= 0 || strings.IndexByte(raw, '\r') >= 0
	buf := emitSortedObject(raw, root, "model", quotedRoute, false, dropUsage, true)
	if !hasNewline {
		return buf
	}
	return compactSSEData(buf[6 : len(buf)-2])
}

func spliceModelBody(raw string, root oif.Value, quotedRoute string, setIfAbsent bool) []byte {
	return emitSortedObject(raw, root, "model", quotedRoute, setIfAbsent, false, false)
}

func emitSortedObject(raw string, root oif.Value, replaceKey, replacement string, setIfAbsent, dropUsage, sseWrap bool) []byte {
	const maxPrealloc = 16 << 20
	var stack [16]int
	order := sortedMemberOrder(root, stack[:])
	rawCap := len(raw)
	if rawCap > maxPrealloc {
		rawCap = maxPrealloc
	}
	repCap := len(replacement)
	if repCap > maxPrealloc {
		repCap = maxPrealloc
	}
	extra := repCap + 16
	if sseWrap {
		extra += 8
	}
	out := make([]byte, 0, rawCap+extra)
	if sseWrap {
		out = append(out, "data: "...)
	}
	out = append(out, '{')
	first := true
	inserted := !setIfAbsent
	for _, idx := range order {
		name, keyStart, keyEnd, valStart, valEnd, _ := root.MemberEntry(idx)
		if dropUsage && name == "usage" {
			continue
		}
		if !inserted && name > replaceKey {
			if !first {
				out = append(out, ',')
			}
			first = false
			out = append(out, '"')
			out = append(out, replaceKey...)
			out = append(out, `":`...)
			out = append(out, replacement...)
			inserted = true
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		out = append(out, raw[keyStart:keyEnd]...)
		out = append(out, ':')
		if name == replaceKey {
			out = append(out, replacement...)
			inserted = true
		} else {
			out = append(out, raw[valStart:valEnd]...)
		}
	}
	if !inserted {
		if !first {
			out = append(out, ',')
		}
		out = append(out, '"')
		out = append(out, replaceKey...)
		out = append(out, `":`...)
		out = append(out, replacement...)
	}
	out = append(out, '}')
	if sseWrap {
		out = append(out, '\n', '\n')
	}
	return out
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
