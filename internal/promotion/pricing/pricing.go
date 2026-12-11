package pricing

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oapi-codegen/nullable"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

const maxPrices = 10000

type Pricing struct {
	EffectiveAt time.Time
	Prices      []Price
}

type Desired struct {
	Pricing   *Pricing
	Discounts []Discount
	RateCards []RateCard
}

type Fragment struct {
	Pricing   nullable.Nullable[contract.ConfigurationPricingEntry]
	Discounts *[]contract.ConfigurationDiscountEntry
	RateCards *[]contract.ConfigurationRateCardEntry
}

func Parse(document contract.ConfigurationDocument) (Desired, error) {
	pricing, err := parsePricing(document.Pricing)
	if err != nil {
		return Desired{}, err
	}
	discounts, discountErr := parseDiscounts(ptr.Value(document.Discounts))
	if discountErr != nil {
		return Desired{}, discountErr
	}
	cards, cardErr := parseCards(ptr.Value(document.RateCards))
	if cardErr != nil {
		return Desired{}, cardErr
	}
	return Desired{Pricing: pricing, Discounts: discounts, RateCards: cards}, nil
}

func Read(ctx context.Context, q database.Queryer) (Desired, error) {
	providers, err := readProviders(ctx, q)
	if err != nil {
		return Desired{}, err
	}
	pricing, pricingErr := readPricing(ctx, q, providers)
	if pricingErr != nil {
		return Desired{}, pricingErr
	}
	discounts, discountErr := readDiscounts(ctx, q, providers)
	if discountErr != nil {
		return Desired{}, discountErr
	}
	cards, cardErr := readCards(ctx, q)
	if cardErr != nil {
		return Desired{}, cardErr
	}
	return Desired{Pricing: pricing, Discounts: discounts, RateCards: liveCards(cards)}, nil
}

func Render(state Desired) (Fragment, error) {
	pricing, err := renderPricing(state.Pricing)
	if err != nil {
		return Fragment{}, err
	}
	cards, cardErr := renderCards(state.RateCards)
	if cardErr != nil {
		return Fragment{}, cardErr
	}
	return Fragment{
		Pricing:   httpkit.Nullable(pricing),
		Discounts: promotion.Optional(renderDiscounts(state.Discounts)),
		RateCards: promotion.Optional(cards),
	}, nil
}

func Planner(desired Desired, names promotion.Names) promotion.Planner {
	return promotion.Planner{
		Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
			destination, err := readDestination(ctx, q, directory)
			if err != nil {
				return nil, err
			}
			if err := checkNames(desired, names, destination); err != nil {
				return nil, err
			}
			pricing, pricingErr := planPricing(ctx, q, desired.Pricing, destination.providers, time.Now())
			if pricingErr != nil {
				return nil, pricingErr
			}
			discounts, discountErr := planDiscounts(ctx, q, desired.Discounts, destination.providers)
			if discountErr != nil {
				return nil, discountErr
			}
			cards, cardErr := planCards(ctx, q, desired.RateCards)
			if cardErr != nil {
				return nil, cardErr
			}
			return slices.Concat(pricing, discounts, cards), nil
		},
	}
}

func Applier(desired Desired, normalizer pricebook.Normalizer, directory promotion.Directory) promotion.Applier {
	return func(ctx context.Context, tx pgx.Tx, principal authz.Principal) (release.Changes, error) {
		destination, err := readDestination(ctx, tx, directory)
		if err != nil {
			return release.Changes{}, err
		}
		changed, err := applyPricing(ctx, tx, principal, desired.Pricing, destination.providers, normalizer)
		if err != nil {
			return release.Changes{}, err
		}
		if err := applyDiscounts(ctx, tx, principal, desired.Discounts, destination.providers, normalizer); err != nil {
			return release.Changes{}, err
		}
		return release.Changes{Snapshot: changed}, applyCards(ctx, tx, principal, desired.RateCards, destination, normalizer)
	}
}

