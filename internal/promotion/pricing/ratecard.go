package pricing

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type Owner interface{ owner() }

type Installation struct{}

type Organization struct{ Name string }

type Project struct{ Name string }

func (Installation) owner() {}
func (Organization) owner() {}
func (Project) owner()      {}

type RateCard struct {
	Owner  Owner
	Markup string
	Prices []rates.Price
}

type storedCard struct {
	id   string
	live bool
	card RateCard
}

func foldedOwner(owner Owner) Owner {
	switch owner := owner.(type) {
	case Organization:
		return Organization{Name: strings.ToLower(owner.Name)}
	case Project:
		return Project{Name: strings.ToLower(owner.Name)}
	default:
		return Installation{}
	}
}

func ownerKey(owner Owner) string {
	switch owner := foldedOwner(owner).(type) {
	case Organization:
		return "organization\x00" + owner.Name
	case Project:
		return "project\x00" + owner.Name
	default:
		return "installation"
	}
}

func parseCards(entries []contract.ConfigurationRateCardEntry) ([]RateCard, error) {
	cards, err := promotion.TryMap(entries, parseCard)
	if err != nil {
		return nil, err
	}
	seen := make(map[Owner]struct{}, len(cards))
	for i, card := range cards {
		owner := foldedOwner(card.Owner)
		_, duplicate := seen[owner]
		seen[owner] = struct{}{}
		if err := validateCard(i, entries[i], card, duplicate); err != nil {
			return nil, err
		}
	}
	return cards, nil
}

func parseCard(entry contract.ConfigurationRateCardEntry) (RateCard, error) {
	prices, err := promotion.TryMap(ptr.Value(entry.Prices), parsePrice)
	if err != nil {
		return RateCard{}, err
	}
	return RateCard{
		Owner:  parseOwner(entry.Owner),
		Markup: strings.TrimSpace(entry.Markup),
		Prices: promotion.Map(prices, func(price Price) rates.Price { return price.Rate }),
	}, nil
}

func parseOwner(owner contract.ConfigurationRateCardOwner) Owner {
	switch owner.Kind {
	case contract.ConfigurationRateCardOwnerKindOrganization:
		return Organization{Name: strings.TrimSpace(ptr.Value(owner.Organization))}
	case contract.ConfigurationRateCardOwnerKindProject:
		return Project{Name: strings.TrimSpace(ptr.Value(owner.Project))}
	default:
		return Installation{}
	}
}

func validateCard(i int, entry contract.ConfigurationRateCardEntry, card RateCard, duplicate bool) error {
	field := "rate_cards." + strconv.Itoa(i)
	if card.Markup == "" || !nonNegative(card.Markup) {
		return problem.Invalid(field+".markup", "A rate card needs a markup.")
	}
	if err := validateOwner(field, entry.Owner, card.Owner); err != nil {
		return err
	}
	if duplicate {
		return problem.Invalid(field+".owner", "The document owns this card twice.")
	}
	if j := slices.IndexFunc(ptr.Value(entry.Prices), func(price contract.ConfigurationPriceEntry) bool { return httpkit.Pointer(price.Provider) != nil }); j >= 0 {
		return problem.Invalid(field+".prices."+strconv.Itoa(j)+".provider", "Rate card prices cannot scope a provider.")
	}
	return nil
}

func validateOwner(field string, entry contract.ConfigurationRateCardOwner, owner Owner) error {
	switch {
	case entry.Kind == contract.ConfigurationRateCardOwnerKindInstallation && (entry.Organization != nil || entry.Project != nil):
		return problem.Invalid(field+".owner", "The installation card takes no owner name.")
	case entry.Kind == contract.ConfigurationRateCardOwnerKindOrganization && owner == Organization{}:
		return problem.Invalid(field+".owner.organization", "Name the organization.")
	case entry.Kind == contract.ConfigurationRateCardOwnerKindProject && owner == Project{}:
		return problem.Invalid(field+".owner.project", "Name the project.")
	case !entry.Kind.Valid():
		return problem.Invalid("rate_cards.owner.kind", "Use installation, organization or project.")
	default:
		return nil
	}
}

func readCards(ctx context.Context, q database.Queryer) ([]storedCard, error) {
	cards, err := pricebook.ReadCardsInForce(ctx, q)
	if err != nil {
		return nil, err
	}
	live := promotion.Filter(cards, func(card pricebook.CardInForce) bool { return card.RevisionID != nil })
	prices, priceErr := pricebook.LoadCardPricesByRevisions(ctx, q, promotion.Map(live, func(card pricebook.CardInForce) string { return *card.RevisionID }))
	if priceErr != nil {
		return nil, priceErr
	}
	return promotion.Map(cards, func(card pricebook.CardInForce) storedCard {
		return storedCard{
			id:   card.ID,
			live: card.RevisionID != nil,
			card: RateCard{Owner: storedOwner(card.Organization, card.Project), Markup: ptr.Value(card.Markup), Prices: prices[ptr.Value(card.RevisionID)]},
		}
	}), nil
}

func storedOwner(organization, project *string) Owner {
	switch {
	case project != nil:
		return Project{Name: *project}
	case organization != nil:
		return Organization{Name: *organization}
	default:
		return Installation{}
	}
}

