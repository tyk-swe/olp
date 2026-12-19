package wire_test

import (
	"testing"

	"github.com/tyk-swe/olp/internal/code/wire"
)

func TestNonObjectOpenCodeValueIsIgnored(t *testing.T) {
	chat := wire.NewChat(1)
	observation := chat.Unary([]byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5,"opencode":"go"}}`))
	if observation.AllowanceCharge != nil {
		t.Fatalf("charge = %s, want nil for a non-object opencode value", observation.AllowanceCharge)
	}
}
