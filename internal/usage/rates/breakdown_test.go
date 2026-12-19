package rates

import (
	"testing"

	"github.com/tyk-swe/olp/internal/usage"
)

func TestApplyMarkupKeepsFullQuotedCharge(t *testing.T) {
	t.Parallel()
	charge, ok := ApplyMarkup(MaxCost(), "1.5")
	if !ok || charge.String() != "1499999999999.999999999999" {
		t.Fatalf("marked-up charge = %s, priced = %v", charge.String(), ok)
	}
}

func TestEvaluatePriceForValidMediaUnits(t *testing.T) {
	t.Parallel()
	price := Price{UnitPrice: rate("2")}
	discount, err := NewRoutingDiscount(RoutingDiscount{Multiplier: "0.75"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mediaUnits       string
		list, contracted string
	}{
		{"-0.000000", "0", "0"},
		{"1000000000000", "2000000000000", "1500000000000"},
	} {
		t.Run(tc.mediaUnits, func(t *testing.T) {
			u := usage.AttemptUsage{
				Evidence:        usage.EvidenceObservedComplete,
				UsageQuantities: usage.UsageQuantities{MediaUnits: &tc.mediaUnits},
			}
			if _, err := usage.ValidateUsage(&u, 0); err != nil {
				t.Fatal(err)
			}
			got := EvaluatePrice(&price, u, settledAt, true, rate("0.75"))
			if !got.Complete || got.ListCost.String() != tc.list || got.Cost.String() != tc.contracted {
				t.Errorf("quote = %s list, %s contracted, complete = %v, want %s list and %s contracted",
					got.ListCost, got.Cost, got.Complete, tc.list, tc.contracted)
			}
			wantReserved := tc.contracted
			if tc.mediaUnits == "1000000000000" {
				wantReserved = MaxCost().String()
			}
			cost, ok := NewRoutingPrice(RoutingPrice{Price: price}).Cost(u, settledAt, true, discount)
			if !ok || cost.String() != wantReserved {
				t.Errorf("routing cost = %s, priced = %v, want %s", cost, ok, wantReserved)
			}
		})
	}
}
