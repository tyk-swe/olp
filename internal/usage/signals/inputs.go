package signals

import (
	"context"
	"encoding/json"
	"iter"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Querier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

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
	discountIndex map[string][]*rates.RoutingDiscount
	cardIndex     *rateCardIndex
	watermark     staticWatermark
	staticAt      time.Time
	Prices        []rates.RoutingPrice
	Performance   map[string]Performance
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
	if len(prices) < 2 {
		return nil
	}
	index := make(map[routingPriceKey][]*rates.RoutingPrice)
	for n := range prices {
		price := &prices[n]
		key := routingPriceKey{price.ProviderKind, price.Model, price.Operation}
		index[key] = append(index[key], price)
	}
	return index
}

func candidates[K comparable, T any](index map[K][]*T, key K, source []T) iter.Seq[*T] {
	if index != nil {
		return slices.Values(index[key])
	}
	return func(yield func(*T) bool) {
		for n := range source {
			if !yield(&source[n]) {
				return
			}
		}
	}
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
	if i == nil || now.Sub(i.RefreshedAt) > PerformanceMaxAge {
		return nil
	}
	var found *rates.RoutingPrice
	for v := range candidates(i.priceIndex, routingPriceKey{kind, model, operation}, i.Prices) {
		if v.ProviderKind != kind || v.Model != model || v.Operation != operation || v.EffectiveAt.After(now) || v.ProviderID != nil && *v.ProviderID != provider || v.VendorID != nil && *v.VendorID != vendor {
			continue
		}
		if found == nil || v.ScopePriority > found.ScopePriority || v.ScopePriority == found.ScopePriority && (v.EffectiveAt.After(found.EffectiveAt) || v.EffectiveAt.Equal(found.EffectiveAt) && v.Revision > found.Revision) {
			found = v
		}
	}
	if found == nil {
		return nil
	}
	pinned := *found
	pinned.ProviderID = &provider
	return &pinned
}

func indexRoutingDiscounts(discounts []rates.RoutingDiscount) map[string][]*rates.RoutingDiscount {
	if len(discounts) == 0 {
		return nil
	}
	index := make(map[string][]*rates.RoutingDiscount)
	for n := range discounts {
		d := &discounts[n]
		index[d.ProviderKind] = append(index[d.ProviderKind], d)
	}
	return index
}

func indexRoutingRateCards(cards []RoutingRateCard) *rateCardIndex {
	idx := &rateCardIndex{
		byProject: make(map[string]*RoutingRateCard),
		byOrg:     make(map[string]*RoutingRateCard),
	}
	for n := range cards {
		c := &cards[n]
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
	if i == nil || now.Sub(i.RefreshedAt) > PerformanceMaxAge {
		return nil
	}
	var winner *rates.RoutingDiscount
	for candidate := range candidates(i.discountIndex, kind, i.Discounts) {
		if candidate.ProviderKind != kind || candidate.EffectiveAt.After(now) ||
			candidate.ProviderID != nil && *candidate.ProviderID != provider ||
			candidate.VendorID != nil && *candidate.VendorID != vendor {
			continue
		}
		if winner == nil || candidate.PreferredTo(winner) {
			winner = candidate
		}
	}
	if winner == nil {
		return nil
	}
	return new(*winner)
}

// RateCardRevision is the resolved card revision for a consumer at `now`:
// the most specific card — project, then its organization, then the
// installation — that has a revision in force; a card whose revisions all
// start in the future falls through to the next scope. Known reports the
// inputs are fresh enough to decide; when they are not the caller must leave
// the attempt unpinned rather than pin "no card".
func (i *Inputs) RateCardRevision(projectID *string, now time.Time) (revision *rates.RoutingCardRevision, known bool) {
	if i == nil || now.Sub(i.RefreshedAt) > PerformanceMaxAge {
		return nil, false
	}
	var organization string
	if projectID != nil {
		organization = i.ProjectOrganizations[*projectID]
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
	var projectCard, organizationCard, installationCard *RoutingRateCard
	if i.cardIndex != nil {
		if projectID != nil {
			projectCard = i.cardIndex.byProject[*projectID]
		}
		if organization != "" {
			organizationCard = i.cardIndex.byOrg[organization]
		}
		installationCard = i.cardIndex.installation
	} else {
		for index := range i.RateCards {
			candidate := &i.RateCards[index]
			switch {
			case projectID != nil && candidate.ProjectID != nil && *candidate.ProjectID == *projectID:
				projectCard = candidate
			case organization != "" && candidate.OrganizationID != nil && *candidate.OrganizationID == organization:
				organizationCard = candidate
			case candidate.ProjectID == nil && candidate.OrganizationID == nil:
				installationCard = candidate
			}
		}
	}
	for _, card := range []*RoutingRateCard{projectCard, organizationCard, installationCard} {
		if found := inForce(card); found != nil {
			return found, true
		}
	}
	return nil, true
}

func (i *Inputs) Metrics(provider, model, operation, mode string, now time.Time) *Performance {
	if i == nil || now.Sub(i.RefreshedAt) > PerformanceMaxAge {
		return nil
	}
	p, ok := i.Performance[PerformanceKey(provider, model, operation, mode)]
	if !ok || p.SampleCount < PerformanceMinSamples || now.Sub(p.ObservedAt) > 5*time.Minute {
		return nil
	}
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
