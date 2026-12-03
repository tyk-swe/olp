package protocols

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
)

const hexDigits = "0123456789abcdef"

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		dst = append(dst, s[start:i]...)
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f])
		}
		start = i + 1
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

func quoteJSONString(s string) string {
	return string(appendJSONString(make([]byte, 0, len(s)+2), s))
}

func valueStr(v oif.Value) string {
	text, _ := v.Chars()
	return text
}

func valueCount(v oif.Value) (int64, bool) {
	if v.Kind() != oif.Number {
		return 0, false
	}
	raw := v.Raw()
	if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '9' {
		return int64(raw[0] - '0'), true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	return n, err == nil && n >= 0
}

func valuePosition(v oif.Value) (int, bool) {
	if v.Kind() != oif.Number {
		return 0, false
	}
	raw := v.Raw()
	if len(raw) == 1 && raw[0] >= '0' && raw[0] <= '9' {
		return int(raw[0] - '0'), true
	}
	n, err := strconv.Atoi(raw)
	return n, err == nil && n >= 0
}

func sseFrameBytes(event, payload string) []byte {
	hasNewline := strings.IndexByte(payload, '\n') >= 0 || strings.IndexByte(payload, '\r') >= 0
	if !hasNewline {
		extra := 8
		if event != "" {
			extra += len(event) + 8
		}
		out := make([]byte, 0, len(payload)+extra)
		if event != "" {
			out = append(out, "event: "...)
			out = append(out, event...)
			out = append(out, '\n')
		}
		out = append(out, "data: "...)
		out = append(out, payload...)
		return append(out, '\n', '\n')
	}
	var compact bytes.Buffer
	compact.Grow(len(payload) + len(event) + 16)
	if event != "" {
		compact.WriteString("event: ")
		compact.WriteString(event)
		compact.WriteByte('\n')
	}
	compact.WriteString("data: ")
	if json.Compact(&compact, []byte(payload)) != nil {
		compact.Reset()
		if event != "" {
			compact.WriteString("event: ")
			compact.WriteString(event)
			compact.WriteByte('\n')
		}
		compact.WriteString("data: ")
		compact.WriteString(strings.ReplaceAll(payload, "\n", " "))
	}
	compact.WriteString("\n\n")
	return compact.Bytes()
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

func emitSortedObjectBytes(raw string, root oif.Value, replaceKey, replacement string, setIfAbsent bool) []byte {
	var stack [16]int
	order := sortedMemberOrder(root, stack[:])
	out := make([]byte, 0, len(raw)+len(replacement)+16)
	return appendSortedObject(out, raw, root, order, replaceKey, replacement, setIfAbsent)
}

func appendSortedObject(out []byte, raw string, root oif.Value, order []int, replaceKey, replacement string, setIfAbsent bool) []byte {
	out = append(out, '{')
	first := true
	inserted := !setIfAbsent || replaceKey == ""
	for _, idx := range order {
		name, keyStart, keyEnd, valStart, valEnd, _ := root.MemberEntry(idx)
		if !inserted && name > replaceKey {
			if !first {
				out = append(out, ',')
			}
			first = false
			out = appendJSONString(out, replaceKey)
			out = append(out, ':')
			out = append(out, replacement...)
			inserted = true
		}
		if !first {
			out = append(out, ',')
		}
		first = false
		out = append(out, raw[keyStart:keyEnd]...)
		out = append(out, ':')
		if replaceKey != "" && name == replaceKey {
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
		out = appendJSONString(out, replaceKey)
		out = append(out, ':')
		out = append(out, replacement...)
	}
	return append(out, '}')
}

func emitSortedObjectSSE(event, raw string, root oif.Value, replaceKey, replacement string, setIfAbsent bool) []byte {
	var stack [16]int
	order := sortedMemberOrder(root, stack[:])
	extra := len(replacement) + 24
	if event != "" {
		extra += len(event) + 8
	}
	out := make([]byte, 0, len(raw)+extra)
	if event != "" {
		out = append(out, "event: "...)
		out = append(out, event...)
		out = append(out, '\n')
	}
	out = append(out, "data: "...)
	dataStart := len(out)
	out = appendSortedObject(out, raw, root, order, replaceKey, replacement, setIfAbsent)
	if bytes.IndexByte(out[dataStart:], '\n') >= 0 || bytes.IndexByte(out[dataStart:], '\r') >= 0 {
		return sseFrameBytes(event, string(out[dataStart:]))
	}
	return append(out, '\n', '\n')
}

func spliceFieldBody(raw string, root oif.Value, fieldName, quotedValue string, setIfAbsent bool) []byte {
	return emitSortedObjectBytes(raw, root, fieldName, quotedValue, setIfAbsent)
}

func geminiUsageValue(usageVal oif.Value) (*wire.Usage, error) {
	if !presentValue(usageVal) {
		return nil, nil
	}
	if usageVal.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	for _, k := range [...]string{"promptTokenCount", "candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount", "cache_creation_input_tokens"} {
		if v := field(usageVal, k); presentValue(v) {
			if _, ok := valueCount(v); !ok {
				return nil, protocolError("invalid usage count")
			}
		}
	}
	i, hasIn := valueCount(field(usageVal, "promptTokenCount"))
	outVal := field(usageVal, "candidatesTokenCount")
	o, hasOut := valueCount(outVal)
	if hasIn && !presentValue(outVal) {
		hasOut = true
	}
	if !hasIn || !hasOut {
		return nil, nil
	}
	if i > math.MaxInt64-o {
		return nil, protocolError("usage count overflow")
	}
	u := &wire.Usage{InputTokens: i, OutputTokens: o, TotalTokens: i + o}
	if n, ok := valueCount(field(usageVal, "cachedContentTokenCount")); ok {
		if n > i {
			return nil, protocolError("cachedContentTokenCount exceeds promptTokenCount")
		}
		u.CachedInputTokens = &n
	}
	if n, ok := valueCount(field(usageVal, "thoughtsTokenCount")); ok {
		u.ReasoningTokens = &n
		if n > math.MaxInt64-u.InputTokens-u.OutputTokens {
			return nil, protocolError("usage count overflow")
		}
		u.OutputTokens += n
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	if n, ok := valueCount(field(usageVal, "totalTokenCount")); ok {
		u.TotalTokens = n
	}
	if tool := field(usageVal, "toolUsePromptTokenCount"); presentValue(tool) {
		n, ok := valueCount(tool)
		if !ok {
			return nil, protocolError("invalid usage count")
		}
		if err := addGeminiToolInput(u, n, presentValue(field(usageVal, "totalTokenCount"))); err != nil {
			return nil, err
		}
	}
	if err := geminiUsageDetailsValue(u, usageVal); err != nil {
		return nil, err
	}
	return u, nil
}

func geminiUsageDetailsValue(u *wire.Usage, usageVal oif.Value) error {
	details := [...]struct {
		name         string
		audio, image **int64
	}{
		{"promptTokensDetails", &u.AudioInputTokens, &u.ImageInputTokens},
		{"cacheTokensDetails", &u.CachedAudioInputTokens, &u.CachedImageInputTokens},
		{"candidatesTokensDetails", &u.AudioOutputTokens, &u.ImageOutputTokens},
		{"responseTokensDetails", &u.AudioOutputTokens, &u.ImageOutputTokens},
	}
	for _, slot := range details {
		arrVal := field(usageVal, slot.name)
		if !presentValue(arrVal) {
			continue
		}
		if arrVal.Kind() != oif.Array {
			return protocolError("invalid usage modality detail")
		}
		var audio, image int64
		for i := range arrVal.Len() {
			entry := arrVal.Elem(i)
			if entry.Kind() != oif.Object {
				return protocolError("invalid usage modality detail")
			}
			countVal := field(entry, "tokenCount")
			var tokenCount int64
			if presentValue(countVal) {
				n, ok := valueCount(countVal)
				if !ok {
					if countVal.Kind() == oif.Number {
						return protocolError("invalid usage count")
					}
					return protocolError("invalid usage modality detail")
				}
				tokenCount = n
			}
			modVal := field(entry, "modality")
			if presentValue(modVal) && modVal.Kind() != oif.String {
				return protocolError("invalid usage modality detail")
			}
			switch valueStr(modVal) {
			case "AUDIO":
				if tokenCount > math.MaxInt64-audio {
					return protocolError("usage count overflow")
				}
				audio += tokenCount
			case "IMAGE", "VIDEO":
				if tokenCount > math.MaxInt64-image {
					return protocolError("usage count overflow")
				}
				image += tokenCount
			}
		}
		if audio > 0 {
			a := audio
			*slot.audio = &a
		}
		if image > 0 {
			im := image
			*slot.image = &im
		}
	}
	return nil
}

func geminiGroundingQueriesValue(candidates oif.Value) (int64, error) {
	if !presentValue(candidates) {
		return 0, nil
	}
	if candidates.Kind() != oif.Array {
		return 0, protocolError("invalid candidates")
	}
	var queries int64
	for i := range candidates.Len() {
		cand := candidates.Elem(i)
		if cand.Kind() != oif.Object {
			return 0, protocolError("invalid candidates")
		}
		gm := field(cand, "groundingMetadata")
		if !presentValue(gm) {
			continue
		}
		if gm.Kind() != oif.Object {
			return 0, protocolError("invalid candidates")
		}
		q := field(gm, "webSearchQueries")
		if !presentValue(q) {
			continue
		}
		if q.Kind() != oif.Array {
			return 0, protocolError("invalid candidates")
		}
		queries += int64(q.Len())
	}
	return queries, nil
}

func bedrockUsageValue(u oif.Value) (*wire.Usage, error) {
	if !presentValue(u) {
		return nil, nil
	}
	if u.Kind() != oif.Object {
		return nil, protocolError("expected response object")
	}
	in, hasIn := valueCount(field(u, "inputTokens"))
	out, hasOut := valueCount(field(u, "outputTokens"))
	if !hasIn || !hasOut {
		return nil, protocolError("invalid Bedrock usage")
	}
	usage := &wire.Usage{InputTokens: in, OutputTokens: out}
	opt := func(key string) (*int64, error) {
		v := field(u, key)
		if !presentValue(v) {
			return nil, nil
		}
		n, ok := valueCount(v)
		if !ok {
			return nil, protocolError("invalid Bedrock cache usage")
		}
		return &n, nil
	}
	var err error
	if usage.CachedInputTokens, err = opt("cacheReadInputTokens"); err != nil {
		return nil, err
	}
	if usage.CacheWriteInputTokens, err = opt("cacheWriteInputTokens"); err != nil {
		return nil, err
	}
	if details := field(u, "cacheDetails"); presentValue(details) {
		if details.Kind() != oif.Array {
			return nil, protocolError("invalid Bedrock cache details")
		}
		seen5m, seen1h := false, false
		for i := range details.Len() {
			entry := details.Elem(i)
			if entry.Kind() != oif.Object {
				return nil, protocolError("invalid Bedrock cache detail")
			}
			ttl := valueStr(field(entry, "ttl"))
			if ttl != "5m" && ttl != "1h" {
				return nil, protocolError("unknown Bedrock cache TTL")
			}
			if (ttl == "5m" && seen5m) || (ttl == "1h" && seen1h) {
				return nil, protocolError("duplicate Bedrock cache TTL")
			}
			n, ok := valueCount(field(entry, "inputTokens"))
			if !ok {
				return nil, protocolError("invalid Bedrock cache usage")
			}
			if ttl == "5m" {
				seen5m = true
				usage.CacheWrite5MInputTokens = &n
			} else {
				seen1h = true
				usage.CacheWrite1HInputTokens = &n
			}
		}
	}
	val := func(v *int64) int64 {
		if v == nil {
			return 0
		}
		return *v
	}
	short, long := val(usage.CacheWrite5MInputTokens), val(usage.CacheWrite1HInputTokens)
	if short > math.MaxInt64-long {
		return nil, protocolError("Bedrock cache write detail exceeds total")
	}
	if usage.CacheWriteInputTokens == nil && (usage.CacheWrite5MInputTokens != nil || usage.CacheWrite1HInputTokens != nil) {
		return nil, protocolError("Bedrock cache write detail without total")
	}
	if short+long > val(usage.CacheWriteInputTokens) {
		return nil, protocolError("Bedrock cache write detail exceeds total")
	}
	read, write := val(usage.CachedInputTokens), val(usage.CacheWriteInputTokens)
	if read > math.MaxInt64-in || write > math.MaxInt64-in-read {
		return nil, protocolError("usage count overflow")
	}
	usage.InputTokens = in + read + write
	if n, ok := valueCount(field(u, "totalTokens")); ok {
		usage.TotalTokens = n
	} else if out > math.MaxInt64-usage.InputTokens {
		return nil, protocolError("usage count overflow")
	} else {
		usage.TotalTokens = usage.InputTokens + out
	}
	return usage, nil
}
