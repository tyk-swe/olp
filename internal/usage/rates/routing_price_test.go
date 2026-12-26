package rates

import (
	"fmt"
	"testing"
)

func explicitPrice(kind string, vendor *string, model, operation, input, output string) RoutingPrice {
	return *NewRoutingPrice(RoutingPrice{
		Price: Price{
			ProviderKind: kind,
			VendorID:     vendor,
			Model:        model,
			Operation:    operation,
			TokenRates: TokenRates{
				InputPerMillion:  new(input),
				OutputPerMillion: new(output),
			},
		},
	})
}

func TestRoutingCardRevisionExplicitLookup(t *testing.T) {
	t.Parallel()

	t.Run("unscoped match and fallback", func(t *testing.T) {
		t.Parallel()
		rev, err := NewRoutingCardRevision(RoutingCardRevision{ID: "card-1", Revision: 1, Markup: "1.2"})
		if err != nil {
			t.Fatalf("NewRoutingCardRevision: %v", err)
		}
		card := rev.WithPrices([]RoutingPrice{
			explicitPrice("openai", nil, "gpt-4o", "generation", "2", "8"),
		})

		got := card.Explicit("openai", "any-vendor", "gpt-4o", "generation")
		if got == nil || *got.InputPerMillion != "2" {
			t.Fatalf("Explicit = %+v, want input 2", got)
		}
		if miss := card.Explicit("openai", "", "other-model", "generation"); miss != nil {
			t.Fatalf("Explicit miss = %+v, want nil", miss)
		}

		baseCost, ok := ParseCost("10")
		if !ok {
			t.Fatal("ParseCost failed")
		}
		charged, ok := card.Charge(usageOf(1_000_000, 1_000_000), settledAt, true, &baseCost, "openai", "any-vendor", "gpt-4o", "generation")
		if !ok || charged.String() != "10" {
			t.Fatalf("Charge explicit = %q, %v, want 10", charged.String(), ok)
		}
		fallback, ok := card.Charge(usageOf(1_000_000, 1_000_000), settledAt, true, &baseCost, "openai", "any-vendor", "other-model", "generation")
		if !ok || fallback.String() != "12" {
			t.Fatalf("Charge markup fallback = %q, %v, want 12", fallback.String(), ok)
		}

		bound, ok := card.ChargeBound(1_000_000, 1_000_000, true, settledAt, baseCost, "openai", "any-vendor", "gpt-4o", "generation")
		if !ok || bound.String() != "10" {
			t.Fatalf("ChargeBound explicit = %q, %v, want 10", bound.String(), ok)
		}
		fallbackBound, ok := card.ChargeBound(1_000_000, 1_000_000, true, settledAt, baseCost, "openai", "any-vendor", "other-model", "generation")
		if !ok || fallbackBound.String() != "12" {
			t.Fatalf("ChargeBound markup fallback = %q, %v, want 12", fallbackBound.String(), ok)
		}
	})

	t.Run("vendor override wins regardless of order", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			prices []RoutingPrice
		}{
			{
				name: "unscoped before vendor",
				prices: []RoutingPrice{
					explicitPrice("openai", nil, "gpt-4o", "generation", "2", "8"),
					explicitPrice("openai", new("vendor-a"), "gpt-4o", "generation", "5", "15"),
				},
			},
			{
				name: "vendor before unscoped",
				prices: []RoutingPrice{
					explicitPrice("openai", new("vendor-a"), "gpt-4o", "generation", "5", "15"),
					explicitPrice("openai", nil, "gpt-4o", "generation", "2", "8"),
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				card := (RoutingCardRevision{ID: "card"}).WithPrices(tc.prices)
				if got := card.Explicit("openai", "vendor-a", "gpt-4o", "generation"); got == nil || *got.InputPerMillion != "5" {
					t.Fatalf("vendor match = %+v, want input 5", got)
				}
				if got := card.Explicit("openai", "vendor-b", "gpt-4o", "generation"); got == nil || *got.InputPerMillion != "2" {
					t.Fatalf("other vendor fallback = %+v, want input 2", got)
				}
				if got := card.Explicit("openai", "", "gpt-4o", "generation"); got == nil || *got.InputPerMillion != "2" {
					t.Fatalf("empty vendor fallback = %+v, want input 2", got)
				}
			})
		}
	})

	t.Run("duplicate tie-breaking", func(t *testing.T) {
		t.Parallel()
		card := (RoutingCardRevision{ID: "card"}).WithPrices([]RoutingPrice{
			explicitPrice("openai", nil, "gpt-4o", "generation", "1", "1"),
			explicitPrice("openai", nil, "gpt-4o", "generation", "2", "2"),
			explicitPrice("openai", new("vendor-a"), "gpt-4o", "generation", "10", "10"),
			explicitPrice("openai", new("vendor-a"), "gpt-4o", "generation", "20", "20"),
		})
		// First matching unscoped entry wins when no vendor matches.
		if got := card.Explicit("openai", "vendor-other", "gpt-4o", "generation"); got == nil || *got.InputPerMillion != "1" {
			t.Fatalf("duplicate unscoped = %+v, want first entry (input 1)", got)
		}
		// Last matching vendor entry wins when vendor matches.
		if got := card.Explicit("openai", "vendor-a", "gpt-4o", "generation"); got == nil || *got.InputPerMillion != "20" {
			t.Fatalf("duplicate vendor = %+v, want last entry (input 20)", got)
		}
	})

	t.Run("nil and empty revisions", func(t *testing.T) {
		t.Parallel()
		var nilRev *RoutingCardRevision
		if got := nilRev.Explicit("openai", "", "gpt-4o", "generation"); got != nil {
			t.Fatalf("nil receiver Explicit = %+v, want nil", got)
		}

		var zeroRev RoutingCardRevision
		if got := zeroRev.Explicit("openai", "", "gpt-4o", "generation"); got != nil {
			t.Fatalf("zero receiver Explicit = %+v, want nil", got)
		}

		emptyNil := zeroRev.WithPrices(nil)
		if emptyNil.priceIndex != nil {
			t.Fatalf("WithPrices(nil) priceIndex = %v, want nil", emptyNil.priceIndex)
		}
		if got := emptyNil.Explicit("openai", "", "gpt-4o", "generation"); got != nil {
			t.Fatalf("WithPrices(nil) Explicit = %+v, want nil", got)
		}

		emptySlice := zeroRev.WithPrices([]RoutingPrice{})
		if emptySlice.priceIndex != nil {
			t.Fatalf("WithPrices(empty) priceIndex = %v, want nil", emptySlice.priceIndex)
		}
	})

	t.Run("clone immutability and repeated WithPrices", func(t *testing.T) {
		t.Parallel()
		vendor := "vendor-a"
		input := []RoutingPrice{
			*NewRoutingPrice(RoutingPrice{
				Price: Price{
					ProviderKind: "openai",
					VendorID:     &vendor,
					Model:        "gpt-4o",
					Operation:    "generation",
					TokenRates:   TokenRates{InputPerMillion: new("3"), OutputPerMillion: new("9")},
					ToolCalls:    map[string]string{"web_search": "0.01"},
					Tiers:        []PriceTier{{AboveInputTokens: 1000, TokenRates: TokenRates{InputPerMillion: new("6")}}},
					Windows:      &PriceWindows{TimeZone: "UTC", Periods: []PriceWindowPeriod{{Days: []int{1}, Start: "00:00", End: "01:00", Multiplier: "2"}}},
				},
			}),
		}

		first := (RoutingCardRevision{ID: "card"}).WithPrices(input)

		// Mutate caller's slice and nested values after WithPrices.
		vendor = "mutated-vendor"
		*input[0].InputPerMillion = "999"
		input[0].ToolCalls["web_search"] = "999"
		*input[0].Tiers[0].InputPerMillion = "999"
		input[0].Windows.Periods[0].Days[0] = 5
		input[0].Model = "mutated-model"

		// Repeated WithPrices must not mutate the prior revision.
		second := first.WithPrices([]RoutingPrice{
			explicitPrice("anthropic", nil, "claude", "generation", "4", "12"),
		})

		got := first.Explicit("openai", "vendor-a", "gpt-4o", "generation")
		if got == nil {
			t.Fatal("first revision lost entry after caller mutation and repeated WithPrices")
		}
		if *got.InputPerMillion != "3" || got.ToolCalls["web_search"] != "0.01" ||
			*got.Tiers[0].InputPerMillion != "6" || got.Windows.Periods[0].Days[0] != 1 {
			t.Fatalf("caller mutation leaked into cached revision: %+v", got)
		}
		if first.Explicit("anthropic", "", "claude", "generation") != nil {
			t.Fatal("second WithPrices call leaked into first revision")
		}
		if second.Explicit("openai", "vendor-a", "gpt-4o", "generation") != nil {
			t.Fatal("first revision prices leaked into second revision")
		}

		// Mutating the Explicit return value must not mutate the cached entry.
		*got.InputPerMillion = "777"
		got.ToolCalls["web_search"] = "777"
		again := first.Explicit("openai", "vendor-a", "gpt-4o", "generation")
		if again == nil || *again.InputPerMillion != "3" || again.ToolCalls["web_search"] != "0.01" {
			t.Fatalf("Explicit return value mutation leaked into cached revision: %+v", again)
		}
	})
}