func liveCards(stored []storedCard) []RateCard {
	return promotion.Map(promotion.Filter(stored, func(card storedCard) bool { return card.live }), func(card storedCard) RateCard { return card.card })
}

func renderCards(cards []RateCard) ([]contract.ConfigurationRateCardEntry, error) {
	sorted := slices.SortedFunc(slices.Values(cards), func(a, b RateCard) int { return strings.Compare(ownerKey(a.Owner), ownerKey(b.Owner)) })
	return promotion.TryMap(sorted, func(card RateCard) (contract.ConfigurationRateCardEntry, error) {
		prices, err := renderPrices(unscoped(card.Prices))
		if err != nil {
			return contract.ConfigurationRateCardEntry{}, err
		}
		return contract.ConfigurationRateCardEntry{Owner: renderOwner(card.Owner), Markup: card.Markup, Prices: promotion.Optional(prices)}, nil
	})
}

func renderOwner(owner Owner) contract.ConfigurationRateCardOwner {
	switch owner := owner.(type) {
	case Organization:
		return contract.ConfigurationRateCardOwner{Kind: contract.ConfigurationRateCardOwnerKindOrganization, Organization: &owner.Name}
	case Project:
		return contract.ConfigurationRateCardOwner{Kind: contract.ConfigurationRateCardOwnerKindProject, Project: &owner.Name}
	default:
		return contract.ConfigurationRateCardOwner{Kind: contract.ConfigurationRateCardOwnerKindInstallation}
	}
}

func unscoped(prices []rates.Price) []Price {
	return promotion.Map(prices, func(rate rates.Price) Price { return Price{Rate: rate} })
}

func indexCards(stored []storedCard) map[Owner]storedCard {
	return promotion.Index(stored, func(card storedCard) Owner { return foldedOwner(card.card.Owner) })
}

func cardAction(card RateCard, existing map[Owner]storedCard, currency string) contract.ConfigurationPlanItemAction {
	current, exists := existing[foldedOwner(card.Owner)]
	switch {
	case !exists:
		return contract.ConfigurationPlanItemActionCreate
	case current.live && decimalEqual(card.Markup, current.card.Markup) && len(card.Prices) == len(current.card.Prices) &&
		samePrices(unscoped(card.Prices), unscoped(current.card.Prices), currency):
		return contract.ConfigurationPlanItemActionNoop
	default:
		return contract.ConfigurationPlanItemActionRevision
	}
}

func readCardState(ctx context.Context, q database.Queryer) (map[Owner]storedCard, string, error) {
	stored, err := readCards(ctx, q)
	if err != nil {
		return nil, "", err
	}
	currency, currencyErr := pricebook.InstallationCurrency(ctx, q)
	return indexCards(stored), currency, currencyErr
}

func planCards(ctx context.Context, q database.Queryer, desired []RateCard) ([]promotion.Item, error) {
	existing, currency, err := readCardState(ctx, q)
	if err != nil {
		return nil, err
	}
	return promotion.Map(desired, func(card RateCard) promotion.Item {
		return promotion.Item{Kind: contract.ConfigurationPlanItemKindRateCard, Key: ownerKey(card.Owner), Action: cardAction(card, existing, currency)}
	}), nil
}

func applyCards(ctx context.Context, tx pgx.Tx, principal authz.Principal, desired []RateCard, at destination, normalizer pricebook.Normalizer) error {
	existing, currency, err := readCardState(ctx, tx)
	if err != nil {
		return err
	}
	for _, card := range desired {
		if cardAction(card, existing, currency) == contract.ConfigurationPlanItemActionNoop {
			continue
		}
		if err := principal.Authorize(authz.Settings); err != nil {
			return err
		}
		cardID, idErr := cardIDFor(ctx, tx, principal, card.Owner, existing[foldedOwner(card.Owner)].id, at)
		if idErr != nil {
			return idErr
		}
		if _, err := pricebook.CreateCardRevision(ctx, tx, principal.UserID(), cardID, card.Markup, time.Now().UTC(), card.Prices, currency, normalizer); err != nil {
			return err
		}
	}
	return nil
}

func cardIDFor(ctx context.Context, tx pgx.Tx, principal authz.Principal, owner Owner, existing string, at destination) (string, error) {
	if existing != "" {
		return existing, nil
	}
	switch owner := owner.(type) {
	case Organization:
		id, ok := at.organizations.ID(owner.Name)
		if !ok {
			return "", undeclaredOrganization()
		}
		return storeCard(ctx, tx, principal, pricebook.OrganizationOwner(id))
	case Project:
		id, ok := at.projects.ID(owner.Name)
		if !ok {
			return "", undeclaredProject()
		}
		return storeCard(ctx, tx, principal, pricebook.ProjectOwner(id))
	default:
		return storeCard(ctx, tx, principal, pricebook.InstallationOwner())
	}
}

func storeCard(ctx context.Context, tx pgx.Tx, principal authz.Principal, owner pricebook.Owner) (string, error) {
	return pricebook.CreateRateCard(ctx, tx, principal.UserID(), owner)
}
