package wire

import (
	"bytes"
	"encoding/json"
	"math"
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

func ChatContentText(v oif.Value) (string, bool) {
	switch v.Kind() {
	case oif.Absent, oif.Null:
		return "", true
	case oif.String:
		return v.Text()
	case oif.Array:
		var out strings.Builder
		for i := range v.Len() {
			elem := v.Elem(i)
			switch elem.Kind() {
			case oif.String:
				if text, ok := elem.Text(); ok {
					out.WriteString(text)
				}
			case oif.Object:
				if text, ok := FieldString(elem, "text"); ok {
					out.WriteString(text)
				}
			}
		}
		return out.String(), true
	default:
		return "", false
	}
}

func ParseIntegralInt64(raw json.RawMessage) (int64, bool) {
	return parseExactIntegral(string(bytes.TrimSpace(raw)))
}

func parseExactIntegral(text string) (int64, bool) {
	if len(text) == 0 {
		return 0, false
	}
	if len(text) == 1 && text[0] >= '0' && text[0] <= '9' {
		return int64(text[0] - '0'), true
	}
	neg := text[0] == '-'
	s := text
	if neg {
		s = s[1:]
	}
	if len(s) == 0 {
		return 0, false
	}
	if !strings.ContainsAny(s, ".eE") {
		if (len(s) > 1 && s[0] == '0') || s[0] < '0' || s[0] > '9' {
			return 0, false
		}
		n, err := strconv.ParseInt(text, 10, 64)
		return n, err == nil
	}
	exp := 0
	hasExp := false
	expOverflow := false
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		hasExp = true
		expStr := s[i+1:]
		s = s[:i]
		expDigits := expStr
		if len(expDigits) > 0 && (expDigits[0] == '+' || expDigits[0] == '-') {
			expDigits = expDigits[1:]
		}
		if len(expDigits) == 0 {
			return 0, false
		}
		for j := range len(expDigits) {
			if expDigits[j] < '0' || expDigits[j] > '9' {
				return 0, false
			}
		}
		parsedExp, err := strconv.Atoi(expStr)
		if err != nil {
			expOverflow = true
		} else {
			exp = parsedExp
		}
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if len(intPart) == 0 || (len(intPart) > 1 && intPart[0] == '0') || (hasDot && len(fracPart) == 0) {
		return 0, false
	}
	for i := range len(intPart) {
		if intPart[i] < '0' || intPart[i] > '9' {
			return 0, false
		}
	}
	for i := range len(fracPart) {
		if fracPart[i] < '0' || fracPart[i] > '9' {
			return 0, false
		}
	}
	digits := intPart + fracPart
	if strings.TrimLeft(digits, "0") == "" {
		return 0, true
	}
	if hasExp && (expOverflow || exp < -len(intPart) || exp > 20+len(fracPart)) {
		return 0, false
	}
	shift := exp - len(fracPart)
	if shift < 0 {
		cut := len(digits) + shift
		if cut < 0 {
			return 0, false
		}
		for i := cut; i < len(digits); i++ {
			if digits[i] != '0' {
				return 0, false
			}
		}
		digits = digits[:cut]
		shift = 0
	}
	digits = strings.TrimLeft(digits, "0")
	if digits == "" {
		return 0, true
	}
	if shift > 19 || len(digits)+shift > 19 {
		return 0, false
	}
	var buf [20]byte
	pos := 0
	if neg {
		buf[pos] = '-'
		pos++
	}
	pos += copy(buf[pos:], digits)
	for range shift {
		buf[pos] = '0'
		pos++
	}
	n, err := strconv.ParseInt(string(buf[:pos]), 10, 64)
	return n, err == nil
}

func ParseCount(raw string) (int64, bool) {
	n, ok := parseExactIntegral(raw)
	return n, ok && n >= 0
}

func IsOne(raw string) bool {
	n, ok := ParseCount(raw)
	return ok && n == 1
}

func Count(v oif.Value) (int64, bool) {
	if v.Kind() != oif.Number {
		return 0, false
	}
	return ParseCount(v.Raw())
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
	n, ok := ParseCount(v.Raw())
	if !ok || n > math.MaxInt {
		return 0, false
	}
	return int(n), true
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
