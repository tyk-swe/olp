package pricing

import (
	"testing"

	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/management/contract"
)

func TestPriceConversionPreservesNullableAndWindowShape(t *testing.T) {
	t.Parallel()
	input := "1.25"
	entry := contract.ConfigurationPriceEntry{
		InputPerMillion: nullable.NewNullableWithValue(input),
		Tiers:           nullable.NewNullableWithValue([]contract.PriceTier{{AboveInputTokens: 100}}),
		Windows:         nullable.NewNullableWithValue(contract.PriceWindows{TimeZone: "UTC"}),
	}
	price, err := parsePrice(entry)
	if err != nil {
		t.Fatal(err)
	}
	if price.Rate.InputPerMillion == nil || *price.Rate.InputPerMillion != input {
		t.Fatalf("parsed input rate = %v, want %q", price.Rate.InputPerMillion, input)
	}
	if len(price.Rate.Tiers) != 1 || price.Rate.Tiers[0].InputPerMillion != nil {
		t.Fatalf("unspecified nested tier rate = %v, want nil", price.Rate.Tiers)
	}
	if price.Rate.Windows == nil || price.Rate.Windows.Periods == nil {
		t.Fatalf("parsed window periods = %v, want a nonnil empty list", price.Rate.Windows)
	}
	rendered, err := renderPrice(price)
	if err != nil {
		t.Fatal(err)
	}
	if !rendered.CachedInputPerMillion.IsNull() {
		t.Fatal("unpriced cached input should render as explicit null")
	}
	windows, err := rendered.Windows.Get()
	if err != nil || windows.Periods == nil {
		t.Fatalf("rendered window periods = %v, want a nonnil empty list (err %v)", windows.Periods, err)
	}
}
