package jsonstr_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/jsonstr"
)

func TestIsPlainAndEncodingMatchJSONMarshal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		in    string
		plain bool
	}{
		{"empty", "", true},
		{"plain ASCII", "hello world 0123456789 !#$%'()*+,-./:;=?@[]^_`{|}~", true},
		{"boundary space and DEL", " \x7f", true},
		{"NUL control byte", "\x00", false},
		{"tab control byte", "a\tb", false},
		{"newline control byte", "a\nb", false},
		{"carriage return control byte", "a\rb", false},
		{"unit separator 0x1f", "a\x1fb", false},
		{"double quote", `a"b`, false},
		{"backslash", `a\b`, false},
		{"less than", "a<b", false},
		{"greater than", "a>b", false},
		{"ampersand", "a&b", false},
		{"UTF-8 accented", "café", false},
		{"UTF-8 CJK", "日本語", false},
		{"UTF-8 emoji", "ok 😀", false},
		{"UTF-8 line separator", "a\u2028b", false},
		{"UTF-8 paragraph separator", "a\u2029b", false},
		{"non-ASCII raw byte 0x80", "a\x80b", false},
		{"non-ASCII raw byte 0xff", "a\xffb", false},
	}

	for _, c := range cases {
		if got := jsonstr.IsPlain(c.in); got != c.plain {
			t.Errorf("%s: IsPlain(%q) = %v, want %v", c.name, c.in, got, c.plain)
		}

		want, err := json.Marshal(c.in)
		if err != nil {
			t.Fatalf("%s: json.Marshal(%q): %v", c.name, c.in, err)
		}

		gotAppend := jsonstr.Append([]byte("prefix:"), c.in)
		if wantAppend := append([]byte("prefix:"), want...); !bytes.Equal(gotAppend, wantAppend) {
			t.Errorf("%s: Append = %q, want %q", c.name, gotAppend, wantAppend)
		}

		var buf bytes.Buffer
		buf.WriteString("prefix:")
		jsonstr.Write(&buf, c.in)
		if wantWrite := append([]byte("prefix:"), want...); !bytes.Equal(buf.Bytes(), wantWrite) {
			t.Errorf("%s: Write = %q, want %q", c.name, buf.Bytes(), wantWrite)
		}
	}
}

func TestSingleByteExhaustive(t *testing.T) {
	t.Parallel()
	for b := range 256 {
		s := string([]byte{byte(b)})
		wantPlain := b >= 0x20 && b < 0x80 && b != '"' && b != '\\' && b != '<' && b != '>' && b != '&'
		if got := jsonstr.IsPlain(s); got != wantPlain {
			t.Errorf("byte 0x%02x: IsPlain = %v, want %v", b, got, wantPlain)
		}

		want, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("byte 0x%02x: json.Marshal: %v", b, err)
		}
		if got := jsonstr.Append(nil, s); !bytes.Equal(got, want) {
			t.Errorf("byte 0x%02x: Append = %q, want %q", b, got, want)
		}
		var buf bytes.Buffer
		jsonstr.Write(&buf, s)
		if !bytes.Equal(buf.Bytes(), want) {
			t.Errorf("byte 0x%02x: Write = %q, want %q", b, buf.Bytes(), want)
		}
	}
}

func TestAppendPlainZeroAllocs(t *testing.T) {
	const sample = "olp-secret-v1/installation-123/purpose/record-456"
	allocs := testing.AllocsPerRun(100, func() {
		var buf [128]byte
		out := jsonstr.Append(buf[:0], sample)
		if len(out) != len(sample)+2 {
			t.Fatalf("unexpected length %d", len(out))
		}
	})
	if allocs != 0 {
		t.Fatalf("Append on plain ASCII into stack buffer allocated %v times, want 0", allocs)
	}
}
