package promotion

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/problem"
)

func TestConvertUniqueDecodesTypedMembers(t *testing.T) {
	type prefs struct {
		Strategy      string `json:"strategy"`
		AllowFallback *bool  `json:"allow_fallback,omitempty"`
	}

	got, err := ConvertUnique[*prefs](json.RawMessage(`{"Strategy":"weighted","allow_fallback":true}`))
	if err != nil {
		t.Fatalf("valid payload failed: %v", err)
	}
	if got == nil || got.Strategy != "weighted" || got.AllowFallback == nil || !*got.AllowFallback {
		t.Fatalf("unexpected decoded payload: %#v", got)
	}

	nilGot, err := ConvertUnique[*prefs](json.RawMessage(`null`))
	if err != nil || nilGot != nil {
		t.Fatalf("null pointer payload: got=%#v err=%v", nilGot, err)
	}

	for _, raw := range []string{
		`{"strategy":42}`,
		`{"allow_fallback":"yes"}`,
	} {
		_, err := ConvertUnique[*prefs](json.RawMessage(raw))
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != "invalid_json" {
			t.Fatalf("payload %s: got err=%v, want invalid_json problem", raw, err)
		}
	}
}
