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

func TestRoutingDiscountSelectsApplicableMultiplier(t *testing.T) {
	now := time.Unix(1700000000, 0)
	earlier := now.Add(-time.Hour)
	provider, vendor := new("provider"), new("vendor")
	discount := func(id string, p, v *string, effective, created time.Time) rates.RoutingDiscount {
		return rates.RoutingDiscount{
			ID: id, ProviderKind: "kind", ProviderID: p, VendorID: v,
			EffectiveAt: effective, CreatedAt: created, Multiplier: "0.8",
		}
	}
	discounts := []rates.RoutingDiscount{
		discount("a", provider, nil, now, now),
		discount("b", provider, nil, now, now),
		discount("c", provider, nil, now, earlier),
		discount("d", provider, nil, earlier, now),
		discount("e", provider, nil, now.Add(time.Second), now),
		discount("both", provider, vendor, earlier, earlier),
		discount("vendor", nil, vendor, now, now),
		discount("second-vendor", nil, new("second"), now, now),
		discount("kind", nil, nil, now, now),
	}
	inputs := New(Data{Discounts: discounts, RefreshedAt: now})
	for _, tc := range []struct{ kind, provider, vendor, want string }{
		{"kind", *provider, *vendor, "both"},
		{"kind", *provider, "second", "b"},
		{"kind", "other", *vendor, "vendor"},
		{"kind", "other", "other", "kind"},
		{"missing", *provider, *vendor, ""},
	} {
		t.Run(fmt.Sprintf("%s/%s/%s", tc.kind, tc.provider, tc.vendor), func(t *testing.T) {
			lookup := func() *rates.RoutingDiscount { return inputs.Discount(tc.kind, tc.provider, tc.vendor, now) }
			got := lookup()
			if tc.want == "" {
				if got != nil {
					t.Fatalf("unexpected discount %+v", got)
				}
				return
			}
			if got == nil || got.ID != tc.want {
				t.Fatalf("got %+v, want discount %s", got, tc.want)
			}
			original := got.Multiplier
			got.Multiplier = "0.1"
			if again := lookup(); again == nil || again.Multiplier != original {
				t.Fatalf("changing the returned multiplier affected the next lookup: %+v", again)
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
