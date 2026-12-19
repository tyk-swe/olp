package wire_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/wire"
)

func TestCodexProbesIgnoreWidenedWindowNames(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	headers := http.Header{}
	headers.Set("X-Codex-Primary-Used-Percent", "25")
	headers.Set("X-Codex-Five_hour-Used-Percent", "50")
	headers.Set("X-Codex-Weekly-Used-Percent", "60")
	headers.Set("X-Codex-Monthly-Used-Percent", "70")
	allowance := wire.CodexAllowance(headers, now)
	if allowance == nil || len(allowance.Windows) != 1 || allowance.Windows[0].Window != "primary" {
		t.Fatalf("header allowance = %+v", allowance)
	}
	body := []byte(`{"type":"codex.rate_limits","limit_name":"codex","rate_limits":{"primary":{"used_percent":40},"five_hour":{"used_percent":50},"weekly":{"used_percent":60},"monthly":{"used_percent":70}}}`)
	observation := wire.ObserveResponses(body, false)
	if observation.Allowance == nil || len(observation.Allowance.Windows) != 1 || observation.Allowance.Windows[0].Window != "primary" {
		t.Fatalf("event allowance = %+v", observation.Allowance)
	}
	widenedOnly := []byte(`{"type":"codex.rate_limits","limit_name":"codex","rate_limits":{"five_hour":{"used_percent":50},"weekly":{"used_percent":60},"monthly":{"used_percent":70}}}`)
	if got := wire.ObserveResponses(widenedOnly, false).Allowance; got != nil {
		t.Fatalf("widened-only event allowance = %+v", got)
	}
}

func TestObservedResponsesTokenUsageEvidence(t *testing.T) {
	const none = `{"Total":null,"Input":null,"Output":null,"Cached":null,"Reasoning":null}`
	for _, tc := range []struct{ name, usage, want string }{
		{"details", `{"input_tokens":1200,"output_tokens":300,"total_tokens":1500,"input_tokens_details":{"cached_tokens":1000},"output_tokens_details":{"reasoning_tokens":100}}`, `{"Total":1500,"Input":1200,"Output":300,"Cached":1000,"Reasoning":100}`},
		{"total is never computed", `{"input_tokens":11,"output_tokens":7}`, `{"Total":null,"Input":11,"Output":7,"Cached":null,"Reasoning":null}`},
		{"unusable counts are unknown", `{"input_tokens":9007199254740992,"output_tokens":-1,"total_tokens":"5","input_tokens_details":{"cached_tokens":1.0}}`, none},
		{"inconsistent total", `{"input_tokens":11,"output_tokens":7,"total_tokens":99}`, none},
		{"reasoning beyond output", `{"input_tokens":11,"output_tokens":7,"total_tokens":18,"output_tokens_details":{"reasoning_tokens":8}}`, none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := `"id":"resp_1","status":"completed","usage":` + tc.usage
			for _, observation := range []code.Observation{
				wire.ObserveResponses([]byte(`{"type":"response.completed","response":{`+response+`}}`), false),
				wire.ObserveResponses([]byte(`{`+response+`}`), true),
			} {
				if got, err := json.Marshal(observation.Usage); err != nil || !observation.Terminal || string(got) != tc.want {
					t.Fatalf("observation = %+v, usage = %s, want %s: %v", observation, got, tc.want, err)
				}
			}
		})
	}
}
