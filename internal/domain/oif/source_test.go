package oif

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestParseJSONPreservesNestedValuesAtNodeLimit(t *testing.T) {
	t.Parallel()
	const source = ` {"output":[{"text":"a\u0062"},null,{"values":[0,1,2],"ok":true}],"finish":true} `
	const nodeCount = 12
	doc, err := ParseJSON([]byte(source), Limits{MaxNodes: nodeCount})
	if err != nil {
		t.Fatal(err)
	}
	if doc.Raw() != source {
		t.Fatalf("source = %q, want %q", doc.Raw(), source)
	}
	for pointer, want := range map[string]string{
		"/output/0/text":     `"a\u0062"`,
		"/output/1":          "null",
		"/output/2/values":   "[0,1,2]",
		"/output/2/values/2": "2",
		"/output/2/ok":       "true",
		"/finish":            "true",
	} {
		value, ok := doc.Lookup(pointer)
		if !ok || value.Raw() != want {
			t.Errorf("lookup %q = %q, want %q", pointer, value.Raw(), want)
		}
	}
	_, limitErr := ParseJSONString(source, Limits{MaxNodes: nodeCount - 1})
	if problem, ok := errors.AsType[*SourceError](limitErr); !ok || problem.Code != "node_limit" {
		t.Fatalf("got %v, want node_limit", limitErr)
	}
}

