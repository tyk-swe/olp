package oif

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestDecodeStrictAcceptsSingleObjectWithWhitespace(t *testing.T) {
	t.Parallel()
	var dst struct {
		Name string `json:"name"`
	}
	if err := DecodeStrict([]byte(" \n {\"name\":\"ok\"} \t\n "), &dst); err != nil {
		t.Fatalf("DecodeStrict returned error: %v", err)
	}
	if dst.Name != "ok" {
		t.Fatalf("dst.Name = %q, want ok", dst.Name)
	}
}

func TestDecodeStrictRejectsUnknownFieldsAndTrailingData(t *testing.T) {
	t.Parallel()
	type payload struct {
		Name string `json:"name"`
	}
	cases := []struct {
		name     string
		raw      string
		trailing bool
	}{
		{"unknown field", `{"name":"ok","extra":1}`, false},
		{"second object", `{"name":"ok"}{"name":"two"}`, true},
		{"trailing number", `{"name":"ok"} 42`, true},
		{"trailing null", `{"name":"ok"} null`, true},
		{"trailing garbage", `{"name":"ok"} garbage`, true},
		{"trailing comma", `{"name":"ok"},`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var dst payload
			err := DecodeStrict([]byte(tc.raw), &dst)
			if err == nil {
				t.Fatalf("expected error for %s", tc.raw)
			}
			if tc.trailing && !errors.Is(err, ErrTrailingData) {
				t.Fatalf("got error %v, want ErrTrailingData", err)
			}
		})
	}
}

func TestDecodeStrictUseNumberPreservesJSONNumber(t *testing.T) {
	t.Parallel()
	var dst struct {
		Value any `json:"value"`
	}
	if err := DecodeStrictUseNumber([]byte(`{"value":9007199254740993}`), &dst); err != nil {
		t.Fatalf("DecodeStrictUseNumber returned error: %v", err)
	}
	num, ok := dst.Value.(json.Number)
	if !ok || num.String() != "9007199254740993" {
		t.Fatalf("dst.Value = %T(%v), want json.Number(9007199254740993)", dst.Value, dst.Value)
	}
	if err := DecodeStrictUseNumber([]byte(`{"value":1} {"extra":2}`), &dst); !errors.Is(err, ErrTrailingData) {
		t.Fatalf("got error %v, want ErrTrailingData", err)
	}
}
