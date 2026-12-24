package canonical

import (
	"testing"

	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestCanonicalEncodingPreservesExactNumbersAndArrayOrder(t *testing.T) {
	t.Parallel()
	const want = `{"a":[{"b":"é","z":true},null,9007199254740993,1.00,1e+0,-0],"q\"":{}}`
	for _, raw := range []string{want, ` { "q\"":{}, "\u0061": [ {"z": true, "b":"\u00e9"}, null, 9007199254740993,1.00,1e+0,-0 ] } `} {
		doc, err := oif.ParseJSONString(raw, oif.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		first := doc.Root().MemberAt(0).Name
		if got := string(Encode(doc.Root())); got != want {
			t.Errorf("encoded %s, want %s", got, want)
		}
		if doc.Root().MemberAt(0).Name != first || doc.Raw() != raw {
			t.Fatal("encoding reordered source")
		}
	}
}

func TestEncodeReplacing(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		raw         string
		target      func(oif.Value) oif.Value
		replacement string
		wantJSON    string
	}{
		{
			name: "top_level_string_to_empty",
			raw:  `{"z":1.00,"input":"hello world","a":true}`,
			target: func(root oif.Value) oif.Value {
				v, _ := root.Lookup("input")
				return v
			},
			replacement: "",
			wantJSON:    `{"z":1.00,"input":"","a":true}`,
		},
		{
			name: "nested_block_preserves_duplicate_sibling_text",
			raw:  `{"messages":[{"role":"user","content":"same"},{"role":"user","content":[{"text":"same","type":"text"}]}],"temperature":1e+0}`,
			target: func(root oif.Value) oif.Value {
				msgs, _ := root.Lookup("messages")
				content, _ := msgs.Elem(1).Lookup("content")
				text, _ := content.Elem(0).Lookup("text")
				return text
			},
			replacement: "",
			wantJSON:    `{"messages":[{"role":"user","content":"same"},{"role":"user","content":[{"text":"","type":"text"}]}],"temperature":1e+0}`,
		},
		{
			name: "replacement_requires_json_escaping",
			raw:  `{"b":"orig","a":9007199254740993}`,
			target: func(root oif.Value) oif.Value {
				v, _ := root.Lookup("b")
				return v
			},
			replacement: "line1\n\"quoted\" <tag> & é",
			wantJSON:    `{"b":"line1\n\"quoted\" <tag> & é","a":9007199254740993}`,
		},
		{
			name: "root_value_replaced",
			raw:  `"original"`,
			target: func(root oif.Value) oif.Value {
				return root
			},
			replacement: "masked",
			wantJSON:    `"masked"`,
		},
		{
			name: "absent_target_leaves_document_unchanged",
			raw:  `{"z":1,"a":"keep"}`,
			target: func(oif.Value) oif.Value {
				return oif.Value{}
			},
			replacement: "ignored",
			wantJSON:    `{"z":1,"a":"keep"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc, err := oif.ParseJSONString(tc.raw, oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			wantDoc, err := oif.ParseJSONString(tc.wantJSON, oif.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			got := EncodeReplacing(doc.Root(), tc.target(doc.Root()), tc.replacement)
			want := Encode(wantDoc.Root())
			if string(got) != string(want) {
				t.Fatalf("got %s, want %s", got, want)
			}
		})
	}

	t.Run("zero_value_not_matched", func(t *testing.T) {
		t.Parallel()
		if got := Encode(oif.Value{}); len(got) != 0 {
			t.Fatalf("Encode(zero) = %q, want empty", got)
		}
		if got := EncodeReplacing(oif.Value{}, oif.Value{}, "masked"); len(got) != 0 {
			t.Fatalf("EncodeReplacing(zero, zero) = %q, want empty", got)
		}
	})
}
