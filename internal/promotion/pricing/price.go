package pricing

import (
	"cmp"
	"math/big"
	"slices"
	"strings"

	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Price struct {
	Provider *string
	Rate     rates.Price
}

func parsePrice(entry contract.ConfigurationPriceEntry) (Price, error) {
	rate, err := promotion.ConvertContract[rates.Price](entry)
	if err != nil {
		return Price{}, err
	}
	rate.VendorID = promotion.Trimmed(rate.VendorID)
	rate.Model = strings.TrimSpace(rate.Model)
	rate.Currency = strings.ToUpper(strings.TrimSpace(rate.Currency))
	if len(rate.Tiers) == 0 {
		rate.Tiers = nil
	}
	if rate.Windows != nil {
		rate.Windows.Periods = ptr.NonNil(rate.Windows.Periods)
	}
	return Price{Provider: promotion.Trimmed(httpkit.Pointer(entry.Provider)), Rate: rate}, nil
}

func renderPrice(price Price) (contract.ConfigurationPriceEntry, error) {
	rate := price.Rate
	if rate.Windows != nil {
		windows := *rate.Windows
		windows.Periods = ptr.NonNil(windows.Periods)
		rate.Windows = &windows
	}
	entry, err := promotion.Convert[contract.ConfigurationPriceEntry](rate)
	if err != nil {
		return contract.ConfigurationPriceEntry{}, err
	}
	entry.Provider = httpkit.Nullable(price.Provider)
	return entry, nil
}

func renderPrices(prices []Price) ([]contract.ConfigurationPriceEntry, error) {
	return promotion.TryMap(slices.SortedFunc(slices.Values(prices), comparePrices), renderPrice)
}

func comparePrices(a, b Price) int {
	return cmp.Or(
		strings.Compare(a.Rate.ProviderKind, b.Rate.ProviderKind),
		strings.Compare(folded(a.Provider), folded(b.Provider)),
		strings.Compare(folded(a.Rate.VendorID), folded(b.Rate.VendorID)),
		strings.Compare(a.Rate.Model, b.Rate.Model),
		strings.Compare(a.Rate.Operation, b.Rate.Operation),
	)
}

func samePrices(want, have []Price, currency string) bool {
	sorted := func(prices []Price) []Price {
		return slices.SortedFunc(slices.Values(promotion.Map(prices, func(price Price) Price {
			return Price{Provider: price.Provider, Rate: withCurrency(price.Rate, cmp.Or(price.Rate.Currency, currency))}
		})), comparePrices)
	}
	return slices.EqualFunc(sorted(want), sorted(have), func(a, b Price) bool {
		return comparePrices(a, b) == 0 && pricebook.SamePrice(a.Rate, b.Rate)
	})
}

func withCurrency(rate rates.Price, currency string) rates.Price {
	priced := rate
	priced.Currency = currency
	return priced
}

func scoped(rate rates.Price, providerID *string) rates.Price {
	priced := rate
	priced.ProviderID = providerID
	return priced
}

func decimal(value string) (*big.Rat, bool) {
	return new(big.Rat).SetString(strings.TrimSpace(value))
}

func decimalEqual(a, b string) bool {
	x, okX := decimal(a)
	y, okY := decimal(b)
	return okX && okY && x.Cmp(y) == 0
}

func nonNegative(value string) bool {
	_, ok := decimal(value)
	return ok && !strings.HasPrefix(value, "-")
}

func folded(value *string) string {
	return strings.ToLower(ptr.Value(value))
}
