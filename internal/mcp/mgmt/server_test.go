package mgmt

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/mcp/messages"
)

func TestCallManagementToolRejectsTrailingTokens(t *testing.T) {
	t.Parallel()
	server := &MCP{}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp", nil)
	reply, err := server.callManagementTool(req, authz.Principal{}, messages.Request{
		ID:     json.RawMessage(`1`),
		Params: json.RawMessage(`{"name":"list_routes","arguments":{}} {"extra":1}`),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	raw, err := json.Marshal(reply.Body)
	if err != nil {
		t.Fatalf("marshal reply: %v", err)
	}
	var rpc struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &rpc); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if rpc.Error == nil || rpc.Error.Code != -32602 {
		t.Fatalf("got reply %s, want JSON-RPC -32602 error", raw)
	}
}

func TestRPCFraming(t *testing.T) {
	t.Parallel()
	s := NewMCP(nil, nil)
	for _, tc := range []struct {
		body         string
		status, code int
		id           string
	}{
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, 202, 0, ""},
		{`{"jsonrpc":"2.0","method":"ping"}`, 200, -32600, "null"},
		{`{"jsonrpc":"2.0","id":true,"method":"ping"}`, 200, -32600, "null"},
		{`{"jsonrpc":"2.0","id":1,"method":"missing"}`, 200, -32601, "1"},
		{`{"jsonrpc":"2.0","id":"x","method":"initialize","params":[]}`, 200, -32602, `"x"`},
		{`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"unknown"}}`, 200, 0, "0"},
	} {
		reply, err := s.serveMCP(httptest.NewRequest("POST", "/", strings.NewReader(tc.body)), authz.Principal{})
		if err != nil || reply.Status != tc.status {
			t.Fatal(tc, reply, err)
		}
		if tc.status == 202 {
			if reply.Body != nil {
				t.Error(reply.Body)
			}
			continue
		}
		frame := reply.Body.(messages.Envelope)
		if frame.JSONRPC != "2.0" || string(frame.ID) != tc.id {
			t.Error(tc, frame)
		}
		if tc.code != 0 {
			if frame.Error == nil || frame.Error.Code != tc.code || frame.Result != nil {
				t.Error(tc, frame)
			}
			continue
		}
		var result struct{ ProtocolVersion string }
		if json.Unmarshal(frame.Result, &result) != nil || result.ProtocolVersion != messages.SupportedProtocols()[0] {
			t.Error(string(frame.Result))
		}
	}
}

func TestManagementToolAuthorityAndRedaction(t *testing.T) {
	t.Parallel()
	const request = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_routes","arguments":{}}}`
	for _, tc := range []struct {
		status         int
		body, expected string
		failed         bool
	}{
		{
			status: 200,
			body: `{
 "items":[{"Access_Token":"private","db_PASSWORD":"private","private_key_id":"private","secret_bindings":["private"],"name":"safe"}],
 "input_schema":{"type":"object","properties":{"token":{"type":"string","examples":[{"password":"private"}]}}}
 }`,
			expected: `{
 "items":[{"name":"safe"}],
 "input_schema":{"type":"object","properties":{"token":{"type":"string","examples":[{}]}}}
 }`,
		},
		{403, `{"detail":"private"}`, `{"status":403,"error":"management_operation_failed"}`, true},
		{200, "private", `{"error":"unsupported_response"}`, true},
		{204, "", "null", false},
	} {
		api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/routes" || r.Header.Get("Authorization") != "Bearer private" ||
				r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "192.0.2.1" {
				t.Error("incorrect management request", r.URL)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		r := httptest.NewRequest("POST", "/", strings.NewReader(request))
		r.Header.Set("Authorization", "Bearer private")
		r.Header.Set("Cookie", "session=private")
		r.Header.Set("X-Forwarded-For", "192.0.2.1")
		p := authz.Principal{Kind: "machine", AllProjects: true}.Delegated([]authz.Operation{authz.Read}, authz.RoleViewer)
		reply, err := NewMCP(nil, api).serveMCP(r, p)
		if err != nil {
			t.Fatal(err)
		}
		frame := reply.Body.(messages.Envelope)
		if frame.Error != nil {
			t.Fatal(frame.Error)
		}
		var result managementToolResult
		if err := json.Unmarshal(frame.Result, &result); err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Status int
			Body   any
		}
		var expected any
		if err := json.Unmarshal(result.StructuredContent, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(tc.expected), &expected); err != nil {
			t.Fatal(err)
		}
		if result.IsError != tc.failed || payload.Status != tc.status || !reflect.DeepEqual(payload.Body, expected) {
			t.Error(string(result.StructuredContent))
		}
		if len(result.Content) != 1 || result.Content[0].Text != string(result.StructuredContent) ||
			strings.Contains(string(frame.Result), "private") {
			t.Error(string(frame.Result))
		}
	}
	denied, err := NewMCP(nil, nil).serveMCP(httptest.NewRequest("POST", "/", strings.NewReader(request)), authz.Principal{Kind: "machine"})
	if err != nil {
		t.Fatal(err)
	}
	if e := denied.Body.(messages.Envelope).Error; e == nil || e.Code != -32602 {
		t.Fatal(e)
	}
}

func TestManagementToolVisibility(t *testing.T) {
	t.Parallel()
	for _, read := range []bool{true, false} {
		token := authz.Principal{Kind: "machine", AllProjects: true}
		if read {
			token = token.Delegated([]authz.Operation{authz.Read}, authz.RoleViewer)
		}
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`))
		reply, err := NewMCP(nil, nil).serveMCP(req, token)
		if err != nil {
			t.Fatal(err)
		}
		var list struct{ Tools []managementTool }
		if err := json.Unmarshal(reply.Body.(messages.Envelope).Result, &list); err != nil {
			t.Fatal(err)
		}
		visible := false
		for _, tool := range list.Tools {
			if tool.Name == "list_routes" {
				visible = true
				if !tool.Annotations.ReadOnly || tool.Annotations.Destructive || !json.Valid(tool.InputSchema) {
					t.Error("invalid list_routes descriptor")
				}
			}
			if tool.Name == "create_route" {
				t.Error("write tool advertised to read-only token")
			}
		}
		if visible != read {
			t.Errorf("read=%t list_routes visible=%t", read, visible)
		}
	}
}