func TestParseJSONDuplicateKeysAcrossMapThreshold(t *testing.T) {
	t.Parallel()
	makeObj := func(n int, dupKey string) string {
		var b strings.Builder
		b.WriteByte('{')
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`"k`)
			b.WriteString(strconv.Itoa(i))
			b.WriteString(`":`)
			b.WriteString(strconv.Itoa(i))
		}
		if dupKey != "" {
			b.WriteString(`,"`)
			b.WriteString(dupKey)
			b.WriteString(`":999`)
		}
		b.WriteByte('}')
		return b.String()
	}
	for _, tc := range []struct {
		name string
		raw  string
		dup  bool
	}{
		{"small-unique", makeObj(16, ""), false},
		{"small-dup", makeObj(15, "k0"), true},
		{"threshold-16-to-17-dup-first", makeObj(16, "k0"), true},
		{"threshold-16-to-17-dup-last", makeObj(16, "k15"), true},
		{"large-unique", makeObj(24, ""), false},
		{"large-dup", makeObj(24, "k20"), true},
		{"escaped-dup-small", `{"a":1,"\u0061":2}`, true},
		{"escaped-dup-large", `{"a":1,"k1":1,"k2":2,"k3":3,"k4":4,"k5":5,"k6":6,"k7":7,"k8":8,"k9":9,"k10":10,"k11":11,"k12":12,"k13":13,"k14":14,"k15":15,"\u0061":2}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseJSONString(tc.raw, Limits{})
			if tc.dup && err == nil {
				t.Fatalf("accepted duplicate key in %s", tc.raw)
			}
			if !tc.dup && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestParseJSONSWARUTF8AndSurrogatesAcrossAlignments(t *testing.T) {
	t.Parallel()
	for pad := range 9 {
		prefix := strings.Repeat("a", pad)
		if _, err := ParseJSONString(`{"s":"`+prefix+`é😀`+prefix+`"}`, Limits{}); err != nil {
			t.Fatalf("pad=%d valid UTF-8 rejected: %v", pad, err)
		}
		if _, err := ParseJSONString(`{"s":"`+prefix+"\xff"+`"}`, Limits{}); err == nil {
			t.Fatalf("pad=%d invalid UTF-8 accepted", pad)
		}
		for _, tc := range []struct {
			name string
			raw  string
			want string
		}{
			{"high", `{"s":"` + prefix + `\uD800"}`, prefix + "\uFFFD"},
			{"low", `{"s":"` + prefix + `\uDC00"}`, prefix + "\uFFFD"},
			{"high-then-char", `{"s":"` + prefix + `\uD800x"}`, prefix + "\uFFFDx"},
			{"high-then-high", `{"s":"` + prefix + `\uD800\uD801"}`, prefix + "\uFFFD\uFFFD"},
		} {
			doc, err := ParseJSONString(tc.raw, Limits{})
			if err != nil {
				t.Fatalf("pad=%d %s rejected: %v", pad, tc.name, err)
			}
			v, _ := doc.Root().Lookup("s")
			if text, ok := v.Text(); !ok || text != tc.want {
				t.Fatalf("pad=%d %s text = %q, want %q", pad, tc.name, text, tc.want)
			}
		}
		if _, err := ParseValidJSONString(`{"s":"`+prefix+`\uD800"}`, Limits{}); err != nil {
			t.Fatalf("pad=%d ParseValidJSONString rejected unpaired surrogate: %v", pad, err)
		}
	}
}

func TestParseJSONAllowDuplicateKeysAndLargeNodeDefault(t *testing.T) {
	t.Parallel()
	doc, err := ParseJSONString(`{"a":1,"b":2,"a":3}`, Limits{AllowDuplicateKeys: true})
	if err != nil {
		t.Fatalf("AllowDuplicateKeys failed: %v", err)
	}
	if v, ok := doc.Root().Lookup("a"); !ok || v.Raw() != "3" {
		t.Fatalf("Lookup(a) = (%q, %v), want 3", v.Raw(), ok)
	}
	if len(doc.Root().Members()) != 2 {
		t.Fatalf("Members() len = %d, want 2", len(doc.Root().Members()))
	}

	var b strings.Builder
	b.WriteString(`{"data":[`)
	for i := range 70000 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('0')
	}
	b.WriteString(`]}`)
	if _, err := ParseJSONString(b.String(), Limits{}); err != nil {
		t.Fatalf("70k-node payload rejected by default MaxNodes: %v", err)
	}
}

func TestReusableParserAcrossValidErrorAndLargeInputs(t *testing.T) {
	t.Parallel()
	var p Parser
	doc, err := p.parse(`{"a":[1,2],"b":"ok"}`, Limits{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := doc.Lookup("/b"); !ok || v.Raw() != `"ok"` {
		t.Fatalf("lookup /b = %q, %v", v.Raw(), ok)
	}
	if _, err := p.parse(`{"a":1,"a":2}`, Limits{}, true); err == nil {
		t.Fatal("expected duplicate key error")
	}
	var big strings.Builder
	big.WriteByte('[')
	for i := range 2100 {
		if i > 0 {
			big.WriteByte(',')
		}
		big.WriteByte('1')
	}
	big.WriteByte(']')
	if doc, err = p.parse(big.String(), Limits{}, true); err != nil || doc.Root().Len() != 2100 {
		t.Fatalf("large parse failed: len=%d err=%v", doc.Root().Len(), err)
	}
	buf := []byte(`{"x":"hello"}`)
	viewDoc, err := p.ParseBytesView(buf, Limits{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := viewDoc.Lookup("/x"); !ok || v.Raw() != `"hello"` {
		t.Fatalf("view lookup /x = %q, %v", v.Raw(), ok)
	}
}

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

func TestApplyAndApplySortedSurgicalBoundsAndUTF8(t *testing.T) {
	t.Parallel()
	src, err := ParseJSONString(`{"z":1,"nested":{"b":"old","keep":[10,20]},"drop":true}`, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	patched, err := ApplySorted(src, []Change{
		{Pointer: "/nested/b", Value: `"longer-value"`, Origin: IdentityBinding, Reason: "test"},
		{Pointer: "/drop", Remove: true, Origin: IdentityBinding, Reason: "test"},
		{Pointer: "/a", Value: `42`, Origin: IdentityBinding, Reason: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"a":42,"nested":{"b":"longer-value","keep":[10,20]},"z":1}`
	if patched.Raw() != want {
		t.Fatalf("got %s, want %s", patched.Raw(), want)
	}
	for _, key := range []string{"a", "nested", "z"} {
		ks, ke, vs, ve, ok := memberBounds(patched.Root(), key)
		if !ok || patched.Raw()[ks:ke] != `"`+key+`"` {
			t.Fatalf("member bounds %q mismatch: %q", key, patched.Raw()[ks:ke])
		}
		v, _ := patched.Root().Lookup(key)
		if patched.Raw()[vs:ve] != v.Raw() {
			t.Fatalf("value bounds %q = %q, want %q", key, patched.Raw()[vs:ve], v.Raw())
		}
	}
	rootReplaced, err := ApplySorted(src, []Change{
		{Pointer: "", Value: `{"z":1,"a":2}`, Origin: IdentityBinding, Reason: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rootReplaced.Raw() != `{"a":2,"z":1}` {
		t.Fatalf("ApplySorted root replacement = %s, want sorted", rootReplaced.Raw())
	}
	badKeyDoc, err := Apply(src, []Change{
		{Pointer: "/bad\xffkey", Value: `1`, Origin: IdentityBinding, Reason: "test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(badKeyDoc.Raw()) {
		t.Fatalf("Apply wrote invalid UTF-8 into document: %q", badKeyDoc.Raw())
	}
}

func memberBounds(v Value, name string) (keyStart, keyEnd, valStart, valEnd int, ok bool) {
	for i := range v.Len() {
		key, ks, ke, vs, ve, _ := v.MemberEntry(i)
		if key == name {
			return ks, ke, vs, ve, true
		}
	}
	return 0, 0, 0, 0, false
}
