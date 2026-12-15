package abi

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"testing"
)

func TestPackedMemoryRange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ptr, size uint32
		wire      uint64
	}{
		{0, 0, 0},
		{1, 2, 0x100000002},
		{math.MaxUint32, 0, 0xffffffff00000000},
		{0, math.MaxUint32, 0xffffffff},
		{math.MaxUint32, math.MaxUint32, math.MaxUint64},
	} {
		if got := Pack(tc.ptr, tc.size); got != tc.wire {
			t.Errorf("%+v packed %x", tc, got)
		}
		if p, n := Unpack(tc.wire); p != tc.ptr || n != tc.size {
			t.Error(tc, p, n)
		}
	}
}

func TestABIWireValues(t *testing.T) {
	t.Parallel()
	var req Request
	if err := json.Unmarshal([]byte(`{"method":"sign","params":{"body":"AP8=","header":{"X":["a","b"]},"credential":"key"}}`), &req); err != nil {
		t.Fatal(err)
	}
	var sign SignRequest
	if err := json.Unmarshal(req.Params, &sign); err != nil || req.Method != MethodSign ||
		!bytes.Equal(sign.Body, []byte{0, 255}) || len(sign.Header["X"]) != 2 || sign.Credential != "key" {
		t.Fatal(sign, err)
	}
	for _, tc := range []struct {
		value any
		want  string
	}{
		{Response{Result: json.RawMessage(`{"match":false}`)}, `{"result":{"match":false}}`},
		{Response{Error: &Error{Code: CodeSlowDown, Message: "wait"}}, `{"error":{"code":"slow_down","message":"wait"}}`},
		{Grant{AccessToken: "key", Principal: "user"}, `{"access_token":"key","principal":"user"}`},
	} {
		data, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if json.Unmarshal(data, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Error(string(data), err)
		}
	}
	if got := (&Error{Code: "bad", Message: "reason"}).Error(); got != "bad: reason" {
		t.Error(got)
	}
}
