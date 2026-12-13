package oif

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// EncodeCanonical serializes v from the validated source index without float64
// decoding so distinct exact numeric spellings never collide.
func EncodeCanonical(v Value) []byte {
	var out bytes.Buffer
	writeCanonical(&out, v)
	return out.Bytes()
}

func writeCanonical(out *bytes.Buffer, v Value) {
	switch v.Kind() {
	case Object:
		members := v.Members()
		slices.SortStableFunc(members, func(a, b Member) int { return strings.Compare(a.Name, b.Name) })
		out.WriteByte('{')
		for i, m := range members {
			if i > 0 {
				out.WriteByte(',')
			}
			name, _ := json.Marshal(m.Name)
			out.Write(name)
			out.WriteByte(':')
			writeCanonical(out, m.Value)
		}
		out.WriteByte('}')
	case Array:
		out.WriteByte('[')
		for i, item := range v.Elements() {
			if i > 0 {
				out.WriteByte(',')
			}
			writeCanonical(out, item)
		}
		out.WriteByte(']')
	case String:
		s, _ := v.Text()
		b, _ := json.Marshal(s)
		out.Write(b)
	default:
		out.WriteString(v.Raw())
	}
}
