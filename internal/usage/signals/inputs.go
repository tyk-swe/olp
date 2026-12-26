package signals

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const RefreshInterval = 10 * time.Second

const PerformanceMaxAge = 60 * time.Second

const PerformanceMinSamples = 20

type Performance struct {
	SampleCount int64     `json:"sample_count"`
	LatencyMS   float64   `json:"latency_ms"`
	Throughput  *float64  `json:"throughput"`
	ObservedAt  time.Time `json:"observed_at"`
}

type rateCardIndex struct {
	byProject    map[string]*RoutingRateCard
	byOrg        map[string]*RoutingRateCard
	installation *RoutingRateCard
}

type Inputs struct {
	priceIndex    map[routingPriceKey][]*rates.RoutingPrice
	discountIndex map[routingDiscountKey][]*rates.RoutingDiscount
	cards         *rateCardIndex
	performance   map[string]Performance
	organizations map[string]string
	refreshedAt   time.Time
}

func (i *Inputs) RefreshedAt() time.Time { return i.refreshedAt }

func (i Inputs) WithPerformance(at time.Time, values map[string]Performance) *Inputs {
	performance := make(map[string]Performance, len(values))
	for key, value := range values {
		performance[key] = Performance{SampleCount: value.SampleCount, LatencyMS: value.LatencyMS, Throughput: ptr.Clone(value.Throughput), ObservedAt: value.ObservedAt}
	}
	return &Inputs{priceIndex: i.priceIndex, discountIndex: i.discountIndex, cards: i.cards, organizations: i.organizations, performance: performance, refreshedAt: at}
}

func New(data Data) *Inputs {
	index := Inputs{
		priceIndex:    indexRoutingPrices(data.Prices),
		discountIndex: indexRoutingDiscounts(data.Discounts),
		cards:         indexRoutingRateCards(data.RateCards),
		organizations: maps.Clone(data.ProjectOrganizations),
	}
	return index.WithPerformance(data.RefreshedAt, data.Performance)
}

type Data struct {
	Prices      []rates.RoutingPrice
	Performance map[string]Performance
	// Discounts are the multipliers in force now plus every scheduled one;
	// the most specific scope at the plan time is pinned on the attempt.
	Discounts []rates.RoutingDiscount
	// RateCards are each owner's card with its in-force and scheduled
	// revisions; a request with an authority project resolves and pins one.
	RateCards            []RoutingRateCard
	ProjectOrganizations map[string]string
	RefreshedAt          time.Time
}

type routingPriceKey struct {
	kind, model, operation string
}

func indexRoutingPrices(prices []rates.RoutingPrice) map[routingPriceKey][]*rates.RoutingPrice {
	if len(prices) == 0 {
		return nil
	}
	index := make(map[routingPriceKey][]*rates.RoutingPrice)
	for n := range prices {
		price := new(prices[n].Clone())
		key := routingPriceKey{price.ProviderKind, price.Model, price.Operation}
		index[key] = append(index[key], price)
	}
	return index
}

// RoutingRateCard is one owner's card with its revisions and their explicit
// rates, parsed like routing prices.
type RoutingRateCard struct {
	ID             string  `json:"id"`
	OrganizationID *string `json:"organization_id"`
	ProjectID      *string `json:"project_id"`
	Revisions      []rates.RoutingCardRevision
}

func PerformanceKey(provider, model, operation, mode string) string {
	return provider + "\x00" + model + "\x00" + operation + "\x00" + mode
}

func (i *Inputs) Price(kind, provider, vendor, model, operation string, now time.Time) *rates.RoutingPrice {
	if i == nil || now.Sub(i.refreshedAt) > PerformanceMaxAge {
		return nil
	}
	var found *rates.RoutingPrice
	for _, v := range i.priceIndex[routingPriceKey{kind, model, operation}] {
		if v.EffectiveAt.After(now) || v.ProviderID != nil && *v.ProviderID != provider || v.VendorID != nil && *v.VendorID != vendor {
			continue
		}
		if found == nil || v.ScopePriority > found.ScopePriority || v.ScopePriority == found.ScopePriority && (v.EffectiveAt.After(found.EffectiveAt) || v.EffectiveAt.Equal(found.EffectiveAt) && v.Revision > found.Revision) {
			found = v
		}
	}
	if found == nil {
		return nil
	}
	pinned := found.Clone()
	pinned.ProviderID = &provider
	return &pinned
}

type routingDiscountKey struct {
	kind        string
	hasProvider bool
	providerID  string
	hasVendor   bool
	vendorID    string
}

