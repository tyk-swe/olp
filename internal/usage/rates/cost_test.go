package rates

import (
	"math"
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

func TestPriceCostIsUnpricedWherePostgreSQLRecordsNoCost(t *testing.T) {
	t.Parallel()
	full := Price{
		TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("2")}, UnitPrice: rate("3"),
	}
	for _, test := range []struct {
		name  string
		price Price
		usage func() usage.AttemptUsage
	}{
		{"incomplete usage", full, func() usage.AttemptUsage {
			u := completeUsage()
			u.Evidence, u.InputTokens = usage.EvidenceObservedIncomplete, tokens(10)
			return u
		}},
		{"cached tokens without the input they came out of", full, func() usage.AttemptUsage {
			u := completeUsage()
			u.CachedInputTokens = tokens(10)
			return u
		}},
		{"input without an input rate", Price{TokenRates: TokenRates{OutputPerMillion: rate("2")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens = tokens(10)
			return u
		}},
		{"output without an output rate", Price{TokenRates: TokenRates{InputPerMillion: rate("1")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens, u.OutputTokens = tokens(10), tokens(10)
			return u
		}},
		{"media without a unit price", Price{TokenRates: TokenRates{InputPerMillion: rate("1")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.MediaUnits = rate("1")
			return u
		}},
		{"a rate PostgreSQL could not have stored", Price{TokenRates: TokenRates{InputPerMillion: rate("1.0000000000001")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens = tokens(10)
			return u
		}},
		{"a rate that is not a number", Price{TokenRates: TokenRates{InputPerMillion: rate("one")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens = tokens(10)
			return u
		}},
		{"cache tiers that exceed their total", Price{TokenRates: TokenRates{InputPerMillion: rate("5"), CachedInputPerMillion: rate("0.1")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens, u.CachedInputTokens = tokens(10), tokens(20)
			return u
		}},
		{"paired audio and image input shares overflowing the input total", Price{TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("1")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens = tokens(10)
			u.AudioInputTokens, u.ImageInputTokens = tokens(math.MaxInt64), tokens(math.MaxInt64)
			return u
		}},
		{"paired audio and image output shares overflowing the output total", Price{TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("1")}}, func() usage.AttemptUsage {
			u := completeUsage()
			u.InputTokens, u.OutputTokens = tokens(10), tokens(10)
			u.AudioOutputTokens, u.ImageOutputTokens = tokens(math.MaxInt64), tokens(math.MaxInt64)
			return u
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := NewRoutingPrice(RoutingPrice{Price: test.price}).Cost(test.usage(), settledAt, true, nil); ok {
				t.Fatalf("Cost = %q, true, want no cost", got.String())
			}
		})
	}
	var missing *RoutingPrice
	if _, ok := missing.Cost(completeUsage(), settledAt, true, nil); ok {
		t.Fatal("a missing price costs something")
	}
	if _, ok := missing.CostBound(10, 10, true, settledAt, nil); ok {
		t.Fatal("a missing price bounds something")
	}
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

func TestCostUsesSpecificRatesAndTextFallbacksForEveryTokenShare(t *testing.T) {
	t.Parallel()
	const million int64 = 1_000_000
	u := usage.AttemptUsage{
		Evidence: usage.EvidenceObservedComplete,
		UsageQuantities: usage.UsageQuantities{
			InputTokens:             tokens(9 * million),
			OutputTokens:            tokens(3 * million),
			CachedInputTokens:       tokens(3 * million),
			CacheWriteInputTokens:   tokens(3 * million),
			CacheWrite5MInputTokens: tokens(million),
			CacheWrite1HInputTokens: tokens(million),
			AudioInputTokens:        tokens(2 * million),
			CachedAudioInputTokens:  tokens(million),
			AudioOutputTokens:       tokens(million),
			ImageInputTokens:        tokens(2 * million),
			CachedImageInputTokens:  tokens(million),
			ImageOutputTokens:       tokens(million),
		},
	}
	for _, test := range []struct {
		name  string
		price Price
		want  string
	}{
		{
			name: "specific rates",
			price: Price{
				TokenRates: TokenRates{
					InputPerMillion:             rate("1"),
					CachedInputPerMillion:       rate("2"),
					CacheWriteInputPerMillion:   rate("3"),
					CacheWrite5MInputPerMillion: rate("4"),
					CacheWrite1HInputPerMillion: rate("5"),
					OutputPerMillion:            rate("6"),
					AudioInputPerMillion:        rate("7"),
					CachedAudioInputPerMillion:  rate("8"),
					AudioOutputPerMillion:       rate("9"),
					ImageInputPerMillion:        rate("10"),
					CachedImageInputPerMillion:  rate("11"),
					ImageOutputPerMillion:       rate("12"),
				},
			},
			want: "78",
		},
		{
			name:  "text rates fallback",
			price: Price{TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("2")}},
			want:  "15",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, ok := NewRoutingPrice(RoutingPrice{Price: test.price}).Cost(u, settledAt, true, nil)
			if !ok || got.String() != test.want {
				t.Fatalf("Cost = %q, %v, want %s", got.String(), ok, test.want)
			}
		})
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

func TestCostBoundsCoverEveryApplicableTierAndWindow(t *testing.T) {
	t.Parallel()
	discount, err := NewRoutingDiscount(RoutingDiscount{Multiplier: "0.5"})
	if err != nil {
		t.Fatal(err)
	}
	startedAt := time.Date(2025, 6, 2, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, toolFee             string
		input                     int64
		wantWorkflow, wantRequest string
	}{
		{"middle tier is most expensive", "0", 300_000, "12.3", "6.15"},
		{"higher tiers outside the input limit", "0", 100_000, "0.45", "0.225"},
		{"tool fee without a call limit", "0.01", 300_000, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			price := NewRoutingPrice(RoutingPrice{Price: Price{
				TokenRates: TokenRates{InputPerMillion: rate("1"), OutputPerMillion: rate("2")}, PerRequest: rate("0.10"),
				Tiers: []PriceTier{
					{AboveInputTokens: 100_000, TokenRates: TokenRates{InputPerMillion: rate("40"), OutputPerMillion: rate("2")}},
					{AboveInputTokens: 200_000, TokenRates: TokenRates{InputPerMillion: rate("3"), OutputPerMillion: rate("2")}},
				},
				Windows: &PriceWindows{TimeZone: "UTC", Periods: []PriceWindowPeriod{
					{Days: []int{1}, Start: "09:00", End: "12:00", Multiplier: "1.5"},
					{Days: []int{3}, Start: "09:00", End: "12:00", Multiplier: "3"},
					{Days: []int{5}, Start: "09:00", End: "12:00", Multiplier: "2"},
				}},
				ToolCalls: map[string]string{"web_search": tc.toolFee},
			}})
			bound, priced := price.WorkflowModelCostBound(tc.input, 50_000, discount)
			if tc.wantWorkflow == "" {
				if priced {
					t.Fatalf("WorkflowModelCostBound = %s with a paid tool fee, want no bound", bound)
				}
				return
			}
			if !priced || bound.String() != tc.wantWorkflow {
				t.Fatalf("WorkflowModelCostBound = %s, priced = %t, want %s", bound, priced, tc.wantWorkflow)
			}
			if bound, priced := price.CostBound(tc.input, 50_000, true, startedAt, discount); !priced || bound.String() != tc.wantRequest {
				t.Fatalf("CostBound = %s, priced = %t, want %s", bound, priced, tc.wantRequest)
			}
		})
	}
}

func TestRetainedEvalAggregateUsageCannotChooseInvocationTiers(t *testing.T) {
	price := Price{ProviderKind: "openai", Model: "m", Operation: "generation", TokenRates: TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("0")}, Tiers: []PriceTier{{AboveInputTokens: 100_000, TokenRates: TokenRates{InputPerMillion: new("3"), OutputPerMillion: new("0")}}}}
	evidence := usage.AttemptUsage{Evidence: usage.EvidenceObservedComplete, Deferred: true, UsageQuantities: usage.UsageQuantities{InvocationCount: new(int64(2)), InputTokens: new(int64(120_000)), OutputTokens: new(int64(0))}}
	if cost, priced := NewRoutingPrice(RoutingPrice{Price: price}).Cost(evidence, time.Now(), true, nil); priced {
		t.Fatalf("two 60k invocations charged aggregate tier: %s", cost.String())
	}
	card := RoutingCardRevision{}.WithPrices([]RoutingPrice{*NewRoutingPrice(RoutingPrice{Price: price})})
	if charge, priced := card.Charge(evidence, time.Now(), true, nil, "openai", "openai", "m", "generation"); priced {
		t.Fatalf("explicit rate card charged aggregate tier: %s", charge.String())
	}
	evidence.InvocationCount = new(int64(1))
	evidence.InputTokens = new(int64(60_000))
	if cost, priced := NewRoutingPrice(RoutingPrice{Price: price}).Cost(evidence, time.Now(), true, nil); !priced || cost.String() != "0.06" {
		t.Fatalf("single invocation pricing changed: %s %v", cost.String(), priced)
	}
}
