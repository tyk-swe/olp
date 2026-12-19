package telemetry

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestPositiveTokenBreakdown(t *testing.T) {
	metrics := NewBusinessMetrics(100, nil)
	labels := BusinessLabels{Route: "chat", ProviderKind: "stub"}
	input, output := int64(100), int64(10)
	read, creation, reasoning := int64(3), int64(4), int64(5)
	zero, negative := int64(0), int64(-1)
	metrics.Tokens(labels, &input, &output)
	metrics.TokenBreakdown(labels, &read, &creation, &reasoning)
	metrics.TokenBreakdown(BusinessLabels{Route: "empty"}, nil, &zero, &negative)
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(metrics)
	if problems, err := testutil.GatherAndLint(registry); err != nil || len(problems) != 0 {
		t.Fatalf("lint problems %v, error %v", problems, err)
	}
	if err := testutil.GatherAndCompare(registry, strings.NewReader(`
# HELP olp_tokens_total Observed provider attempt tokens; unknown usage is omitted.
# TYPE olp_tokens_total counter
olp_tokens_total{direction="input",provider_kind="stub",route="chat"} 100
olp_tokens_total{direction="output",provider_kind="stub",route="chat"} 10
# HELP olp_token_breakdown_total Observed provider attempt token subsets (cache reads, cache creation, reasoning); subsets of olp_tokens_total.
# TYPE olp_token_breakdown_total counter
olp_token_breakdown_total{kind="cache_creation",provider_kind="stub",route="chat"} 4
olp_token_breakdown_total{kind="cache_read",provider_kind="stub",route="chat"} 3
olp_token_breakdown_total{kind="reasoning",provider_kind="stub",route="chat"} 5
`), "olp_tokens_total", "olp_token_breakdown_total"); err != nil {
		t.Fatal(err)
	}
}