func indexRoutingDiscounts(discounts []rates.RoutingDiscount) map[routingDiscountKey][]*rates.RoutingDiscount {
	if len(discounts) == 0 {
		return nil
	}
	index := make(map[routingDiscountKey][]*rates.RoutingDiscount)
	for n := range discounts {
		d := new(discounts[n].Clone())
		key := routingDiscountKey{kind: d.ProviderKind}
		if d.ProviderID != nil {
			key.hasProvider = true
			key.providerID = *d.ProviderID
		}
		if d.VendorID != nil {
			key.hasVendor = true
			key.vendorID = *d.VendorID
		}
		index[key] = append(index[key], d)
	}
	return index
}

func indexRoutingRateCards(cards []RoutingRateCard) *rateCardIndex {
	idx := &rateCardIndex{
		byProject: make(map[string]*RoutingRateCard),
		byOrg:     make(map[string]*RoutingRateCard),
	}
	for n := range cards {
		source := cards[n]
		c := &RoutingRateCard{ID: source.ID, OrganizationID: ptr.Clone(source.OrganizationID), ProjectID: ptr.Clone(source.ProjectID), Revisions: slices.Clone(source.Revisions)}
		switch {
		case c.ProjectID != nil:
			idx.byProject[*c.ProjectID] = c
		case c.OrganizationID != nil:
			idx.byOrg[*c.OrganizationID] = c
		default:
			idx.installation = c
		}
	}
	return idx
}

// Discount is the multiplier in force for one attempt's scope at `now`: the
// most specific scope wins (provider over vendor over kind), then the newest
// effective time, then the newest created time, then the greatest id.
func (i *Inputs) Discount(kind, provider, vendor string, now time.Time) *rates.RoutingDiscount {
	if i == nil || now.Sub(i.refreshedAt) > PerformanceMaxAge || len(i.discountIndex) == 0 {
		return nil
	}
	keys := [4]routingDiscountKey{
		{kind: kind, hasProvider: true, providerID: provider, hasVendor: true, vendorID: vendor},
		{kind: kind, hasProvider: true, providerID: provider},
		{kind: kind, hasVendor: true, vendorID: vendor},
		{kind: kind},
	}
	for _, key := range keys {
		var winner *rates.RoutingDiscount
		for _, candidate := range i.discountIndex[key] {
			if candidate.EffectiveAt.After(now) {
				continue
			}
			if winner == nil || candidate.PreferredTo(winner) {
				winner = candidate
			}
		}
		if winner != nil {
			return new(winner.Clone())
		}
	}
	return nil
}

// RateCardRevision is the resolved card revision for a consumer at `now`:
// the most specific card — project, then its organization, then the
// installation — that has a revision in force; a card whose revisions all
// start in the future falls through to the next scope. Known reports the
// inputs are fresh enough to decide; when they are not the caller must leave
// the attempt unpinned rather than pin "no card".
func (i *Inputs) RateCardRevision(projectID *string, now time.Time) (revision *rates.RoutingCardRevision, known bool) {
	if i == nil || now.Sub(i.refreshedAt) > PerformanceMaxAge {
		return nil, false
	}
	if i.cards == nil {
		return nil, true
	}
	inForce := func(card *RoutingRateCard) *rates.RoutingCardRevision {
		if card == nil {
			return nil
		}
		var found *rates.RoutingCardRevision
		for index := range card.Revisions {
			candidate := &card.Revisions[index]
			if candidate.EffectiveAt.After(now) {
				continue
			}
			if found == nil || candidate.EffectiveAt.After(found.EffectiveAt) ||
				candidate.EffectiveAt.Equal(found.EffectiveAt) && candidate.Revision > found.Revision {
				found = candidate
			}
		}
		return found
	}
	var projectCard, organizationCard *RoutingRateCard
	if projectID != nil {
		projectCard = i.cards.byProject[*projectID]
		organizationCard = i.cards.byOrg[i.organizations[*projectID]]
	}
	for _, card := range []*RoutingRateCard{projectCard, organizationCard, i.cards.installation} {
		if found := inForce(card); found != nil {
			return new(*found), true
		}
	}
	return nil, true
}

func (i *Inputs) Metrics(provider, model, operation, mode string, now time.Time) *Performance {
	if i == nil || now.Sub(i.refreshedAt) > PerformanceMaxAge {
		return nil
	}
	p, ok := i.performance[PerformanceKey(provider, model, operation, mode)]
	if !ok || p.SampleCount < PerformanceMinSamples || now.Sub(p.ObservedAt) > 5*time.Minute {
		return nil
	}
	p.Throughput = ptr.Clone(p.Throughput)
	return &p
}

func (p Performance) MarshalJSON() ([]byte, error) {
	var throughput *int64
	if p.Throughput != nil {
		v := int64(math.Floor(*p.Throughput))
		throughput = &v
	}
	return json.Marshal(struct {
		Latency    int64     `json:"latency_ms"`
		Samples    int64     `json:"samples"`
		Throughput *int64    `json:"output_tokens_per_second"`
		ObservedAt time.Time `json:"observed_at"`
	}{int64(math.Ceil(p.LatencyMS)), p.SampleCount, throughput, p.ObservedAt})
}