func TestRoutingCardRetainedRatesArePinned(t *testing.T) {
	t.Parallel()
	price := NewRoutingPrice(RoutingPrice{Price: Price{
		ProviderKind: "openai", Model: "m", Operation: "generation",
		TrainingPerMillion: new("1"), StoragePerGiBDay: new("2"),
		CacheStoragePerMillionTokenHour: new("3"), ContainerPerSession: map[string]string{"1g": "4"},
	}})
	card := (RoutingCardRevision{}).WithPrices([]RoutingPrice{*price})
	*price.TrainingPerMillion = "10"
	*price.StoragePerGiBDay = "20"
	*price.CacheStoragePerMillionTokenHour = "30"
	price.ContainerPerSession["1g"] = "40"

	u := completeUsage()
	u.TrainingTokens = new(int64(1_000_000))
	u.StorageByteSeconds = new(fmt.Sprint(storageGiBDayDivisor))
	u.CacheTokenSeconds = new(fmt.Sprint(cacheTokenHourDivisor))
	u.ContainerSessions = map[string]int64{"1g": 1}
	if got, ok := card.Charge(u, settledAt, true, nil, "openai", "", "m", "generation"); !ok || got.String() != "10" {
		t.Fatalf("charge after changing source rates = %v, %t, want pinned charge 10", got, ok)
	}
}

