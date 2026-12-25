package signals

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/usage/rates"
)

func TestRoutingPriceSelectsApplicableRevision(t *testing.T) {
	now := time.Unix(1700000000, 0)
	price := func(id, kind, model, operation string, provider, vendor *string, at time.Time, revision int) rates.RoutingPrice {
		return *rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: kind, Model: model, Operation: operation, ProviderID: provider, VendorID: vendor, TokenRates: rates.TokenRates{InputPerMillion: new("1.25"), OutputPerMillion: new("2.5")}, Currency: "USD"}, RevisionID: id, Revision: revision, EffectiveAt: at})
	}
	prices := []rates.RoutingPrice{
		price("kind", "openai", "model", "generation", nil, nil, now.Add(-time.Hour), 1),
		price("vendor", "openai", "model", "generation", nil, new("vendor"), now.Add(-time.Hour), 1),
		price("provider", "openai", "model", "generation", new("provider"), nil, now.Add(-2*time.Hour), 1),
		price("provider-newer", "openai", "model", "generation", new("provider"), nil, now.Add(-time.Hour), 1),
		price("provider-revised", "openai", "model", "generation", new("provider"), nil, now.Add(-time.Hour), 2),
		price("provider-tied", "openai", "model", "generation", new("provider"), nil, now.Add(-time.Hour), 2),
		price("scheduled", "openai", "model", "generation", new("provider"), nil, now.Add(time.Second), 3),
		price("both", "openai", "model", "generation", new("provider"), new("specific"), now.Add(-3*time.Hour), 1),
		price("other-kind", "anthropic", "model", "generation", nil, nil, now, 1),
		price("other-model", "openai", "other", "generation", nil, nil, now, 1),
		price("other-operation", "openai", "model", "embeddings", nil, nil, now, 1),
	}
	inputs := New(Data{Prices: prices, RefreshedAt: now})
	for _, tc := range []struct {
		name, kind, model, operation, provider, vendor, want string
		at                                                   time.Time
		priority                                             int
	}{
		{"provider precedence and revision tie", "openai", "model", "generation", "provider", "vendor", "provider-revised", now, 2},
		{"vendor fallback", "openai", "model", "generation", "other", "vendor", "vendor", now, 1},
		{"kind fallback", "openai", "model", "generation", "other", "other", "kind", now, 0},
		{"both scope constraints", "openai", "model", "generation", "provider", "specific", "both", now, 3},
		{"scheduled boundary", "openai", "model", "generation", "provider", "vendor", "scheduled", now.Add(time.Second), 2},
		{"freshness boundary", "openai", "model", "generation", "other", "vendor", "vendor", now.Add(PerformanceMaxAge), 1},
		{"stale", "openai", "model", "generation", "provider", "vendor", "", now.Add(PerformanceMaxAge + time.Nanosecond), 0},
		{"missing bucket", "openai", "missing", "generation", "provider", "vendor", "", now, 0},
		{"kind isolation", "anthropic", "model", "generation", "provider", "vendor", "other-kind", now, 0},
		{"model isolation", "openai", "other", "generation", "provider", "vendor", "other-model", now, 0},
		{"operation isolation", "openai", "model", "embeddings", "provider", "vendor", "other-operation", now, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := inputs.Price(tc.kind, tc.provider, tc.vendor, tc.model, tc.operation, tc.at)
			if tc.want == "" {
				if got != nil {
					t.Fatalf("unexpected price %+v", got)
				}
				return
			}
			if got == nil || got.RevisionID != tc.want || got.ScopePriority != tc.priority || got.ProviderID == nil || *got.ProviderID != tc.provider {
				t.Fatalf("price %+v, want revision %s for provider %s with priority %d", got, tc.want, tc.provider, tc.priority)
			}
			if got.InputPerMillion == nil || *got.InputPerMillion != *prices[0].InputPerMillion || got.OutputPerMillion == nil || *got.OutputPerMillion != *prices[0].OutputPerMillion || got.Currency != prices[0].Currency {
				t.Fatalf("price lost its rates or currency: %+v", got)
			}
			original := *got
			got.ProviderID = new("changed")
			got.Revision = -1
			if again := inputs.Price(tc.kind, tc.provider, tc.vendor, tc.model, tc.operation, tc.at); !reflect.DeepEqual(again, &original) {
				t.Fatal("modifying the returned price changed later requests")
			}
		})
	}
}

