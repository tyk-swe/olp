package messages

import (
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/tyk-swe/olp/internal/domain/oif"
)

func TestMessageFrames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw                                 string
		kind                                Kind
		id, method, params, result, failure string
	}{
		{`{"jsonrpc":"2.0","id":9007199254740993,"method":"run","params":{"x":2}}`, RequestMessage, "9007199254740993", "run", `{"x":2}`, "", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"ping"}`, RequestMessage, "1", "ping", "", "", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"ping","params":{}}`, RequestMessage, "1", "ping", `{}`, "", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"ping","params":[]}`, RequestMessage, "1", "ping", `[]`, "", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"run","params":[1,"a"]}`, RequestMessage, "1", "run", `[1,"a"]`, "", ""},
		{`{"jsonrpc":"2.0","method":"notify"}`, Notification, "", "notify", "", "", ""},
		{`{"jsonrpc":"2.0","method":"notify","params":{}}`, Notification, "", "notify", `{}`, "", ""},
		{`{"jsonrpc":"2.0","method":"notify","params":[1,2]}`, Notification, "", "notify", `[1,2]`, "", ""},
		{`{"jsonrpc":"2.0","id":"a","result":null}`, Response, `"a"`, "", "", "null", ""},
		{`{"jsonrpc":"2.0","id":-1,"error":{"code":-1}}`, Response, "-1", "", "", "", `{"code":-1}`},
		{`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"invalid"}}`, Response, "null", "", "", "", `{"code":-32600,"message":"invalid"}`},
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
		`{"jsonrpc":"2.0","id":null,"result":{}}`,
		`{"jsonrpc":"2.0","id":null,"result":null}`,
		`{"jsonrpc":"2.0","method":""}`,
		`{"jsonrpc":"2.0","id":true,"result":1}`,
		`{"jsonrpc":"2.0","result":1}`,
		`{"jsonrpc":"2.0","id":2}`,
		`{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":-32000,"message":"bad"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","result":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","error":{"code":-32600,"message":"bad"}}`,
		`{"jsonrpc":"2.0","method":"notify","result":{}}`,
		`{"jsonrpc":"2.0","method":"notify","error":{"code":-32600,"message":"bad"}}`,
		`{"jsonrpc":"2.0","id":1,"params":{},"result":{}}`,
		`{"jsonrpc":"2.0","id":1,"params":{},"error":{"code":-32600,"message":"bad"}}`,
		`{"jsonrpc":"2.0","id":null,"params":{},"error":{"code":-32600,"message":"bad"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":null}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":true}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":false}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":42}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","params":"bad"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":null}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":true}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":123}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":"bad"}`,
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
