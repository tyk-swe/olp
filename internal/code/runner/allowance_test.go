package runner

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func TestPluginUsageSeparatesQuotaFromBilling(t *testing.T) {
	t.Parallel()
	at := time.Unix(100000, 0).UTC()
	reading := allowance([]protocol.UsageWindow{
		{Name: "unknown"},
		{Name: "model", Model: "one", Used: new(100.0)},
		{Name: "Key budget (weekly)", Span: (7 * 24 * time.Hour).Seconds(), Used: new(65.0), ResetSecs: 300},
		{Name: "overdrawn", Used: new(110.0)},
	}, at)
	if err := reading.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(reading.Windows) != 2 || reading.Credits != nil || reading.RemainingTokens != nil || reading.RemainingRequests != nil {
		t.Fatalf("unrelated or unknown provider values became account limits: %+v", reading)
	}
	week, extra := reading.Windows[0], reading.Windows[1]
	if week.Evidence != code.AllowanceEvidenceActive || week.RemainingPercent != 35 || week.ResetsAt == nil || !week.ResetsAt.Equal(at.Add(5*time.Minute)) || extra.RemainingPercent != 0 {
		t.Fatalf("wrong allowance observations: %+v", reading.Windows)
	}
}
