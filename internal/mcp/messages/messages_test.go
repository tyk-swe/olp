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
