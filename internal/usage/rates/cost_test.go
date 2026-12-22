package rates

import (
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/usage"
)

func rate(text string) *string { return &text }

// settledAt is a fixed attempt start time for tests that do not exercise windows.
var settledAt = time.Date(2025, 6, 2, 12, 0, 0, 0, time.UTC)

func tokens(value int64) *int64 { return &value }

func completeUsage() usage.AttemptUsage {
	return usage.AttemptUsage{Evidence: usage.EvidenceObservedComplete}
}

// The estimate is made for every request of a key with a cost budget, and the
// settlement once more when it ends, so both are measured.
func BenchmarkCostBound(b *testing.B) {
	price := NewRoutingPrice(RoutingPrice{Price: Price{
		TokenRates: TokenRates{
			InputPerMillion:           rate("3"),
			CachedInputPerMillion:     rate("0.3"),
			CacheWriteInputPerMillion: rate("3.75"),
			OutputPerMillion:          rate("15"),
		},
	}})
	price = NewRoutingPrice(*price)
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := price.CostBound(50_000, 4096, true, settledAt, nil); !ok {
			b.Fatal("unpriced")
		}
	}
}

func BenchmarkPriceCost(b *testing.B) {
	price := NewRoutingPrice(RoutingPrice{Price: Price{
		TokenRates: TokenRates{
			InputPerMillion:           rate("3"),
			CachedInputPerMillion:     rate("0.3"),
			CacheWriteInputPerMillion: rate("3.75"),
			OutputPerMillion:          rate("15"),
		},
	}})
	price = NewRoutingPrice(*price)
	usage := completeUsage()
	usage.InputTokens, usage.CachedInputTokens, usage.CacheWriteInputTokens, usage.OutputTokens =
		tokens(50_000), tokens(20_000), tokens(5_000), tokens(300)
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := price.Cost(usage, settledAt, true, nil); !ok {
			b.Fatal("unpriced")
		}
	}
}

// usageOf builds observed complete usage on input/output totals.
func usageOf(input, output int64) usage.AttemptUsage {
	return usage.AttemptUsage{Evidence: usage.EvidenceObservedComplete, UsageQuantities: usage.UsageQuantities{InputTokens: tokens(input), OutputTokens: tokens(output)}}
}

func TestCostPerRequestToolsAndBatch(t *testing.T) {
	t.Parallel()
	price := Price{ProviderKind: "openai", Model: "m", Operation: "generation",
		TokenRates: TokenRates{InputPerMillion: rate("1")}, PerRequest: rate("0.05"), BatchMultiplier: rate("0.5"),
		ToolCalls: map[string]string{"web_search": "0.01"}, Currency: "USD"}
	u := usageOf(1_000_000, 0)
	u.OutputTokens = nil
	u.ToolCalls = map[string]int64{"web_search": 3, "file_search": 0}
	got, ok := NewRoutingPrice(RoutingPrice{Price: price}).Cost(u, settledAt, true, nil)
	if !ok || got.String() != "1.08" {
		// 1 + 0.05 + 3*0.01; the zero-count tool needs no fee.
		t.Fatalf("Cost = %q, %v, want 1.08", got.String(), ok)
	}
	// A failed attempt pays no per-request fee.
	got, ok = NewRoutingPrice(RoutingPrice{Price: price}).Cost(u, settledAt, false, nil)
	if !ok || got.String() != "1.03" {
		t.Fatalf("unsuccessful Cost = %q, %v, want 1.03", got.String(), ok)
	}
	// A tool with a nonzero count and no fee leaves the attempt unpriced.
	u.ToolCalls = map[string]int64{"file_search": 1}
	if _, ok := NewRoutingPrice(RoutingPrice{Price: price}).Cost(u, settledAt, true, nil); ok {
		t.Fatal("a tool without a fee priced")
	}
	// Batch usage multiplies the whole charge.
	u.ToolCalls = nil
	u.Batch = true
	got, ok = NewRoutingPrice(RoutingPrice{Price: price}).Cost(u, settledAt, true, nil)
	if !ok || got.String() != "0.525" {
		t.Fatalf("batch Cost = %q, %v, want 0.525", got.String(), ok)
	}
	// And is unpriced when the price names no batch multiplier.
	plain := Price{ProviderKind: "openai", Model: "m", Operation: "generation",
		TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("2")}, Currency: "USD"}
	if _, ok := NewRoutingPrice(RoutingPrice{Price: plain}).Cost(u, settledAt, true, nil); ok {
		t.Fatal("batch usage priced without a batch multiplier")
	}
}

