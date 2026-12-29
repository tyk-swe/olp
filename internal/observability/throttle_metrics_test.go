package observability

import (
	"strings"
	"testing"

	dto "github.com/prometheus/client_model/go"
)

type fakeThrottleCounters struct{}

func (fakeThrottleCounters) OpenCircuits() int64          { return 0 }
func (fakeThrottleCounters) ShadowCounts() (int64, int64) { return 0, 0 }
func (fakeThrottleCounters) LimiterCounts() (int64, int64, int64, int64) {
	return 0, 1, 2, 3
}
func (fakeThrottleCounters) BudgetThrottleCounts() (int64, int64, int64, int64) {
	return 4, 5, 6, 7
}

func TestGatewayMetricsEmitsBudgetThrottledCounter(t *testing.T) {
	t.Parallel()
	metrics := gatewayMetrics(fakeThrottleCounters{})
	got := map[string]float64{}
	for _, m := range metrics {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(m.Desc().String(), `"olp_key_budget_throttled_total"`) {
			for _, lp := range pb.GetLabel() {
				if lp.GetName() == "window" {
					got[lp.GetValue()] = pb.GetCounter().GetValue()
				}
			}
		}
	}
	want := map[string]float64{
		"daily":   4,
		"weekly":  5,
		"monthly": 6,
		"total":   7,
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("olp_key_budget_throttled_total{window=%q} = %v, want %v", k, got[k], w)
		}
	}
}
