package rates

import (
	"maps"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/ptr"
)

func (r TokenRates) clone() TokenRates {
	var copy TokenRates
	fields := copy.Fields()
	for i, field := range r.Fields() {
		*fields[i] = ptr.Clone(*field)
	}
	return copy
}

func (p Price) Clone() Price {
	tiers := slices.Clone(p.Tiers)
	for i, tier := range tiers {
		tiers[i].TokenRates = tier.TokenRates.clone()
	}
	windows := ptr.Clone(p.Windows)
	if windows != nil {
		windows.Periods = slices.Clone(p.Windows.Periods)
		for i, period := range windows.Periods {
			windows.Periods[i].Days = slices.Clone(period.Days)
		}
	}
	return Price{
		TrainingPerMillion: ptr.Clone(p.TrainingPerMillion), StoragePerGiBDay: ptr.Clone(p.StoragePerGiBDay),
		CacheStoragePerMillionTokenHour: ptr.Clone(p.CacheStoragePerMillionTokenHour),
		ContainerPerSession:             maps.Clone(p.ContainerPerSession), VendorID: ptr.Clone(p.VendorID),
		ProviderKind: p.ProviderKind, ProviderID: ptr.Clone(p.ProviderID), Model: p.Model, Operation: p.Operation,
		TokenRates: p.TokenRates.clone(), UnitPrice: ptr.Clone(p.UnitPrice), PerRequest: ptr.Clone(p.PerRequest),
		BatchMultiplier: ptr.Clone(p.BatchMultiplier), ToolCalls: maps.Clone(p.ToolCalls), Tiers: tiers, Windows: windows, Currency: p.Currency,
	}
}

func (p RoutingPrice) Clone() RoutingPrice {
	return RoutingPrice{Price: p.Price.Clone(), RevisionID: p.RevisionID, Revision: p.Revision, EffectiveAt: p.EffectiveAt, ScopePriority: p.ScopePriority, rates: p.rates}
}

func (d RoutingDiscount) Clone() RoutingDiscount {
	return RoutingDiscount{ID: d.ID, ProviderKind: d.ProviderKind, VendorID: ptr.Clone(d.VendorID), ProviderID: ptr.Clone(d.ProviderID),
		Multiplier: d.Multiplier, EffectiveAt: d.EffectiveAt, CreatedAt: d.CreatedAt, multiplierUnits: d.multiplierUnits}
}

func (r RoutingCardRevision) WithPrices(prices []RoutingPrice) RoutingCardRevision {
	var index map[explicitPriceKey][]*RoutingPrice
	if len(prices) > 0 {
		index = make(map[explicitPriceKey][]*RoutingPrice, len(prices))
		for i := range prices {
			cloned := prices[i].Clone()
			key := explicitPriceKey{cloned.ProviderKind, cloned.Model, cloned.Operation}
			index[key] = append(index[key], &cloned)
		}
	}
	return RoutingCardRevision{ID: r.ID, Revision: r.Revision, Markup: r.Markup, EffectiveAt: r.EffectiveAt, priceIndex: index, markupUnits: r.markupUnits}
}