func TestRoutingMeasurementsDetachNestedValues(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := PerformanceKey("provider", "fixture", "generation", "streaming")
	price := *rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		ProviderKind: "kind", Model: "fixture", Operation: "generation",
		TokenRates: rates.TokenRates{InputPerMillion: new("1")},
		ToolCalls:  map[string]string{"lookup": "2"},
		Tiers:      []rates.PriceTier{{AboveInputTokens: 5, TokenRates: rates.TokenRates{OutputPerMillion: new("3")}}},
		Windows:    &rates.PriceWindows{TimeZone: "UTC", Periods: []rates.PriceWindowPeriod{{Days: []int{1}, Start: "00:00", End: "01:00", Multiplier: "2"}}},
	}})
	card := rates.RoutingCardRevision{ID: "card"}.WithPrices([]rates.RoutingPrice{price})
	data := New(Data{RefreshedAt: now, Prices: []rates.RoutingPrice{price}, RateCards: []RoutingRateCard{{Revisions: []rates.RoutingCardRevision{card}}},
		Performance: map[string]Performance{key: {SampleCount: PerformanceMinSamples, Throughput: new(4.0), ObservedAt: now}},
		Discounts:   []rates.RoutingDiscount{{ProviderKind: "kind", ProviderID: new("provider"), Multiplier: "1"}},
	})
	lookup := func() *rates.RoutingPrice { return data.Price("kind", "provider", "", "fixture", "generation", now) }
	discount := func() *rates.RoutingDiscount { return data.Discount("kind", "provider", "", now) }
	metrics := func() *Performance { return data.Metrics("provider", "fixture", "generation", "streaming", now) }
	received := lookup()
	*received.InputPerMillion = "99"
	received.ToolCalls["lookup"] = "99"
	*received.Tiers[0].OutputPerMillion = "99"
	received.Windows.Periods[0].Days[0] = 2
	*discount().ProviderID = "different"
	*metrics().Throughput = 99
	revision, _ := data.RateCardRevision(nil, now)
	revision.ID = "different"
	explicit := revision.Explicit("kind", "", "fixture", "generation")
	*explicit.InputPerMillion = "98"
	again := lookup()
	if *again.InputPerMillion != "1" || again.ToolCalls["lookup"] != "2" || *again.Tiers[0].OutputPerMillion != "3" || again.Windows.Periods[0].Days[0] != 1 || discount() == nil || *metrics().Throughput != 4 {
		t.Errorf("mutation reached later routing inputs: %+v", again)
	}
	if next, _ := data.RateCardRevision(nil, now); next.ID != "card" || *next.Explicit("kind", "", "fixture", "generation").InputPerMillion != "1" {
		t.Fatal("a caller edited the cached rate card")
	}
}

