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
	var out bytes.Buffer
	writeCanonical(&out, v)
	return out.Bytes()
}

func writeCanonical(out *bytes.Buffer, v oif.Value) {
	switch v.Kind() {
	case oif.Object:
		members := v.Members()
		slices.SortStableFunc(members, func(a, b oif.Member) int { return strings.Compare(a.Name, b.Name) })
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
	case oif.Array:
		out.WriteByte('[')
		for i, item := range v.Elements() {
			if i > 0 {
				out.WriteByte(',')
			}
			writeCanonical(out, item)
		}
		out.WriteByte(']')
	case oif.String:
		s, _ := v.Text()
		b, _ := json.Marshal(s)
		out.Write(b)
	default:
		out.WriteString(v.Raw())
	}
}
