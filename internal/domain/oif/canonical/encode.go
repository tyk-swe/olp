package canonical

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

// Encode uses the validated source index, never float64 decoding. Numeric
// spelling is preserved, so distinct exact numbers cannot collide.
func Encode(v oif.Value) []byte {
	return encode(v, oif.Value{}, "", false)
}

// EncodeReplacing encodes v canonically while emitting replacement as a JSON
// string in place of the exact node target.
func EncodeReplacing(v, target oif.Value, replacement string) []byte {
	return encode(v, target, replacement, target.Kind() != oif.Absent)
}

func encode(v, target oif.Value, replacement string, hasTarget bool) []byte {
	var out bytes.Buffer
	start, end := v.Bounds()
	size := end - start
	if hasTarget {
		tStart, tEnd := target.Bounds()
		if tEnd > tStart {
			size -= tEnd - tStart
		}
		size += len(replacement) + 2
	}
	if size > 0 {
		out.Grow(size)
	}
	writeCanonical(&out, v, target, replacement, hasTarget)
	return out.Bytes()
}

func writeCanonicalString(out *bytes.Buffer, s string) {
	for i := range len(s) {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			encoded, _ := json.Marshal(s)
			out.Write(encoded)
			return
		}
	}
	out.WriteByte('"')
	out.WriteString(s)
	out.WriteByte('"')
}

func writeCanonical(out *bytes.Buffer, v, target oif.Value, replacement string, hasTarget bool) {
	if hasTarget && v == target {
		writeCanonicalString(out, replacement)
		return
	}
	switch v.Kind() {
	case oif.Object:
		n := v.Len()
		out.WriteByte('{')
		if n == 1 {
			m := v.MemberAt(0)
			writeCanonicalString(out, m.Name)
			out.WriteByte(':')
			writeCanonical(out, m.Value, target, replacement, hasTarget)
		} else if n > 1 {
			var stack [16]oif.Member
			members := stack[:0]
			if n > len(stack) {
				members = make([]oif.Member, 0, n)
			}
			alreadySorted := true
			var prev string
			for i := range n {
				m := v.MemberAt(i)
				if i > 0 && prev > m.Name {
					alreadySorted = false
				}
				prev = m.Name
				members = append(members, m)
			}
			if !alreadySorted {
				slices.SortStableFunc(members, func(a, b oif.Member) int { return strings.Compare(a.Name, b.Name) })
			}
			for i, m := range members {
				if i > 0 {
					out.WriteByte(',')
				}
				writeCanonicalString(out, m.Name)
				out.WriteByte(':')
				writeCanonical(out, m.Value, target, replacement, hasTarget)
			}
		}
		out.WriteByte('}')
	case oif.Array:
		out.WriteByte('[')
		for i := range v.Len() {
			if i > 0 {
				out.WriteByte(',')
			}
			writeCanonical(out, v.Elem(i), target, replacement, hasTarget)
		}
		out.WriteByte(']')
	case oif.String:
		s, _ := v.Chars()
		writeCanonicalString(out, s)
	default:
		out.WriteString(v.Raw())
	}
}