func TestRoutingDiscountSelectsApplicableScope(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	discount := func(id, kind string, provider, vendor *string, multiplier string, effectiveAt, createdAt time.Time) rates.RoutingDiscount {
		d, err := rates.NewRoutingDiscount(rates.RoutingDiscount{
			ID:           id,
			ProviderKind: kind,
			ProviderID:   provider,
			VendorID:     vendor,
			Multiplier:   multiplier,
			EffectiveAt:  effectiveAt,
			CreatedAt:    createdAt,
		})
		if err != nil {
			t.Fatalf("NewRoutingDiscount(%s): %v", id, err)
		}
		return *d
	}

	discounts := []rates.RoutingDiscount{
		// Kind-only tier
		discount("kind-only", "openai", nil, nil, "0.95", now.Add(-2*time.Hour), now.Add(-2*time.Hour)),
		// Vendor-only tier
		discount("vendor-only", "openai", nil, new("vendor-a"), "0.90", now.Add(-2*time.Hour), now.Add(-2*time.Hour)),
		// Provider-only tier with tie-breaking candidates (EffectiveAt, CreatedAt, ID)
		discount("provider-old-eff", "openai", new("prov-a"), nil, "0.88", now.Add(-3*time.Hour), now.Add(-time.Hour)),
		discount("provider-old-created", "openai", new("prov-a"), nil, "0.87", now.Add(-time.Hour), now.Add(-2*time.Hour)),
		discount("provider-id-a", "openai", new("prov-a"), nil, "0.86", now.Add(-time.Hour), now.Add(-time.Hour)),
		discount("provider-id-z", "openai", new("prov-a"), nil, "0.85", now.Add(-time.Hour), now.Add(-time.Hour)),
		discount("provider-future", "openai", new("prov-a"), nil, "0.80", now.Add(time.Second), now.Add(-time.Minute)),
		// Provider+vendor tier (active)
		discount("both-active", "openai", new("prov-a"), new("vendor-specific"), "0.75", now.Add(-3*time.Hour), now.Add(-3*time.Hour)),
		// Provider+vendor tier with only a future-scheduled entry (must fall through to provider-only)
		discount("both-future-only", "openai", new("prov-a"), new("vendor-future"), "0.70", now.Add(time.Second), now.Add(-time.Hour)),
		// Provider-only tier with only a future-scheduled entry (must fall through to vendor-only)
		discount("prov-future-only", "openai", new("prov-future"), nil, "0.82", now.Add(time.Second), now.Add(-time.Hour)),
		// Empty-string pointer vs nil pointer distinction
		discount("empty-vendor-ptr", "openai", nil, new(""), "0.91", now.Add(-time.Hour), now.Add(-time.Hour)),
		discount("empty-provider-ptr", "openai", new(""), nil, "0.84", now.Add(-time.Hour), now.Add(-time.Hour)),
		// Other kind isolation
		discount("other-kind", "anthropic", nil, nil, "0.92", now.Add(-time.Hour), now.Add(-time.Hour)),
	}

	inputs := New(Data{Discounts: discounts, RefreshedAt: now})

	for _, tc := range []struct {
		name, kind, provider, vendor, wantID, wantMultiplier string
		at                                                   time.Time
	}{
		{"provider plus vendor beats all", "openai", "prov-a", "vendor-specific", "both-active", "0.75", now},
		{"provider beats vendor and breaks ties by effective, created, id", "openai", "prov-a", "vendor-a", "provider-id-z", "0.85", now},
		{"vendor beats kind", "openai", "other-prov", "vendor-a", "vendor-only", "0.90", now},
		{"kind fallback when vendor non-empty", "openai", "other-prov", "other-vendor", "kind-only", "0.95", now},
		{"future provider+vendor falls through to active provider", "openai", "prov-a", "vendor-future", "provider-id-z", "0.85", now},
		{"future provider+vendor activates at exact boundary", "openai", "prov-a", "vendor-future", "both-future-only", "0.70", now.Add(time.Second)},
		{"future provider-only falls through to active vendor", "openai", "prov-future", "vendor-a", "vendor-only", "0.90", now},
		{"future provider-only activates at exact boundary", "openai", "prov-future", "vendor-a", "prov-future-only", "0.82", now.Add(time.Second)},
		{"empty vendor pointer matches empty vendor over nil kind", "openai", "other-prov", "", "empty-vendor-ptr", "0.91", now},
		{"empty provider pointer matches empty provider over empty vendor", "openai", "", "", "empty-provider-ptr", "0.84", now},
		{"empty provider pointer does not match non-empty provider", "openai", "other-prov", "other-vendor", "kind-only", "0.95", now},
		{"kind isolation", "anthropic", "prov-a", "vendor-specific", "other-kind", "0.92", now},
		{"missing kind", "gemini", "prov-a", "vendor-a", "", "", now},
		{"freshness boundary", "openai", "other-prov", "vendor-a", "vendor-only", "0.90", now.Add(PerformanceMaxAge)},
		{"stale inputs return nil", "openai", "prov-a", "vendor-specific", "", "", now.Add(PerformanceMaxAge + time.Nanosecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := inputs.Discount(tc.kind, tc.provider, tc.vendor, tc.at)
			if tc.wantID == "" {
				if got != nil {
					t.Fatalf("got discount %+v, want nil", got)
				}
				return
			}
			if got == nil || got.ID != tc.wantID || got.Multiplier != tc.wantMultiplier {
				t.Fatalf("got discount %+v, want ID=%q multiplier=%q", got, tc.wantID, tc.wantMultiplier)
			}
			original := got.Clone()
			if got.ProviderID != nil {
				*got.ProviderID = "mutated-provider"
			}
			if got.VendorID != nil {
				*got.VendorID = "mutated-vendor"
			}
			got.ID = "mutated-id"
			got.Multiplier = "0.01"
			if again := inputs.Discount(tc.kind, tc.provider, tc.vendor, tc.at); !reflect.DeepEqual(again, &original) {
				t.Fatalf("mutating returned discount affected subsequent lookup: got %+v, want %+v", again, &original)
			}
		})
	}

	t.Run("nil receiver returns nil", func(t *testing.T) {
		var nilInputs *Inputs
		if got := nilInputs.Discount("openai", "prov-a", "vendor-a", now); got != nil {
			t.Fatalf("got %+v, want nil", got)
		}
	})

	t.Run("empty discount index returns nil", func(t *testing.T) {
		empty := New(Data{RefreshedAt: now})
		if got := empty.Discount("openai", "prov-a", "vendor-a", now); got != nil {
			t.Fatalf("got %+v, want nil", got)
		}
	})

	t.Run("WithPerformance shares discount index", func(t *testing.T) {
		later := now.Add(2 * PerformanceMaxAge)
		refreshed := inputs.WithPerformance(later, nil)
		got := refreshed.Discount("openai", "prov-a", "vendor-specific", later)
		if got == nil || got.ID != "both-active" {
			t.Fatalf("got %+v, want both-active", got)
		}
	})
}