func BenchmarkRoutingCardRevision(b *testing.B) {
	baseCost, ok := ParseCost("1.25")
	if !ok {
		b.Fatal("ParseCost failed")
	}
	u := usageOf(50_000, 4_096)

	for _, count := range []int{10, 1_000, 10_000} {
		prices := make([]RoutingPrice, count)
		for i := range count {
			prices[i] = explicitPrice("openai", nil, fmt.Sprintf("model-%d", i), "generation", "3", "15")
		}
		targetModel := fmt.Sprintf("model-%d", count-1)
		rev, err := NewRoutingCardRevision(RoutingCardRevision{ID: "card", Revision: 1, Markup: "1.1"})
		if err != nil {
			b.Fatalf("NewRoutingCardRevision: %v", err)
		}
		card := rev.WithPrices(prices)

		b.Run(fmt.Sprintf("prices=%d", count), func(b *testing.B) {
			b.Run("Explicit/hit", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if got := card.Explicit("openai", "", targetModel, "generation"); got == nil {
						b.Fatal("expected hit")
					}
				}
			})
			b.Run("Explicit/miss", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if got := card.Explicit("openai", "", "missing-model", "generation"); got != nil {
						b.Fatal("expected miss")
					}
				}
			})
			b.Run("Charge/hit", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, ok := card.Charge(u, settledAt, true, &baseCost, "openai", "", targetModel, "generation"); !ok {
						b.Fatal("unpriced")
					}
				}
			})
			b.Run("Charge/miss", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, ok := card.Charge(u, settledAt, true, &baseCost, "openai", "", "missing-model", "generation"); !ok {
						b.Fatal("unpriced")
					}
				}
			})
			b.Run("ChargeBound/hit", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, ok := card.ChargeBound(50_000, 4_096, true, settledAt, baseCost, "openai", "", targetModel, "generation"); !ok {
						b.Fatal("unpriced")
					}
				}
			})
			b.Run("ChargeBound/miss", func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if _, ok := card.ChargeBound(50_000, 4_096, true, settledAt, baseCost, "openai", "", "missing-model", "generation"); !ok {
						b.Fatal("unpriced")
					}
				}
			})
		})
	}
}
