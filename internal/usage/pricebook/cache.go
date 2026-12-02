package pricebook

import (
	"sync"

	"github.com/tyk-swe/olp/internal/usage/rates"
)

const maxPinnedPricingCacheEntries = 4096

type pinnedPricingKey struct {
	providerID         string
	providerRevisionID string
	pricingRevisionID  string
	vendorSet          bool
	vendorID           string
	model              string
	operation          string
	discountSet        bool
	discountID         string
	rateCardSet        bool
	rateCardRevisionID string
}

type cachedPricingInputs struct {
	inputs   pricingInputs
	price    *rates.Price
	explicit *rates.Price
}

var (
	pinnedCacheMu sync.RWMutex
	pinnedCache   = make(map[pinnedPricingKey]cachedPricingInputs)
)

func pinnedCacheKey(providerID, model, operation string, pin routingPin) (pinnedPricingKey, bool) {
	if !pin.pinned || pin.pricingRevisionID == nil || pin.providerRevisionID == nil ||
		!pin.discountPinned || !pin.rateCardPinned || !pin.commitmentPinned || pin.commitmentID != nil {
		return pinnedPricingKey{}, false
	}
	key := pinnedPricingKey{
		providerID:         providerID,
		providerRevisionID: *pin.providerRevisionID,
		pricingRevisionID:  *pin.pricingRevisionID,
		model:              model,
		operation:          operation,
	}
	if pin.vendorID != nil {
		key.vendorSet = true
		key.vendorID = *pin.vendorID
	}
	if pin.discountID != nil {
		key.discountSet = true
		key.discountID = *pin.discountID
	}
	if pin.rateCardRevisionID != nil {
		key.rateCardSet = true
		key.rateCardRevisionID = *pin.rateCardRevisionID
	}
	return key, true
}

func loadPinnedPricing(key pinnedPricingKey) (cachedPricingInputs, bool) {
	pinnedCacheMu.RLock()
	entry, ok := pinnedCache[key]
	pinnedCacheMu.RUnlock()
	return entry, ok
}

func storePinnedPricing(key pinnedPricingKey, in pricingInputs) (cachedPricingInputs, error) {
	entry := cachedPricingInputs{inputs: in}
	if len(in.priceDoc) > 0 {
		decoded, err := rates.DecodePriceRowJSON(in.priceDoc)
		if err != nil {
			return cachedPricingInputs{}, err
		}
		entry.price = &decoded
	}
	if len(in.explicitDoc) > 0 {
		decoded, err := rates.DecodePriceRowJSON(in.explicitDoc)
		if err != nil {
			return cachedPricingInputs{}, err
		}
		entry.explicit = &decoded
	}
	pinnedCacheMu.Lock()
	if len(pinnedCache) >= maxPinnedPricingCacheEntries {
		clear(pinnedCache)
	}
	pinnedCache[key] = entry
	pinnedCacheMu.Unlock()
	return entry, nil
}