func BenchmarkInputsDiscount(b *testing.B) {
	now := time.Unix(1700000000, 0)
	for _, count := range []int{10, 100, 1000, 10000} {
		b.Run(fmt.Sprintf("discounts=%d", count), func(b *testing.B) {
			discounts := make([]rates.RoutingDiscount, 0, count)
			discounts = append(discounts, rates.RoutingDiscount{
				ID:           "kind-default",
				ProviderKind: "openai",
				Multiplier:   "0.95",
				EffectiveAt:  now.Add(-time.Hour),
				CreatedAt:    now.Add(-time.Hour),
			})
			for n := 1; n < count; n++ {
				discounts = append(discounts, rates.RoutingDiscount{
					ID:           fmt.Sprintf("disc-%05d", n),
					ProviderKind: "openai",
					ProviderID:   new(fmt.Sprintf("provider-%05d", n)),
					Multiplier:   "0.90",
					EffectiveAt:  now.Add(-time.Hour),
					CreatedAt:    now.Add(-time.Hour),
				})
			}
			inputs := New(Data{Discounts: discounts, RefreshedAt: now})
			targetProvider := fmt.Sprintf("provider-%05d", count-1)
			b.ResetTimer()
			for b.Loop() {
				if got := inputs.Discount("openai", targetProvider, "vendor-none", now); got == nil {
					b.Fatal("expected discount")
				}
			}
		})
	}
}
