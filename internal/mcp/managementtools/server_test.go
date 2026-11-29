package managementtools

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
