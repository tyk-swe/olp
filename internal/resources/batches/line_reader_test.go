package batches

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

type errReader struct {
	data []byte
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if len(r.data) > 0 {
		n := copy(p, r.data)
		r.data = r.data[n:]
		return n, nil
	}
	return 0, r.err
}

func TestReadBoundedLine(t *testing.T) {
	t.Parallel()

	t.Run("lf and crlf preserve raw delimiters", func(t *testing.T) {
		t.Parallel()
		reader := bufio.NewReader(strings.NewReader("first\nsecond\r\nthird"))

		want := []string{"first\n", "second\r\n", "third"}
		for i, expected := range want {
			got, ok, err := ReadBoundedLine(reader)
			if err != nil {
				t.Fatalf("line %d: unexpected error: %v", i, err)
			}
			if !ok {
				t.Fatalf("line %d: expected ok=true", i)
			}
			if string(got) != expected {
				t.Fatalf("line %d: got %q, want %q", i, got, expected)
			}
		}

		got, ok, err := ReadBoundedLine(reader)
		if err != nil || ok || got != nil {
			t.Fatalf("after EOF: got (%q, %v, %v), want (nil, false, nil)", got, ok, err)
		}
	})

	t.Run("multi-chunk line larger than bufio buffer", func(t *testing.T) {
		t.Parallel()
		payload := strings.Repeat("a", 128) + "\n"
		reader := bufio.NewReaderSize(strings.NewReader(payload), 16)

		got, ok, err := ReadBoundedLine(reader)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !ok {
			t.Fatal("expected ok=true")
		}
		if string(got) != payload {
			t.Fatalf("got len %d, want len %d", len(got), len(payload))
		}
	})

	t.Run("empty EOF returns nil false nil", func(t *testing.T) {
		t.Parallel()
		reader := bufio.NewReader(strings.NewReader(""))

		got, ok, err := ReadBoundedLine(reader)
		if err != nil || ok || got != nil {
			t.Fatalf("got (%q, %v, %v), want (nil, false, nil)", got, ok, err)
		}
	})

	t.Run("exact MaxLineBytes boundaries", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name  string
			input []byte
		}{
			{
				name:  "with trailing LF",
				input: append(bytes.Repeat([]byte{'x'}, MaxLineBytes), '\n'),
			},
			{
				name:  "with trailing CRLF",
				input: append(bytes.Repeat([]byte{'x'}, MaxLineBytes), '\r', '\n'),
			},
			{
				name:  "unterminated at EOF",
				input: bytes.Repeat([]byte{'x'}, MaxLineBytes),
			},
			{
				name:  "with trailing CR at EOF",
				input: append(bytes.Repeat([]byte{'x'}, MaxLineBytes), '\r'),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reader := bufio.NewReaderSize(bytes.NewReader(tc.input), 64<<10)

				got, ok, err := ReadBoundedLine(reader)
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !ok {
					t.Fatal("expected ok=true")
				}
				if !bytes.Equal(got, tc.input) {
					t.Fatalf("got len %d, want len %d", len(got), len(tc.input))
				}

				got, ok, err = ReadBoundedLine(reader)
				if err != nil || ok || got != nil {
					t.Fatalf("after EOF: got (%d bytes, %v, %v), want (nil, false, nil)", len(got), ok, err)
				}
			})
		}
	})

	t.Run("MaxLineBytes+1 rejected with LF, CRLF, and at EOF", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name  string
			input []byte
		}{
			{
				name:  "with trailing LF",
				input: append(bytes.Repeat([]byte{'x'}, MaxLineBytes+1), '\n'),
			},
			{
				name:  "with trailing CRLF",
				input: append(bytes.Repeat([]byte{'x'}, MaxLineBytes+1), '\r', '\n'),
			},
			{
				name:  "unterminated at EOF",
				input: bytes.Repeat([]byte{'x'}, MaxLineBytes+1),
			},
			{
				name:  "MaxLineBytes with double CR at EOF",
				input: append(bytes.Repeat([]byte{'x'}, MaxLineBytes), '\r', '\r'),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reader := bufio.NewReaderSize(bytes.NewReader(tc.input), 64<<10)

				got, ok, err := ReadBoundedLine(reader)
				if !errors.Is(err, ErrLineTooLarge) {
					t.Fatalf("got err %v, want ErrLineTooLarge", err)
				}
				if ok || got != nil {
					t.Fatalf("got (%d bytes, %v), want (nil, false)", len(got), ok)
				}
			})
		}
	})

	t.Run("propagates non-EOF read error", func(t *testing.T) {
		t.Parallel()
		sentinel := io.ErrUnexpectedEOF
		reader := bufio.NewReader(&errReader{data: []byte("partial"), err: sentinel})

		got, ok, err := ReadBoundedLine(reader)
		if !errors.Is(err, sentinel) {
			t.Fatalf("got err %v, want %v", err, sentinel)
		}
		if ok || got != nil {
			t.Fatalf("got (%q, %v), want (nil, false)", got, ok)
		}
	})
}