func TestCostStartsTierOnlyAboveItsThreshold(t *testing.T) {
	t.Parallel()
	const threshold int64 = 1_000_000
	price := NewRoutingPrice(RoutingPrice{Price: Price{
		TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("0")},
		Tiers:      []PriceTier{{AboveInputTokens: threshold, TokenRates: TokenRates{InputPerMillion: rate("5"), OutputPerMillion: rate("0")}}},
	}})
	for _, test := range []struct {
		name  string
		input int64
		want  string
	}{
		{name: "at threshold", input: threshold, want: "1"},
		{name: "above threshold", input: threshold + 1, want: "5.000005"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, ok := price.Cost(usageOf(test.input, 0), settledAt, true, nil)
			if !ok || got.String() != test.want {
				t.Fatalf("Cost = %q, %v, want %s", got.String(), ok, test.want)
			}
		})
	}
}

func TestCostBoundWithComponents(t *testing.T) {
	t.Parallel()
	price := NewRoutingPrice(RoutingPrice{Price: Price{
		TokenRates: TokenRates{
			InputPerMillion:       rate("2"),
			AudioInputPerMillion:  rate("9"),
			OutputPerMillion:      rate("3"),
			AudioOutputPerMillion: rate("7"),
		},

		PerRequest: rate("0.01"),
		Windows: &PriceWindows{TimeZone: "UTC", Periods: []PriceWindowPeriod{
			{Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "00:00", End: "24:00", Multiplier: "2"}}},
		Tiers: []PriceTier{{AboveInputTokens: 10_000_000, TokenRates: TokenRates{
			InputPerMillion:       rate("5"),
			AudioInputPerMillion:  rate("20"),
			OutputPerMillion:      rate("4"),
			AudioOutputPerMillion: rate("6"),
		},
		}}}})
	// Below the tier: input at max(2,9)=9 and output at max(3,7)=7, plus the
	// request fee, then the window multiplier of two, rounded up.
	got, ok := price.CostBound(1_000_000, 1_000_000, true, settledAt, nil)
	if !ok || got.String() != "32.02" {
		// (9 + 7 + 0.01) * 2
		t.Fatalf("CostBound = %q, %v, want 32.02", got.String(), ok)
	}
	// Above the tier: input at max(5,20)=20, output at max(4,6)=6.
	got, ok = price.CostBound(20_000_000, 1_000_000, true, settledAt, nil)
	if !ok || got.String() != "812.02" {
		// (400 + 6 + 0.01) * 2
		t.Fatalf("tiered CostBound = %q, %v, want 812.02", got.String(), ok)
	}
	// A window-free instant pays no multiplier.
	outside := time.Date(2025, 6, 2, 12, 0, 0, 0, time.UTC)
	price.Windows = nil
	price = NewRoutingPrice(*price)
	got, ok = price.CostBound(1_000_000, 0, false, outside, nil)
	if !ok || got.String() != "9.01" {
		t.Fatalf("windowless CostBound = %q, %v, want 9.01", got.String(), ok)
	}
}

func TestCostPerMillionRounding(t *testing.T) {
	t.Parallel()
	// Price one token of each kind. A division can round before the two
	// charges are added and the final amount is rounded for storage.
	for _, tc := range []struct{ input, output, want string }{
		{"1009999.000000499950", "0", "1.009999"},
		{"1010000.000000499950", "0", "1.010000000001"},
		{"10099999999.000000300000", "0.000000300000", "10099.999999000001"},
		{"10100000000.000000300000", "0.000000300000", "10100"},
	} {
		price := NewRoutingPrice(RoutingPrice{Price: Price{TokenRates: TokenRates{
			InputPerMillion: rate(tc.input), OutputPerMillion: rate(tc.output),
		}}})
		got, ok := price.Cost(usageOf(1, 1), settledAt, true, nil)
		if !ok || got.String() != tc.want {
			t.Errorf("Cost(%s, %s) = %s, %v, want %s", tc.input, tc.output, got, ok, tc.want)
		}
	}
}
