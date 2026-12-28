package exportfmt

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestSanitizeCSVCell(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: ""},
		{name: "normal text", input: "hello world", want: "hello world"},
		{name: "normal number", input: "12345", want: "12345"},
		{name: "trigger inside text", input: "user@example.com", want: "user@example.com"},
		{name: "hyphen inside text", input: "foo-bar", want: "foo-bar"},
		{name: "plus inside text", input: "a+b", want: "a+b"},
		{name: "equals inside text", input: "k=v", want: "k=v"},
		{name: "json object", input: `{"max_budget":100}`, want: `{"max_budget":100}`},
		{name: "equals trigger", input: "=CMD|' /C calc'!A0", want: "'=CMD|' /C calc'!A0"},
		{name: "plus trigger", input: "+1+1", want: "'+1+1"},
		{name: "minus trigger", input: "-2+3", want: "'-2+3"},
		{name: "at trigger", input: "@SUM(1,2)", want: "'@SUM(1,2)"},
		{name: "leading space before trigger", input: "   =1+1", want: "'   =1+1"},
		{name: "leading unicode nbsp before trigger", input: "\u00A0+1", want: "'\u00A0+1"},
		{name: "leading unicode em space before trigger", input: "\u2003-1", want: "'\u2003-1"},
		{name: "leading nul control rune before trigger", input: "\x00=1", want: "'\x00=1"},
		{name: "leading unit separator control rune before trigger", input: "\x1f@cmd", want: "'\x1f@cmd"},
		{name: "leading del control rune before trigger", input: "\x7f+1", want: "'\x7f+1"},
		{name: "leading BOM before trigger", input: "\uFEFF=1", want: "'\uFEFF=1"},
		{name: "leading BOM and space before trigger", input: "\uFEFF \x00-1", want: "'\uFEFF \x00-1"},
		{name: "raw leading tab", input: "\thello", want: "'\thello"},
		{name: "raw leading carriage return", input: "\rhello", want: "'\rhello"},
		{name: "raw leading newline", input: "\nhello", want: "'\nhello"},
		{name: "raw leading tab before trigger", input: "\t=1", want: "'\t=1"},
		{name: "leading space before normal text", input: "  hello", want: "  hello"},
		{name: "leading BOM before normal text", input: "\uFEFFhello", want: "\uFEFFhello"},
		{name: "leading control rune before normal text", input: "\x00hello", want: "\x00hello"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SanitizeCSVCell(tc.input); got != tc.want {
				t.Fatalf("SanitizeCSVCell(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestBoundedBufferExactLimitAndOverflow(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"CSV", "JSONL"} {
		t.Run(kind+" exact single write then overflow", func(t *testing.T) {
			t.Parallel()

			buf := BoundedBuffer{Kind: kind}
			payload := bytes.Repeat([]byte("a"), MaxBytes)
			n, err := buf.Write(payload)
			if err != nil {
				t.Fatalf("exact MaxBytes write failed: %v", err)
			}
			if n != MaxBytes || buf.Len() != MaxBytes {
				t.Fatalf("wrote %d bytes (len=%d), want %d", n, buf.Len(), MaxBytes)
			}

			n, err = buf.Write([]byte("x"))
			if n != 0 {
				t.Fatalf("overflow write returned n=%d, want 0", n)
			}
			assertExportTooLarge(t, err, kind)
			if buf.Len() != MaxBytes {
				t.Fatalf("buffer len changed after overflow write: got %d, want %d", buf.Len(), MaxBytes)
			}
		})

		t.Run(kind+" exact multi-chunk write then overflow", func(t *testing.T) {
			t.Parallel()

			buf := BoundedBuffer{Kind: kind}
			half := bytes.Repeat([]byte("b"), MaxBytes/2)
			for range 2 {
				if _, err := buf.Write(half); err != nil {
					t.Fatalf("chunk write failed: %v", err)
				}
			}
			if buf.Len() != MaxBytes {
				t.Fatalf("buffer len = %d, want %d", buf.Len(), MaxBytes)
			}

			n, err := buf.Write([]byte("!"))
			if n != 0 {
				t.Fatalf("overflow write returned n=%d, want 0", n)
			}
			assertExportTooLarge(t, err, kind)
		})

		t.Run(kind+" single oversized write", func(t *testing.T) {
			t.Parallel()

			buf := BoundedBuffer{Kind: kind}
			n, err := buf.Write(make([]byte, MaxBytes+1))
			if n != 0 {
				t.Fatalf("oversized write returned n=%d, want 0", n)
			}
			assertExportTooLarge(t, err, kind)
			if buf.Len() != 0 {
				t.Fatalf("buffer len = %d, want 0", buf.Len())
			}
		})
	}
}

func assertExportTooLarge(t *testing.T, err error, kind string) {
	t.Helper()

	var p *problem.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *problem.Problem, got %v", err)
	}
	wantDetail := "Narrow the filters to produce a " + kind + " export of at most 32 MiB."
	if p.Status != http.StatusUnprocessableEntity || p.Code != "export_too_large" || p.Detail != wantDetail {
		t.Fatalf("got problem (%d, %q, %q), want (%d, %q, %q)", p.Status, p.Code, p.Detail, http.StatusUnprocessableEntity, "export_too_large", wantDetail)
	}
}
