package messages

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestParseRejectsResponseWithBothResultAndError(t *testing.T) {
	t.Parallel()
	_, code := Parse([]byte(`{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":-32000,"message":"bad"}}`), oif.Limits{})
	if code != jsonrpc.CodeInvalidRequest {
		t.Fatalf("Parse code = %d, want %d", code, jsonrpc.CodeInvalidRequest)
	}
}

func TestMessageFrames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw                                 string
		kind                                Kind
		id, method, params, result, failure string
	}{
		{`{"jsonrpc":"2.0","id":9007199254740993,"method":"run","params":{"x":2}}`, RequestMessage, "9007199254740993", "run", `{"x":2}`, "", ""},
		{`{"jsonrpc":"2.0","method":"notify"}`, Notification, "", "notify", "", "", ""},
		{`{"jsonrpc":"2.0","id":"a","result":null}`, Response, `"a"`, "", "", "null", ""},
		{`{"jsonrpc":"2.0","id":-1,"error":{"code":-1}}`, Response, "-1", "", "", "", `{"code":-1}`},
	} {
		m, code := Parse([]byte(tc.raw), oif.Limits{})
		if code != 0 || m.Kind != tc.kind || string(m.ID) != tc.id || m.Method != tc.method ||
			string(m.Params) != tc.params || string(m.Result) != tc.result || string(m.Error) != tc.failure {
			t.Error(tc.raw, m, code)
		}
	}
	for _, raw := range []string{
		"",
		"[]",
		`{"method":"x"}`,
		`{"jsonrpc":"2.0","id":null,"method":"x"}`,
		`{"jsonrpc":"2.0","method":""}`,
		`{"jsonrpc":"2.0","id":true,"result":1}`,
		`{"jsonrpc":"2.0","result":1}`,
		`{"jsonrpc":"2.0","id":2}`,
	} {
		if _, code := Parse([]byte(raw), oif.Limits{}); code != jsonrpc.CodeInvalidRequest {
			t.Error(raw, code)
		}
	}
	for _, raw := range []string{"{", `{"jsonrpc":"2.0","method":"x","method":"y"}`} {
		if _, code := Parse([]byte(raw), oif.Limits{}); code != jsonrpc.CodeParseError {
			t.Error(raw, code)
		}
	}
	for _, v := range SupportedProtocols() {
		if NegotiateProtocol(v) != v {
			t.Error(v)
		}
	}
	if NegotiateProtocol("unknown") != SupportedProtocols()[0] {
		t.Fatal("unexpected fallback")
	}
}
