package pricebook

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

// RateCardOwner identifies who a card charges: the installation, one
// organization, or one project.
type RateCardOwner struct {
	Kind           string  `json:"kind"`
	OrganizationID *string `json:"organization_id,omitempty"`
	Organization   *string `json:"organization,omitempty"`
	ProjectID      *string `json:"project_id,omitempty"`
	Project        *string `json:"project,omitempty"`
}

// RateCard is one owner's charge terms: a card accumulates immutable
// revisions over time, the newest in force when an attempt is observed.
type RateCard struct {
	ID        string                `json:"id"`
	Owner     RateCardOwner         `json:"owner"`
	Revisions []CardRevisionSummary `json:"revisions,omitempty"`
	CreatedAt time.Time             `json:"created_at"`
}

// CardRevisionSummary is the lightweight metadata representation of a rate card
// revision returned by list endpoints when full explicit prices are omitted.
type CardRevisionSummary struct {
	ID          string    `json:"id"`
	RateCardID  string    `json:"rate_card_id"`
	Revision    int       `json:"revision"`
	Markup      string    `json:"markup"`
	EffectiveAt time.Time `json:"effective_at"`
	PriceCount  int       `json:"price_count"`
	Currency    *string   `json:"currency"`
	CreatedAt   time.Time `json:"created_at"`
	CreatedBy   string    `json:"created_by"`
}

// CardRevision is one immutable revision: a required markup plus optional
// explicit rates in the price-entry shape.
type CardRevision struct {
	CardRevisionSummary
	Prices []rates.Price `json:"prices"`
}

func (r *CardRevision) setPrices(prices []rates.Price) {
	if prices == nil {
		prices = []rates.Price{}
	}
	r.Prices = prices
	r.PriceCount = len(prices)
	if len(prices) > 0 {
		c := prices[0].Currency
		r.Currency = &c
	} else {
		r.Currency = nil
	}
}

// cardPrice validates a card's explicit rates with the price-entry rules,
// refusing the connection scope a card cannot have.
func cardPrices(ctx context.Context, tx pgx.Tx, prices []rates.Price, currency string,
	normalizer Normalizer) ([]rates.Price, error) {
	if len(prices) == 0 {
		return nil, nil
	}
	for i := range prices {
		if prices[i].ProviderID != nil {
			return nil, problem.Invalid("prices", "Rate card prices cannot scope a provider.")
		}
		if declared := strings.TrimSpace(prices[i].Currency); declared != "" &&
			!strings.EqualFold(declared, currency) {
			return nil, problem.Invalid("prices",
				"Rate card prices keep the installation currency.")
		}
		prices[i].Currency = currency
	}
	normalized, _, err := ValidatePrices(prices, normalizer)
	if err != nil {
		return nil, err
	}
	for _, price := range normalized {
		if price.Windows != nil {
			var local time.Time
			if err := tx.QueryRow(ctx, "SELECT now() AT TIME ZONE $1", price.Windows.TimeZone).Scan(&local); err != nil {
				return nil, problem.Invalid("prices", "The pricing window time zone is unknown.")
			}
		}
	}
	return normalized, nil
}

