package wire_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/wire"
)

func TestCodexAllowanceHeadersStampPercentPassiveWindows(t *testing.T) {
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	headers := http.Header{}
	headers.Set("X-Codex-Primary-Used-Percent", "25")
	headers.Set("X-Codex-Primary-Window-Minutes", "300")
	headers.Set("X-Codex-Primary-Reset-At", "1794000000")
	headers.Set("X-Codex-Secondary-Used-Percent", "10")
	allowance := wire.CodexAllowance(headers, now)
	if allowance == nil || len(allowance.Windows) != 2 {
		t.Fatalf("allowance = %+v", allowance)
	}
	for _, window := range allowance.Windows {
		if window.Unit != "percent" || window.Evidence != "passive" {
			t.Fatalf("window not stamped percent/passive: %+v", window)
		}
		if window.UsedValue != nil || window.RemainingValue != nil {
			t.Fatalf("percent window gained vendor values: %+v", window)
		}
	}
	primary := allowance.Windows[0]
	if primary.Window != "primary" || primary.UsedPercent != 25 || primary.RemainingPercent != 75 || primary.ResetsAt == nil || !primary.ResetsAt.Equal(time.Unix(1794000000, 0).UTC()) {
		t.Fatalf("primary window changed: %+v", primary)
	}

	afterHeaders := http.Header{}
	afterHeaders.Set("X-Codex-Primary-Used-Percent", "40")
	afterHeaders.Set("X-Codex-Primary-Reset-After-Seconds", "900")
	afterAllowance := wire.CodexAllowance(afterHeaders, now)
	if afterAllowance == nil || len(afterAllowance.Windows) != 1 || afterAllowance.Windows[0].ResetsAt == nil || !afterAllowance.Windows[0].ResetsAt.Equal(now.Add(900*time.Second)) {
		t.Fatalf("reset-after-seconds fallback failed: %+v", afterAllowance)
	}
}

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

func TestObserveResponsesSurfacesBoundedRejectionBodyOnlyForErrorDocuments(t *testing.T) {
	unary := []byte(`{"error":{"type":"usage_limit_reached","resets_in_seconds":600}}`)
	if got := wire.ObserveResponses(unary, true); string(got.RejectionBody) != string(unary) {
		t.Fatalf("unary rejection body = %q", got.RejectionBody)
	}
	stream := []byte(`{"type":"error","status":429,"error":{"type":"usage_limit_reached"}}`)
	if got := wire.ObserveResponses(stream, false); string(got.RejectionBody) != string(stream) || got.Status != 429 {
		t.Fatalf("stream rejection = %+v", got)
	}
	success := []byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`)
	if got := wire.ObserveResponses(success, false); len(got.RejectionBody) != 0 {
		t.Fatalf("success rejection body = %q", got.RejectionBody)
	}
	multiMember := []byte(`{"error":{"type":"usage_limit_reached"},"extra":1}`)
	if got := wire.ObserveResponses(multiMember, true); len(got.RejectionBody) != 0 {
		t.Fatalf("multi-member unary rejection body = %q", got.RejectionBody)
	}
}

func TestResponsesObserverStripsAllowanceWhenDisabled(t *testing.T) {
	body := []byte(`{"type":"codex.rate_limits","limit_name":"codex","rate_limits":{"primary":{"used_percent":40,"window_minutes":300,"reset_at":1794000000}}}`)
	if got := wire.NewResponses(true).Event(body); got.Allowance == nil || len(got.Allowance.Windows) != 1 {
		t.Fatalf("enabled observer allowance = %+v", got.Allowance)
	}
	if got := wire.NewResponses(false).Event(body); got.Allowance != nil {
		t.Fatalf("disabled observer allowance = %+v, want nil", got.Allowance)
	}
}

func TestResponsesCompletedAndUnaryReportOpenCodeAllowanceCharge(t *testing.T) {
	body := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","usage":{"input_tokens":1200,"output_tokens":300,"total_tokens":1500,"cost":0.00412,"opencode":{"billing_source":"go","list_cost":0.00412,"allowance":0.0021,"tokens":{"input":1200,"output":300}}}}}`
	observation := wire.ObserveResponses([]byte(body), false)
	if !observation.Terminal || !observation.Successful {
		t.Fatalf("observation = %+v", observation)
	}
	var charge map[string]any
	if observation.AllowanceCharge == nil || json.Unmarshal(observation.AllowanceCharge, &charge) != nil {
		t.Fatalf("charge = %s", observation.AllowanceCharge)
	}
	if charge["billing_source"] != "go" || charge["allowance"] != 0.0021 || charge["cost"] != 0.00412 {
		t.Fatalf("charge = %v", charge)
	}
	without := `{"type":"response.completed","response":{"id":"resp_3","status":"completed","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`
	if got := wire.ObserveResponses([]byte(without), false); got.AllowanceCharge != nil {
		t.Fatalf("charge = %s, want nil", got.AllowanceCharge)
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

func TestClassifyResponsesAndCodexConnectionIdentity(t *testing.T) {
	headers := http.Header{"Thread-Id": {"thread-1"}, "X-Codex-Parent-Thread-Id": {"parent-1"}}
	req, err := wire.ClassifyResponses([]byte(`{"model":"gpt-5.4","input":"hi","max_output_tokens":500,"previous_response_id":"resp_1"}`), headers, "responses", false)
	if err != nil || req.Operation.Name != "responses" || req.Operation.Model != "gpt-5.4" || req.Operation.Identity.Conversation != "thread-1" || req.Operation.Identity.Parent != "parent-1" || req.PreviousResponse != "resp_1" || req.OutputCap != 500 {
		t.Fatalf("ClassifyResponses = %+v, %v", req, err)
	}
	prewarm, err := wire.ClassifyResponses([]byte(`{"type":"response.create","generate":false,"model":"gpt-5.4"}`), http.Header{"Thread-Id": {"thread-1"}}, "responses", true)
	if err != nil || prewarm.Operation.Name != "prewarm" {
		t.Fatalf("ClassifyResponses(prewarm) = %+v, %v", prewarm, err)
	}
	compact, err := wire.ClassifyResponses([]byte(`{"model":"gpt-5.4","input":[{"type":"compaction_trigger"}]}`), http.Header{"Thread-Id": {"thread-1"}}, "responses", false)
	if err != nil || compact.Operation.Name != "compact" {
		t.Fatalf("ClassifyResponses(compact) = %+v, %v", compact, err)
	}
	if _, err := wire.ClassifyResponses([]byte(`{"model":"gpt-5.4","background":true}`), http.Header{"Thread-Id": {"thread-1"}}, "responses", false); err == nil {
		t.Fatal("background=true must be refused")
	}
	if _, err := wire.CodexConnectionIdentity(http.Header{"Thread-Id": {"t1"}, "X-Openai-Subagent": {"sub"}}); err == nil {
		t.Fatal("subagent without parent thread must be refused")
	}
	id, err := wire.CodexConnectionIdentity(http.Header{"Session-Id": {"sess-1"}})
	if err != nil || id.Conversation != "sess-1" {
		t.Fatalf("CodexConnectionIdentity = %+v, %v", id, err)
	}
}
