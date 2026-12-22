package oif

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
)

func BenchmarkApplySorted(b *testing.B) {
	for _, size := range []int{1000, 4000, 8000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			var input strings.Builder
			input.WriteString(`{"model":"m"`)
			for _, key := range rand.New(rand.NewPCG(8, 1)).Perm(size) {
				fmt.Fprintf(&input, `,"key%06d":%d`, key, key)
			}
			input.WriteByte('}')
			doc, err := ParseJSONString(input.String(), Limits{})
			if err != nil {
				b.Fatal(err)
			}
			changes := []Change{{Pointer: "/model", Value: `"target"`, Origin: IdentityBinding, Reason: "route"}}
			for b.Loop() {
				if _, err := ApplySorted(doc, changes); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkApplyMessageEdit(b *testing.B) {
	const message = `{"role":"user","content":[{"type":"text","text":"hello"}]}`
	doc, err := ParseJSONString(`{"messages":[`+strings.Repeat(message+",", 999)+message+`]}`, Limits{})
	if err != nil {
		b.Fatal(err)
	}
	changes := []Change{{Pointer: "/messages/999/content/0/text", Value: `"updated"`, Origin: ExplicitTransform, Reason: "edit"}}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := Apply(doc, changes); err != nil {
			b.Fatal(err)
		}
	}
}
