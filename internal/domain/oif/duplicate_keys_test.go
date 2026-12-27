package oif

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func assertNoDuplicateKeysStrict(t *testing.T, raw string) Document {
	t.Helper()
	strictDoc, err := ParseJSONString(raw, Limits{})
	if err != nil {
		t.Fatalf("strict re-parse failed on %q: %v", raw, err)
	}
	return strictDoc
}

func TestParseDuplicateKeysNormalization(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		input     string
		wantRaw   string
		lookups   map[string]string
		fieldWant map[string]string
	}{
		{
			name:    "top-level duplicate",
			input:   `{"model":"first","max_tokens":10,"model":"second"}`,
			wantRaw: `{"model":"second","max_tokens":10}`,
			lookups: map[string]string{
				"/model":      `"second"`,
				"/max_tokens": "10",
			},
			fieldWant: map[string]string{
				"model":      `"second"`,
				"max_tokens": "10",
			},
		},
		{
			name:    "nested object duplicate",
			input:   `{"stream_options":{"include_usage":false,"include_usage":true},"model":"m"}`,
			wantRaw: `{"stream_options":{"include_usage":true},"model":"m"}`,
			lookups: map[string]string{
				"/stream_options":               `{"include_usage":true}`,
				"/stream_options/include_usage": "true",
				"/model":                        `"m"`,
			},
			fieldWant: map[string]string{
				"stream_options": `{"include_usage":true}`,
				"model":          `"m"`,
			},
		},
		{
			name:    "duplicate inside array element object",
			input:   `{"messages":[{"role":"user","content":"old","content":"new"}]}`,
			wantRaw: `{"messages":[{"role":"user","content":"new"}]}`,
			lookups: map[string]string{
				"/messages/0":         `{"role":"user","content":"new"}`,
				"/messages/0/role":    `"user"`,
				"/messages/0/content": `"new"`,
			},
			fieldWant: map[string]string{
				"messages": `[{"role":"user","content":"new"}]`,
			},
		},
		{
			name:    "duplicate inside shadowed value",
			input:   `{"meta":{"x":1,"x":2},"meta":{"y":3}}`,
			wantRaw: `{"meta":{"y":3}}`,
			lookups: map[string]string{
				"/meta":   `{"y":3}`,
				"/meta/y": "3",
			},
			fieldWant: map[string]string{
				"meta": `{"y":3}`,
			},
		},
		{
			name:    "escaped and unescaped duplicate key",
			input:   `{"\u0061":1,"a":2,"\u0062":3,"\u0062":4}`,
			wantRaw: `{"a":2,"\u0062":4}`,
			lookups: map[string]string{
				"/a": "2",
				"/b": "4",
			},
			fieldWant: map[string]string{
				"a": "2",
				"b": "4",
			},
		},
		{
			name:    "three occurrences with empty containers",
			input:   `{"k":{},"k":[],"k":{"inner":1,"inner":2}}`,
			wantRaw: `{"k":{"inner":2}}`,
			lookups: map[string]string{
				"/k":       `{"inner":2}`,
				"/k/inner": "2",
			},
			fieldWant: map[string]string{
				"k": `{"inner":2}`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			limits := Limits{AllowDuplicateKeys: true}

			checkDoc := func(label string, doc Document) {
				t.Helper()
				if doc.Raw() != tc.wantRaw {
					t.Errorf("%s Document.Raw() = %q, want %q", label, doc.Raw(), tc.wantRaw)
				}
				if string(doc.Bytes()) != tc.wantRaw {
					t.Errorf("%s Document.Bytes() = %q, want %q", label, string(doc.Bytes()), tc.wantRaw)
				}
				if doc.Root().Raw() != tc.wantRaw {
					t.Errorf("%s Root.Raw() = %q, want %q", label, doc.Root().Raw(), tc.wantRaw)
				}
				if string(doc.Root().Bytes()) != tc.wantRaw {
					t.Errorf("%s Root.Bytes() = %q, want %q", label, string(doc.Root().Bytes()), tc.wantRaw)
				}
				assertNoDuplicateKeysStrict(t, doc.Raw())

				for ptr, want := range tc.lookups {
					v, ok := doc.Lookup(ptr)
					if !ok || v.Raw() != want {
						t.Errorf("%s Lookup(%q) = (%q, %t), want (%q, true)", label, ptr, v.Raw(), ok, want)
					}
					if string(v.Bytes()) != want {
						t.Errorf("%s Lookup(%q).Bytes() = %q, want %q", label, ptr, string(v.Bytes()), want)
					}
				}

				fields := doc.FieldsWithout()
				if len(fields) != len(tc.fieldWant) {
					t.Fatalf("%s FieldsWithout() len = %d, want %d: %v", label, len(fields), len(tc.fieldWant), fields)
				}
				for k, want := range tc.fieldWant {
					if got := string(fields[k]); got != want {
						t.Errorf("%s FieldsWithout()[%q] = %q, want %q", label, k, got, want)
					}
					v, ok := doc.Root().Lookup(k)
					if !ok || v.Raw() != want {
						t.Errorf("%s Root.Lookup(%q) = (%q, %t), want (%q, true)", label, k, v.Raw(), ok, want)
					}
				}

				members := doc.Root().Members()
				if len(members) != len(tc.fieldWant) {
					t.Fatalf("%s Root.Members() len = %d, want %d", label, len(members), len(tc.fieldWant))
				}
				for i, m := range members {
					if got := m.Value.Raw(); got != tc.fieldWant[m.Name] {
						t.Errorf("%s Members()[%d] (%q) = %q, want %q", label, i, m.Name, got, tc.fieldWant[m.Name])
					}
					at := doc.Root().MemberAt(i)
					if at.Name != m.Name || at.Value.Raw() != m.Value.Raw() {
						t.Errorf("%s MemberAt(%d) mismatch: got (%q, %q)", label, i, at.Name, at.Value.Raw())
					}
					name, ks, ke, vs, ve, val := doc.Root().MemberEntry(i)
					if name != m.Name || val.Raw() != m.Value.Raw() || doc.Raw()[vs:ve] != m.Value.Raw() || ks >= ke {
						t.Errorf("%s MemberEntry(%d) mismatch: name=%q key=[%d:%d] val=[%d:%d]", label, i, name, ks, ke, vs, ve)
					}
				}
			}

			doc, err := ParseJSON([]byte(tc.input), limits)
			if err != nil {
				t.Fatalf("ParseJSON: %v", err)
			}
			checkDoc("ParseJSON", doc)

			docStr, err := ParseJSONString(tc.input, limits)
			if err != nil {
				t.Fatalf("ParseJSONString: %v", err)
			}
			checkDoc("ParseJSONString", docStr)

			docValid, err := ParseValidJSONString(tc.input, limits)
			if err != nil {
				t.Fatalf("ParseValidJSONString: %v", err)
			}
			checkDoc("ParseValidJSONString", docValid)

			var p Parser
			docReusable, err := p.ParseValidString(tc.input, limits)
			if err != nil {
				t.Fatalf("Parser.ParseValidString: %v", err)
			}
			checkDoc("Parser.ParseValidString", docReusable)

			docView, err := p.ParseBytesView([]byte(tc.input), limits, true)
			if err != nil {
				t.Fatalf("Parser.ParseBytesView: %v", err)
			}
			checkDoc("Parser.ParseBytesView", docView)

			// Verify Parser reuse with a subsequent duplicate-free document preserves bytes verbatim.
			const clean = `{ "a" : 1e2 , "b" : true }`
			docClean, err := p.ParseValidString(clean, limits)
			if err != nil {
				t.Fatalf("Parser.ParseValidString(clean): %v", err)
			}
			if docClean.Raw() != clean {
				t.Fatalf("Parser reuse did not preserve duplicate-free raw: got %q, want %q", docClean.Raw(), clean)
			}
		})
	}
}