func parsePricing(value nullable.Nullable[contract.ConfigurationPricingEntry]) (*Pricing, error) {
	entry, ok := promotion.Present(value)
	if !ok {
		return nil, nil
	}
	if len(entry.Prices) > maxPrices {
		return nil, problem.Invalid("pricing.prices", "Declare at most "+strconv.Itoa(maxPrices)+" prices.")
	}
	prices, err := promotion.TryMap(entry.Prices, parsePrice)
	if err != nil {
		return nil, err
	}
	return &Pricing{EffectiveAt: entry.EffectiveAt, Prices: prices}, nil
}

func readPricing(ctx context.Context, q database.Queryer, providers promotion.Directory) (*Pricing, error) {
	revisions, _, err := pricebook.ListRevisions(ctx, q, nil, 1)
	if err != nil || len(revisions) == 0 {
		return nil, err
	}
	return &Pricing{
		EffectiveAt: revisions[0].EffectiveAt,
		Prices: promotion.Map(revisions[0].Prices, func(price rates.Price) Price {
			return Price{Provider: nameOf(providers, price.ProviderID), Rate: scoped(price, nil)}
		}),
	}, nil
}

func renderPricing(pricing *Pricing) (*contract.ConfigurationPricingEntry, error) {
	if pricing == nil {
		return nil, nil
	}
	prices, err := renderPrices(pricing.Prices)
	if err != nil {
		return nil, err
	}
	return &contract.ConfigurationPricingEntry{
		EffectiveAt: pricing.EffectiveAt.UTC().Truncate(time.Second),
		Prices:      prices,
	}, nil
}

func pricingChanged(desired, current *Pricing) bool {
	return current == nil || len(desired.Prices) != len(current.Prices) || !samePrices(desired.Prices, current.Prices, "")
}

func planPricing(ctx context.Context, q database.Queryer, desired *Pricing, providers promotion.Directory, now time.Time) ([]promotion.Item, error) {
	if desired == nil {
		return nil, nil
	}
	current, err := readPricing(ctx, q, providers)
	if err != nil {
		return nil, err
	}
	switch {
	case !pricingChanged(desired, current):
		return []promotion.Item{{Kind: contract.ConfigurationPlanItemKindPricing, Key: "pricing", Action: contract.ConfigurationPlanItemActionNoop}}, nil
	case desired.EffectiveAt.After(now):
		return []promotion.Item{{Kind: contract.ConfigurationPlanItemKindPricing, Key: "pricing", Action: contract.ConfigurationPlanItemActionCreate, Detail: "revision"}}, nil
	default:
		return []promotion.Item{{Kind: contract.ConfigurationPlanItemKindPricing, Key: "pricing", Action: contract.ConfigurationPlanItemActionCreate, Detail: "effective_at_rebased"}}, nil
	}
}

func applyPricing(ctx context.Context, tx pgx.Tx, principal authz.Principal, desired *Pricing, providers promotion.Directory, normalizer pricebook.Normalizer) (bool, error) {
	if desired == nil {
		return false, nil
	}
	current, err := readPricing(ctx, tx, providers)
	if err != nil || !pricingChanged(desired, current) {
		return false, err
	}
	if err := principal.Authorize(authz.Settings); err != nil {
		return false, err
	}
	prices, resolveErr := resolvePrices(desired.Prices, providers)
	if resolveErr != nil {
		return false, resolveErr
	}
	if _, err := pricebook.CreateRevision(ctx, tx, principal.UserID(), rebased(desired.EffectiveAt, time.Now()), prices, normalizer); err != nil {
		return false, err
	}
	return true, nil
}

func resolvePrices(prices []Price, providers promotion.Directory) ([]rates.Price, error) {
	if i := slices.IndexFunc(prices, func(price Price) bool { return !resolves(providers, price.Provider) }); i >= 0 {
		return nil, undeclaredPrice(i)
	}
	return promotion.Map(prices, func(price Price) rates.Price {
		return scoped(price.Rate, idOf(providers, price.Provider))
	}), nil
}

func rebased(effectiveAt, now time.Time) time.Time {
	if effectiveAt.After(now) {
		return effectiveAt
	}
	return now.UTC()
}

func undeclaredPrice(i int) error {
	return undeclaredProvider("pricing.prices."+strconv.Itoa(i)+".provider", "Price "+strconv.Itoa(i))
}

func undeclaredProvider(field, subject string) error {
	return problem.Invalid(field, subject+" names a provider neither the document nor this installation declares.")
}
