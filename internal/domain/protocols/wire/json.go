package wire

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

const hexDigits = "0123456789abcdef"

func QuoteJSON(s string) string {
	return string(AppendJSONString(make([]byte, 0, len(s)+2), s))
}

func Field(v oif.Value, name string) oif.Value {
	out, _ := v.Lookup(name)
	return out
}

func Present(v oif.Value) bool {
	return v.Kind() != oif.Absent && v.Kind() != oif.Null
}

func String(v oif.Value) (string, bool) {
	if v.Kind() != oif.String {
		return "", false
	}
	return v.Chars()
}

func FieldString(obj oif.Value, name string) (string, bool) {
	return String(Field(obj, name))
}

func StringValue(v oif.Value) string {
	text, _ := v.Chars()
	return text
}

func Count(v oif.Value) (int64, bool) {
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

func FieldCount(obj oif.Value, name string) (int64, bool) {
	v := Field(obj, name)
	if !Present(v) {
		return 0, false
	}
	return Count(v)
}

func Position(v oif.Value) (int, bool) {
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

func SSEFrame(event, payload string) []byte {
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

func AppendJSONString(dst []byte, s string) []byte {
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

func memberOrder(root oif.Value) []int {
	var stack [16]int
	n := root.Len()
	order := stack[:]
	if n > len(stack) {
		order = make([]int, n)
	} else {
		order = order[:n]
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

func SortedJSON(raw string, root oif.Value, replaceKey, replacement string, setIfAbsent bool, dropKey string) []byte {
	out := make([]byte, 0, len(raw)+len(replacement)+16)
	return AppendSortedJSON(out, raw, root, replaceKey, replacement, setIfAbsent, dropKey)
}

func AppendSortedJSON(out []byte, raw string, root oif.Value, replaceKey, replacement string, setIfAbsent bool, dropKey string) []byte {
	order := memberOrder(root)
	out = append(out, '{')
	first := true
	inserted := !setIfAbsent || replaceKey == ""
	for _, idx := range order {
		name, keyStart, keyEnd, valStart, valEnd, _ := root.MemberEntry(idx)
		if dropKey != "" && name == dropKey {
			continue
		}
		if !inserted && name > replaceKey {
			if !first {
				out = append(out, ',')
			}
			first = false
			out = AppendJSONString(out, replaceKey)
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
		out = AppendJSONString(out, replaceKey)
		out = append(out, ':')
		out = append(out, replacement...)
	}
	return append(out, '}')
}
