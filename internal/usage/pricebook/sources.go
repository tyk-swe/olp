package pricebook

import (
	"slices"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

// SamePrice reports whether two prices carry the same currency and rates across
// every component, comparing decimals by numeric value.
func SamePrice(a, b rates.Price) bool {
	rates := [][2]*string{
		{a.InputPerMillion, b.InputPerMillion},
		{a.CachedInputPerMillion, b.CachedInputPerMillion},
		{a.OutputPerMillion, b.OutputPerMillion},
		{a.CacheWriteInputPerMillion, b.CacheWriteInputPerMillion},
		{a.CacheWrite5MInputPerMillion, b.CacheWrite5MInputPerMillion},
		{a.CacheWrite1HInputPerMillion, b.CacheWrite1HInputPerMillion},
		{a.AudioInputPerMillion, b.AudioInputPerMillion},
		{a.CachedAudioInputPerMillion, b.CachedAudioInputPerMillion},
		{a.AudioOutputPerMillion, b.AudioOutputPerMillion},
		{a.ImageInputPerMillion, b.ImageInputPerMillion},
		{a.CachedImageInputPerMillion, b.CachedImageInputPerMillion},
		{a.ImageOutputPerMillion, b.ImageOutputPerMillion},
		{a.UnitPrice, b.UnitPrice},
		{a.PerRequest, b.PerRequest},
		{a.BatchMultiplier, b.BatchMultiplier},
		{a.TrainingPerMillion, b.TrainingPerMillion},
		{a.StoragePerGiBDay, b.StoragePerGiBDay},
		{a.CacheStoragePerMillionTokenHour, b.CacheStoragePerMillionTokenHour},
	}
	for _, pair := range rates {
		if (pair[0] == nil) != (pair[1] == nil) {
			return false
		}
		if pair[0] != nil && !sameRate(*pair[0], *pair[1]) {
			return false
		}
	}
	return a.Currency == b.Currency && sameToolCallFees(a.ToolCalls, b.ToolCalls) &&
		sameToolCallFees(a.ContainerPerSession, b.ContainerPerSession) &&
		sameTiers(a.Tiers, b.Tiers) && sameWindows(a.Windows, b.Windows)
}

// sameToolCallFees compares two fee maps by tool and value.
func sameToolCallFees(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for tool, fee := range a {
		other, ok := b[tool]
		if !ok || !sameRate(fee, other) {
			return false
		}
	}
	return true
}

// sameTiers compares two tier lists element by element.
func sameTiers(a, b []rates.PriceTier) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		left, right := a[index], b[index]
		if left.AboveInputTokens != right.AboveInputTokens {
			return false
		}
		rates := [][2]*string{
			{left.InputPerMillion, right.InputPerMillion},
			{left.CachedInputPerMillion, right.CachedInputPerMillion},
			{left.CacheWriteInputPerMillion, right.CacheWriteInputPerMillion},
			{left.CacheWrite5MInputPerMillion, right.CacheWrite5MInputPerMillion},
			{left.CacheWrite1HInputPerMillion, right.CacheWrite1HInputPerMillion},
			{left.OutputPerMillion, right.OutputPerMillion},
			{left.AudioInputPerMillion, right.AudioInputPerMillion},
			{left.CachedAudioInputPerMillion, right.CachedAudioInputPerMillion},
			{left.AudioOutputPerMillion, right.AudioOutputPerMillion},
			{left.ImageInputPerMillion, right.ImageInputPerMillion},
			{left.CachedImageInputPerMillion, right.CachedImageInputPerMillion},
			{left.ImageOutputPerMillion, right.ImageOutputPerMillion},
		}
		for _, pair := range rates {
			if (pair[0] == nil) != (pair[1] == nil) {
				return false
			}
			if pair[0] != nil && !sameRate(*pair[0], *pair[1]) {
				return false
			}
		}
	}
	return true
}

// sameWindows compares two window sets: the zone, and the periods as a set of
// day, start, end and multiplier.
func sameWindows(a, b *rates.PriceWindows) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	if a == nil || a.TimeZone != b.TimeZone || len(a.Periods) != len(b.Periods) {
		return a == nil
	}
	key := func(p rates.PriceWindowPeriod) string {
		days := slices.Clone(p.Days)
		slices.Sort(days)
		var text strings.Builder
		for _, day := range days {
			text.WriteString(strconv.Itoa(day))
			text.WriteByte(',')
		}
		return text.String() + p.Start + "-" + p.End
	}
	rateAt := func(w *rates.PriceWindows, k string) *string {
		for index := range w.Periods {
			if key(w.Periods[index]) == k {
				return &w.Periods[index].Multiplier
			}
		}
		return nil
	}
	for _, period := range a.Periods {
		other := rateAt(b, key(period))
		if other == nil || !sameRate(period.Multiplier, *other) {
			return false
		}
	}
	return true
}

// sameRate compares two decimal rates by value: numeric(24,12) columns read back
// padded to twelve fractional digits while source text keeps its own scale.
func sameRate(a, b string) bool {
	x, errA := decimal.NewFromString(a)
	y, errB := decimal.NewFromString(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return x.Equal(y)
}

func MergeSourceOverrides(source, overrides []rates.Price, normalizer Normalizer) ([]rates.Price, error) {
	merged := map[string]rates.Price{}
	for _, price := range source {
		merged[DimensionKey(price)] = price
	}
	for _, override := range overrides {
		if isRemoval(override) {
			entry, err := normalizeRemovalDimensions(override, normalizer)
			if err != nil {
				return nil, err
			}
			delete(merged, DimensionKey(entry))
			continue
		}
		entry, err := normalizePrice(override, normalizer)
		if err != nil {
			return nil, err
		}
		merged[DimensionKey(entry)] = entry
	}
	prices := make([]rates.Price, 0, len(merged))
	for _, price := range merged {
		prices = append(prices, price)
	}
	slices.SortFunc(prices, func(a, b rates.Price) int {
		return strings.Compare(DimensionKey(a), DimensionKey(b))
	})
	return prices, nil
}

func normalizeRemovalDimensions(price rates.Price, normalizer Normalizer) (rates.Price, error) {
	entry := price
	entry.Model = strings.TrimSpace(entry.Model)
	entry.Currency = strings.ToUpper(strings.TrimSpace(entry.Currency))
	if !validProviderKind(entry.ProviderKind) || !usage.ValidOperation(entry.Operation) || entry.Model == "" {
		return rates.Price{}, problem.Invalid("overrides",
			"A removal override must name valid scoped dimensions.")
	}
	if entry.VendorID != nil {
		vendor := strings.TrimSpace(*entry.VendorID)
		kind, known := normalizer.VendorKind(vendor)
		if !known || kind != entry.ProviderKind {
			return rates.Price{}, problem.Invalid("overrides", "The pricing vendor must match the connector.")
		}
		entry.VendorID = &vendor
	}
	if entry.ProviderID != nil {
		id, err := ids.Parse(*entry.ProviderID)
		if err != nil {
			return rates.Price{}, problem.Invalid("overrides", "Use a valid provider identifier.")
		}
		entry.ProviderID = &id
	}
	return entry, nil
}