func TestParseDuplicateKeysLargeObjectSeenMap(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteByte('{')
	for i := range 24 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"k%02d":%d`, i, i)
	}
	b.WriteString(`,"k05":500,"k20":2000}`)

	doc, err := ParseJSONString(b.String(), Limits{AllowDuplicateKeys: true})
	if err != nil {
		t.Fatalf("ParseJSONString: %v", err)
	}
	assertNoDuplicateKeysStrict(t, doc.Raw())
	if v, ok := doc.Root().Lookup("k05"); !ok || v.Raw() != "500" {
		t.Fatalf("k05 = (%q, %t), want (500, true)", v.Raw(), ok)
	}
	if v, ok := doc.Root().Lookup("k20"); !ok || v.Raw() != "2000" {
		t.Fatalf("k20 = (%q, %t), want (2000, true)", v.Raw(), ok)
	}
	if doc.Root().Len() != 24 {
		t.Fatalf("Root.Len() = %d, want 24", doc.Root().Len())
	}
}

func TestParseDuplicateKeysStrictRejectedWithoutLeakingContent(t *testing.T) {
	t.Parallel()
	const secretKey = "super_secret_key_name"
	const secretVal = "super_secret_token_value"
	raw := fmt.Sprintf(`{%q:%q,%q:"second"}`, secretKey, secretVal, secretKey)

	_, err := ParseJSONString(raw, Limits{})
	if err == nil {
		t.Fatal("expected duplicate_key error in strict mode")
	}
	var srcErr *SourceError
	if !errors.As(err, &srcErr) || srcErr.Code != "duplicate_key" {
		t.Fatalf("expected SourceError{Code: duplicate_key}, got %v", err)
	}
	msg := err.Error()
	if strings.Contains(msg, secretKey) || strings.Contains(msg, secretVal) {
		t.Fatalf("SourceError leaked source text or key name: %q", msg)
	}
}

func TestDuplicateFreePreservesBytesVerbatim(t *testing.T) {
	t.Parallel()
	const input = "  { \"z\" : 1e2 ,\n\t\"a\" : [ true , null , \"\\u0041\" ] }  "
	doc, err := ParseJSONString(input, Limits{AllowDuplicateKeys: true})
	if err != nil {
		t.Fatalf("ParseJSONString: %v", err)
	}
	if doc.Raw() != input {
		t.Fatalf("duplicate-free raw modified: got %q, want %q", doc.Raw(), input)
	}
}

func TestNormalizeDocumentEnforcesLimits(t *testing.T) {
	t.Parallel()
	doc, err := ParseJSONString(`{"a":1,"b":{"c":2},"a":3}`, Limits{AllowDuplicateKeys: true})
	if err != nil {
		t.Fatalf("ParseJSONString: %v", err)
	}
	t.Run("byte_limit", func(t *testing.T) {
		t.Parallel()
		src := *doc.data
		src.limits = Limits{MaxBytes: 5, MaxDepth: 128, MaxNodes: 1024}
		_, err := normalizeDocument(&src)
		var srcErr *SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "byte_limit" {
			t.Fatalf("got %v, want byte_limit", err)
		}
	})
	t.Run("depth_limit", func(t *testing.T) {
		t.Parallel()
		src := *doc.data
		src.limits = Limits{MaxBytes: 1024, MaxDepth: 1, MaxNodes: 1024}
		_, err := normalizeDocument(&src)
		var srcErr *SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "depth_limit" {
			t.Fatalf("got %v, want depth_limit", err)
		}
	})
	t.Run("node_limit", func(t *testing.T) {
		t.Parallel()
		src := *doc.data
		src.limits = Limits{MaxBytes: 1024, MaxDepth: 128, MaxNodes: 2}
		_, err := normalizeDocument(&src)
		var srcErr *SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "node_limit" {
			t.Fatalf("got %v, want node_limit", err)
		}
	})
}

func TestApplyAndApplySortedDuplicateKeys(t *testing.T) {
	t.Parallel()

	t.Run("empty Apply and ApplySorted emit no duplicate keys", func(t *testing.T) {
		t.Parallel()
		doc, err := ParseJSONString(`{"model":"a","nested":{"x":1,"x":2},"model":"b"}`, Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := Apply(doc, nil)
		if err != nil {
			t.Fatal(err)
		}
		assertNoDuplicateKeysStrict(t, got.Raw())
		if got.Raw() != `{"model":"b","nested":{"x":2}}` {
			t.Fatalf("Apply(nil) = %q", got.Raw())
		}

		sorted, err := ApplySorted(doc, nil)
		if err != nil {
			t.Fatal(err)
		}
		assertNoDuplicateKeysStrict(t, sorted.Raw())
		if sorted.Raw() != `{"model":"b","nested":{"x":2}}` {
			t.Fatalf("ApplySorted(nil) = %q", sorted.Raw())
		}
	})

	t.Run("ApplySorted patches top-level and nested fields without leaking duplicates", func(t *testing.T) {
		t.Parallel()
		doc, err := ParseJSONString(`{"model":"old","model":"real","stream_options":{"include_usage":false,"include_usage":true},"messages":[{"role":"user","content":"a","content":"b"}]}`, Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ApplySorted(doc, []Change{
			{Pointer: "/model", Value: `"upstream"`, Origin: IdentityBinding, Reason: "route"},
			{Pointer: "/stream_options/extra", Value: `1`, Origin: ExplicitTransform, Reason: "add"},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertNoDuplicateKeysStrict(t, got.Raw())
		if v, ok := got.Lookup("/model"); !ok || v.Raw() != `"upstream"` {
			t.Fatalf("/model = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := got.Lookup("/stream_options/include_usage"); !ok || v.Raw() != "true" {
			t.Fatalf("/stream_options/include_usage = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := got.Lookup("/messages/0/content"); !ok || v.Raw() != `"b"` {
			t.Fatalf("/messages/0/content = (%q, %t)", v.Raw(), ok)
		}
	})

	t.Run("Change.Value with duplicate keys is normalized under AllowDuplicateKeys", func(t *testing.T) {
		t.Parallel()
		doc, err := ParseJSONString(`{"a":1,"b":2}`, Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := ApplySorted(doc, []Change{
			{Pointer: "/a", Value: `{"x":1,"x":2,"y":{"z":3,"z":4}}`, Origin: ExplicitTransform, Reason: "replace"},
		})
		if err != nil {
			t.Fatal(err)
		}
		assertNoDuplicateKeysStrict(t, got.Raw())
		const want = `{"a":{"x":2,"y":{"z":4}},"b":2}`
		if got.Raw() != want {
			t.Fatalf("got %q, want %q", got.Raw(), want)
		}
		if v, ok := got.Lookup("/a/x"); !ok || v.Raw() != "2" {
			t.Fatalf("/a/x = (%q, %t)", v.Raw(), ok)
		}
		if v, ok := got.Lookup("/a/y/z"); !ok || v.Raw() != "4" {
			t.Fatalf("/a/y/z = (%q, %t)", v.Raw(), ok)
		}
	})

	t.Run("root Change.Value with duplicate keys is normalized", func(t *testing.T) {
		t.Parallel()
		doc, err := ParseJSONString(`{"a":1}`, Limits{AllowDuplicateKeys: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, sorted := range []bool{false, true} {
			var got Document
			change := []Change{{Pointer: "", Value: `{"z":1,"a":2,"z":3}`, Origin: ExplicitTransform, Reason: "replace root"}}
			if sorted {
				got, err = ApplySorted(doc, change)
			} else {
				got, err = Apply(doc, change)
			}
			if err != nil {
				t.Fatalf("sorted=%t: %v", sorted, err)
			}
			assertNoDuplicateKeysStrict(t, got.Raw())
			if v, ok := got.Lookup("/z"); !ok || v.Raw() != "3" {
				t.Fatalf("sorted=%t /z = (%q, %t)", sorted, v.Raw(), ok)
			}
		}
	})

	t.Run("Change.Value with duplicate keys is rejected under strict limits", func(t *testing.T) {
		t.Parallel()
		doc, err := ParseJSONString(`{"a":1}`, Limits{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = Apply(doc, []Change{
			{Pointer: "/a", Value: `{"x":1,"x":2}`, Origin: ExplicitTransform, Reason: "replace"},
		})
		var srcErr *SourceError
		if !errors.As(err, &srcErr) || srcErr.Code != "duplicate_key" {
			t.Fatalf("got %v, want duplicate_key", err)
		}
	})
}

func TestValueLookupLastKeyWinsInvariant(t *testing.T) {
	t.Parallel()
	// Defensively verify Value.Lookup returns the last matching member even if
	// a document's member slice ever contained duplicate entries.
	raw := `{"k":1,"k":2}`
	d := &document{
		raw: raw,
		nodes: []node{
			{start: 0, end: int32(len(raw)), childStart: 0, childLen: 2, kind: Object},
			{start: 5, end: 6, kind: Number},
			{start: 11, end: 12, kind: Number},
		},
		members: []member{
			{name: "k", keyStart: 1, keyEnd: 4, index: 1},
			{name: "k", keyStart: 7, keyEnd: 10, index: 2},
		},
	}
	doc := Document{d}
	v, ok := doc.Root().Lookup("k")
	if !ok || v.Raw() != "2" {
		t.Fatalf("Root.Lookup(k) = (%q, %t), want (2, true)", v.Raw(), ok)
	}
	fields := doc.FieldsWithout()
	if got := string(fields["k"]); got != "2" {
		t.Fatalf("FieldsWithout()[k] = %q, want 2", got)
	}
}