// insertCardPrice stores one explicit card rate; currency is the
// installation's.
func insertCardPrice(ctx context.Context, tx pgx.Tx, revisionID string, price rates.Price) error {
	toolCalls, tiers, windows, err := marshalPriceComponents(price)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO olp.rate_card_prices
            (rate_card_revision_id, provider_kind, vendor_id, model, operation,
             input_per_million, cached_input_per_million, cache_write_input_per_million,
             cache_write_5m_input_per_million, cache_write_1h_input_per_million,
             output_per_million, audio_input_per_million, cached_audio_input_per_million,
             audio_output_per_million, image_input_per_million, cached_image_input_per_million,
             image_output_per_million, unit_price, per_request, batch_multiplier,
             tool_calls, tiers, windows, currency, training_per_million, storage_per_gib_day, cache_storage_per_million_token_hour, container_per_session)
        VALUES ($1::uuid, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric, $8::text::numeric,
                $9::text::numeric, $10::text::numeric, $11::text::numeric, $12::text::numeric,
                $13::text::numeric, $14::text::numeric, $15::text::numeric, $16::text::numeric,
                $17::text::numeric, $18::text::numeric, $19::text::numeric, $20::text::numeric,
                $21::jsonb, $22::jsonb, $23::jsonb, $24, $25::text::numeric, $26::text::numeric, $27::text::numeric, $28::jsonb)`,
		revisionID, price.ProviderKind, price.VendorID, price.Model, price.Operation,
		price.InputPerMillion, price.CachedInputPerMillion, price.CacheWriteInputPerMillion,
		price.CacheWrite5MInputPerMillion, price.CacheWrite1HInputPerMillion,
		price.OutputPerMillion, price.AudioInputPerMillion, price.CachedAudioInputPerMillion,
		price.AudioOutputPerMillion, price.ImageInputPerMillion, price.CachedImageInputPerMillion,
		price.ImageOutputPerMillion, price.UnitPrice, price.PerRequest, price.BatchMultiplier,
		toolCalls, tiers, windows, price.Currency, price.TrainingPerMillion, price.StoragePerGiBDay, price.CacheStoragePerMillionTokenHour, OptionalJSON(price.ContainerPerSession))
	if err != nil {
		return fmt.Errorf("store rate card price: %w", err)
	}
	return nil
}

const CardRevisionSummaryColumns = `SELECT r.id::text, r.rate_card_id::text, r.revision, r.markup::text,
        r.effective_at,
        (SELECT COUNT(*) FROM olp.rate_card_prices p WHERE p.rate_card_revision_id = r.id)::int,
        (SELECT btrim(p.currency) FROM olp.rate_card_prices p WHERE p.rate_card_revision_id = r.id LIMIT 1),
        r.created_at, r.created_by::text
    FROM olp.rate_card_revisions r`

func ScanCardRevisionSummary(row interface{ Scan(...any) error }) (CardRevisionSummary, error) {
	var r CardRevisionSummary
	err := row.Scan(&r.ID, &r.RateCardID, &r.Revision, &r.Markup, &r.EffectiveAt,
		&r.PriceCount, &r.Currency, &r.CreatedAt, &r.CreatedBy)
	return r, err
}

const CardRevisionColumns = `SELECT r.id::text, r.rate_card_id::text, r.revision, r.markup::text,
        r.effective_at, r.created_at, r.created_by::text
    FROM olp.rate_card_revisions r`

func ScanCardRevision(row interface{ Scan(...any) error }) (CardRevision, error) {
	var r CardRevision
	err := row.Scan(&r.ID, &r.RateCardID, &r.Revision, &r.Markup, &r.EffectiveAt, &r.CreatedAt, &r.CreatedBy)
	return r, err
}

func queryCardRevisionPage[T any](
	ctx context.Context,
	q database.Queryer,
	columns string,
	cardID string,
	beforeRevision *int,
	limit int,
	scan func(interface{ Scan(...any) error }) (T, error),
	revision func(T) int,
) ([]T, *string, error) {
	limit = clampRevisionLimit(limit)
	rows, err := q.Query(ctx, columns+
		" WHERE r.rate_card_id=$1::uuid AND ($2::int IS NULL OR r.revision < $2) ORDER BY r.revision DESC LIMIT $3",
		cardID, beforeRevision, int64(limit)+1)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	items := []T{}
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, nil, err
		}
		items = append(items, item)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	items, next := truncateRevisionPage(items, limit, revision)
	return items, next, nil
}

// ListCardRevisionSummaries pages one rate card's revisions newest first
// without loading explicit prices.
func ListCardRevisionSummaries(ctx context.Context, q database.Queryer, cardID string, beforeRevision *int, limit int) ([]CardRevisionSummary, *string, error) {
	return queryCardRevisionPage(ctx, q, CardRevisionSummaryColumns, cardID, beforeRevision, limit,
		ScanCardRevisionSummary, func(r CardRevisionSummary) int { return r.Revision })
}

// ListCardRevisions pages one rate card's revisions newest first, each with
// its explicit prices populated.
func ListCardRevisions(ctx context.Context, q database.Queryer, cardID string, beforeRevision *int, limit int) ([]CardRevision, *string, error) {
	items, next, err := queryCardRevisionPage(ctx, q, CardRevisionColumns, cardID, beforeRevision, limit,
		ScanCardRevision, func(r CardRevision) int { return r.Revision })
	if err != nil {
		return nil, nil, err
	}
	revisionIDs := make([]string, len(items))
	for i := range items {
		revisionIDs[i] = items[i].ID
	}
	pricesByRevision, err := LoadCardPricesByRevisions(ctx, q, revisionIDs)
	if err != nil {
		return nil, nil, err
	}
	for i := range items {
		items[i].setPrices(pricesByRevision[items[i].ID])
	}
	return items, next, nil
}

// GetCardRevision loads one rate card revision with its explicit prices,
// returning pgx.ErrNoRows if no such revision belongs to the card.
func GetCardRevision(ctx context.Context, q database.Queryer, cardID, revisionID string) (CardRevision, error) {
	revision, err := ScanCardRevision(q.QueryRow(ctx,
		CardRevisionColumns+" WHERE r.rate_card_id=$1::uuid AND r.id=$2::uuid", cardID, revisionID))
	if err != nil {
		return CardRevision{}, err
	}
	prices, err := loadCardPrices(ctx, q, revision.ID)
	if err != nil {
		return CardRevision{}, err
	}
	revision.setPrices(prices)
	return revision, nil
}

func loadCardPrices(ctx context.Context, q database.Queryer, revisionID string) ([]rates.Price, error) {
	byRevision, err := LoadCardPricesByRevisions(ctx, q, []string{revisionID})
	if err != nil {
		return nil, err
	}
	prices := byRevision[revisionID]
	if prices == nil {
		return []rates.Price{}, nil
	}
	return prices, nil
}

// LoadCardPricesByRevisions reads the explicit rates of each named card
// revision; the configuration exporter and revision listings share it.
func LoadCardPricesByRevisions(ctx context.Context, q database.Queryer, revisionIDs []string) (map[string][]rates.Price, error) {
	if len(revisionIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `SELECT rate_card_revision_id::text, NULL::text, `+rates.PriceRowColumns+`
    FROM olp.rate_card_prices p
    WHERE rate_card_revision_id = ANY($1::uuid[])
    ORDER BY rate_card_revision_id, provider_kind, vendor_id, model, operation`, revisionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byRevision := make(map[string][]rates.Price, len(revisionIDs))
	for rows.Next() {
		var revisionID string
		p, err := rates.ScanPriceRow(rows, "rate card", &revisionID)
		if err != nil {
			return nil, err
		}
		byRevision[revisionID] = append(byRevision[revisionID], *p)
	}
	return byRevision, rows.Err()
}

// CreateCardRevision stores one validated revision inside the caller's
// transaction, normalizing the markup and prices as the API does. Prices
// carry the installation currency.
func CreateCardRevision(ctx context.Context, tx pgx.Tx, actor, cardID, markup string,
	effectiveAt time.Time, prices []rates.Price, currency string,
	normalizer Normalizer) (CardRevision, error) {
	normalizedMarkup, err := normalizePriceAmount(markup)
	if err != nil {
		return CardRevision{}, problem.Invalid("markup", "Use a non-negative decimal.")
	}
	normalized, err := cardPrices(ctx, tx, prices, currency, normalizer)
	if err != nil {
		return CardRevision{}, err
	}
	if len(normalized) > 0 {
		if err := reserveCurrency(ctx, tx, currency); err != nil {
			return CardRevision{}, err
		}
	}
	return createCardRevision(ctx, tx, actor, cardID, normalizedMarkup, effectiveAt, normalized)
}

// createCardRevision stores one revision inside the caller's transaction.
func createCardRevision(ctx context.Context, tx pgx.Tx, actor, cardID, markup string,
	effectiveAt time.Time, prices []rates.Price) (CardRevision, error) {
	var revision CardRevision
	// Serialize revision allocation on the parent, including its first revision.
	if err := tx.QueryRow(ctx, "SELECT id::text FROM olp.rate_cards WHERE id=$1::uuid FOR UPDATE", cardID).Scan(&cardID); err != nil {
		return revision, fmt.Errorf("lock rate card: %w", err)
	}
	err := tx.QueryRow(ctx, `INSERT INTO olp.rate_card_revisions
            (id, rate_card_id, revision, markup, effective_at, created_by)
        VALUES ($1::uuid, $2::uuid,
                (SELECT COALESCE(MAX(revision),0)+1 FROM olp.rate_card_revisions WHERE rate_card_id=$2::uuid),
                $3::text::numeric, $4, $5::uuid)
        RETURNING id::text, rate_card_id::text, revision`,
		ids.New(), cardID, markup, effectiveAt, actor).
		Scan(&revision.ID, &revision.RateCardID, &revision.Revision)
	if err != nil {
		return revision, fmt.Errorf("store rate card revision: %w", err)
	}
	for _, price := range prices {
		if err = insertCardPrice(ctx, tx, revision.ID, price); err != nil {
			return revision, err
		}
	}
	revision, err = ScanCardRevision(tx.QueryRow(ctx, CardRevisionColumns+" WHERE r.id=$1::uuid", revision.ID))
	if err != nil {
		return revision, fmt.Errorf("store rate card revision: %w", err)
	}
	prices, err = loadCardPrices(ctx, tx, revision.ID)
	if err != nil {
		return revision, fmt.Errorf("store rate card revision: %w", err)
	}
	revision.setPrices(prices)
	return revision, nil
}

func CreateRateCard(ctx context.Context, tx pgx.Tx, actor string, owner Owner) (string, error) {
	id := ids.New()
	organizationID, projectID := owner.columns()
	_, err := tx.Exec(ctx, `INSERT INTO olp.rate_cards
        (id, organization_id, project_id, created_by) VALUES ($1::uuid, $2::uuid, $3::uuid, $4::uuid)`,
		id, organizationID, projectID, actor)
	switch {
	case err == nil:
		return id, nil
	case database.IsUniqueViolation(err):
		return "", problem.Fail(http.StatusConflict, "rate_card_exists", "The owner already has a rate card.")
	default:
		return "", fmt.Errorf("store rate card: %w", err)
	}
}

func InstallationCurrency(ctx context.Context, q database.Queryer) (string, error) {
	var currency string
	err := q.QueryRow(ctx,
		"SELECT COALESCE((SELECT btrim(currency) FROM olp.pricing_currency WHERE singleton), 'USD')").Scan(&currency)
	return currency, err
}

type CardInForce struct {
	ID           string
	Organization *string
	Project      *string
	RevisionID   *string
	Markup       *string
}

func ReadCardsInForce(ctx context.Context, q database.Queryer) ([]CardInForce, error) {
	rows, err := q.Query(ctx, `SELECT c.id::text,
 (SELECT name FROM olp.organizations WHERE id=c.organization_id),
 (SELECT name FROM olp.projects WHERE id=c.project_id),
 rev.id::text, rev.markup::text
 FROM olp.rate_cards c
 LEFT JOIN LATERAL (
  SELECT r.id, r.markup FROM olp.rate_card_revisions r
  WHERE r.rate_card_id=c.id AND r.effective_at<=now()
  ORDER BY r.effective_at DESC,r.revision DESC LIMIT 1
 ) rev ON true
 ORDER BY c.id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[CardInForce])
}
