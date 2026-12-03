package routinginputs

import (
	"context"
	"errors"
	"time"

	"github.com/tyk-swe/olp/internal/usage/rates"
)

const staticRefreshCeiling = 15 * time.Minute

type staticWatermark struct {
	pricing   string
	discounts string
	rateCards string
	projects  string
}

const staticWatermarkSQL = `SELECT
 COALESCE((SELECT count(*)::text||':'||COALESCE(max(revision)::text,'')||':'||COALESCE(bit_xor(hashtext(id::text||':'||effective_at::text))::text,'') FROM olp.pricing_revisions),'')||'|'||COALESCE((SELECT count(*)::text FROM olp.prices),''),
 COALESCE((SELECT count(*)::text||':'||COALESCE(bit_xor(hashtext(id::text||':'||multiplier::text||':'||effective_at::text))::text,'') FROM olp.pricing_discounts),''),
 COALESCE((SELECT count(*)::text||':'||COALESCE(bit_xor(hashtext(r.id::text||':'||r.effective_at::text||':'||COALESCE(r.markup::text,'')))::text,'') FROM olp.rate_card_revisions r),'')||'|'||COALESCE((SELECT count(*)::text FROM olp.rate_cards),'')||'|'||COALESCE((SELECT count(*)::text FROM olp.rate_card_prices),''),
 COALESCE((SELECT count(*)::text||':'||COALESCE(bit_xor(hashtext(id::text||':'||organization_id::text))::text,'') FROM olp.projects WHERE organization_id IS NOT NULL),'')`

func readStaticWatermark(ctx context.Context, q Querier) (staticWatermark, error) {
	rows, err := q.Query(ctx, staticWatermarkSQL)
	if err != nil {
		return staticWatermark{}, err
	}
	defer rows.Close()
	var mark staticWatermark
	if rows.Next() {
		if err = rows.Scan(&mark.pricing, &mark.discounts, &mark.rateCards, &mark.projects); err != nil {
			return staticWatermark{}, err
		}
	}
	return mark, rows.Err()
}

func Load(ctx context.Context, q Querier, now time.Time) (*Inputs, error) {
	return LoadIncremental(ctx, q, now, nil)
}

func LoadIncremental(ctx context.Context, q Querier, now time.Time, previous *Inputs) (*Inputs, error) {
	in := &Inputs{RefreshedAt: now, Performance: map[string]Performance{}}
	if err := loadPerformance(ctx, q, now, in); err != nil {
		return nil, err
	}
	if previous != nil && !previous.staticAt.IsZero() && now.Sub(previous.staticAt) < staticRefreshCeiling {
		mark, err := readStaticWatermark(ctx, q)
		if err == nil && mark == previous.watermark {
			in.watermark = previous.watermark
			in.staticAt = previous.staticAt
			in.Prices = previous.Prices
			in.priceIndex = previous.priceIndex
			in.Discounts = previous.Discounts
			in.discountIndex = previous.discountIndex
			in.RateCards = previous.RateCards
			in.cardIndex = previous.cardIndex
			in.ProjectOrganizations = previous.ProjectOrganizations
			return in, nil
		}
	}
	mark, err := readStaticWatermark(ctx, q)
	if err == nil {
		in.watermark = mark
	}
	if err := loadRoutingPrices(ctx, q, now, in); err != nil {
		return nil, err
	}
	if err := loadRoutingDiscounts(ctx, q, now, in); err != nil {
		return nil, err
	}
	if err := loadRoutingRateCards(ctx, q, now, in); err != nil {
		return nil, err
	}
	in.priceIndex = indexRoutingPrices(in.Prices)
	in.discountIndex = indexRoutingDiscounts(in.Discounts)
	in.cardIndex = indexRoutingRateCards(in.RateCards)
	in.staticAt = now
	return in, nil
}

func loadRoutingPrices(ctx context.Context, q Querier, now time.Time, in *Inputs) error {
	rows, err := q.Query(ctx, `WITH ranked AS (
 SELECT p.*,r.id AS rid,r.revision,r.effective_at,row_number() OVER
 (PARTITION BY p.provider_kind,p.provider_id,p.vendor_id,p.model,p.operation,(r.effective_at>$1)
 ORDER BY r.effective_at DESC,r.revision DESC) AS rank
 FROM olp.prices p JOIN olp.pricing_revisions r ON r.id=p.pricing_revision_id)
 SELECT rid::text,revision,effective_at,provider_kind,provider_id::text,vendor_id,model,operation,
 input_per_million::text,output_per_million::text,cached_input_per_million::text,
 cache_write_input_per_million::text,cache_write_5m_input_per_million::text,cache_write_1h_input_per_million::text,
 audio_input_per_million::text,cached_audio_input_per_million::text,audio_output_per_million::text,
 image_input_per_million::text,cached_image_input_per_million::text,image_output_per_million::text,
 per_request::text,batch_multiplier::text,tool_calls::text,tiers::text,windows::text,
 unit_price::text,btrim(currency), training_per_million::text, storage_per_gib_day::text, cache_storage_per_million_token_hour::text, container_per_session::text
 FROM ranked WHERE rank=1 OR effective_at>$1 LIMIT 100001`, now)
	if err != nil {
		return err
	}
	for rows.Next() {
		var p rates.RoutingPrice
		var toolCalls, tiers, windows, containerSessions *string
		if err = rows.Scan(&p.RevisionID, &p.Revision, &p.EffectiveAt, &p.ProviderKind, &p.ProviderID, &p.VendorID, &p.Model, &p.Operation, &p.InputPerMillion, &p.OutputPerMillion, &p.CachedInputPerMillion, &p.CacheWriteInputPerMillion, &p.CacheWrite5MInputPerMillion, &p.CacheWrite1HInputPerMillion, &p.AudioInputPerMillion, &p.CachedAudioInputPerMillion, &p.AudioOutputPerMillion, &p.ImageInputPerMillion, &p.CachedImageInputPerMillion, &p.ImageOutputPerMillion, &p.PerRequest, &p.BatchMultiplier, &toolCalls, &tiers, &windows, &p.UnitPrice, &p.Currency, &p.TrainingPerMillion, &p.StoragePerGiBDay, &p.CacheStoragePerMillionTokenHour, &containerSessions); err != nil {
			rows.Close()
			return err
		}
		if err = rates.DecodeContainerRates(&p.Price, containerSessions); err != nil {
			rows.Close()
			return err
		}
		if err = rates.UnmarshalPriceComponents(&p.Price, toolCalls, tiers, windows, "routing"); err != nil {
			rows.Close()
			return err
		}
		in.Prices = append(in.Prices, *rates.NewRoutingPrice(p))
	}
	rows.Close()
	if rows.Err() != nil {
		return rows.Err()
	}
	if len(in.Prices) > 100000 {
		return errors.New("routing price catalogue exceeds bounded capacity")
	}
	return nil
}

func loadPerformance(ctx context.Context, q Querier, now time.Time, in *Inputs) error {
	rows, err := q.Query(ctx, `SELECT a.provider_id::text,a.upstream_model,r.operation,a.routing->>'mode',count(*),
 avg(CASE WHEN a.routing->>'mode'='streaming' THEN (a.routing->>'first_output_ms')::double precision ELSE a.latency_ms END),
 CASE WHEN count(*) FILTER(WHERE a.routing->>'mode'='streaming' AND a.routing->>'streamed_output_tokens' IS NOT NULL AND a.latency_ms>(a.routing->>'first_output_ms')::double precision)>=20 THEN
 avg(CASE WHEN a.routing->>'mode'='streaming' AND a.latency_ms>(a.routing->>'first_output_ms')::double precision
 THEN (a.routing->>'streamed_output_tokens')::double precision*1000/(a.latency_ms-(a.routing->>'first_output_ms')::double precision) END) END,max(a.completed_at)
 FROM olp.attempts a JOIN olp.requests r ON r.id=a.request_id AND r.started_at=a.request_started_at
 WHERE a.completed_at>=$1::timestamptz-interval '5 minutes' AND a.completed_at<=$1 AND a.error_class IS NULL
 AND a.routing->'cache' IS NULL AND a.status_code BETWEEN 200 AND 299 AND a.latency_ms IS NOT NULL AND a.routing->>'mode' IN ('unary','streaming')
 AND (a.routing->>'mode'<>'streaming' OR a.routing->>'first_output_ms' IS NOT NULL)
 GROUP BY a.provider_id,a.upstream_model,r.operation,a.routing->>'mode' HAVING count(*)>=20 LIMIT 100001`, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var provider, model, op, mode string
		var p Performance
		if err = rows.Scan(&provider, &model, &op, &mode, &p.SampleCount, &p.LatencyMS, &p.Throughput, &p.ObservedAt); err != nil {
			return err
		}
		in.Performance[PerformanceKey(provider, model, op, mode)] = p
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(in.Performance) > 100000 {
		return errors.New("routing performance catalogue exceeds bounded capacity")
	}
	return nil
}

func loadRoutingDiscounts(ctx context.Context, q Querier, now time.Time, in *Inputs) error {
	rows, err := q.Query(ctx, `SELECT id::text,provider_kind,vendor_id,provider_id::text,
 multiplier::text,effective_at,created_at
 FROM (
  (SELECT DISTINCT ON (provider_kind,vendor_id,provider_id) *
   FROM olp.pricing_discounts WHERE effective_at<=$1
   ORDER BY provider_kind,vendor_id,provider_id,effective_at DESC,created_at DESC,id DESC)
  UNION ALL
  (SELECT * FROM olp.pricing_discounts
   WHERE effective_at>$1 AND effective_at<=$1::timestamptz+interval '90 days')
 ) discounts ORDER BY id LIMIT 100001`, now)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var d rates.RoutingDiscount
		if err = rows.Scan(&d.ID, &d.ProviderKind, &d.VendorID, &d.ProviderID,
			&d.Multiplier, &d.EffectiveAt, &d.CreatedAt); err != nil {
			return err
		}
		parsed, err := rates.NewRoutingDiscount(d)
		if err != nil {
			return err
		}
		in.Discounts = append(in.Discounts, *parsed)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(in.Discounts) > 100000 {
		return errors.New("routing discount catalogue exceeds bounded capacity")
	}
	return nil
}

func loadRoutingRateCards(ctx context.Context, q Querier, now time.Time, in *Inputs) error {
	in.ProjectOrganizations = map[string]string{}
	rows, err := q.Query(ctx, `SELECT id::text,organization_id::text FROM olp.projects
 WHERE organization_id IS NOT NULL`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var project, organization string
		if err = rows.Scan(&project, &organization); err != nil {
			rows.Close()
			return err
		}
		in.ProjectOrganizations[project] = organization
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}

	cards := map[string]*RoutingRateCard{}
	order := []string{}
	rows, err = q.Query(ctx, `SELECT id::text,organization_id::text,project_id::text FROM olp.rate_cards`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var card RoutingRateCard
		if err = rows.Scan(&card.ID, &card.OrganizationID, &card.ProjectID); err != nil {
			rows.Close()
			return err
		}
		cards[card.ID] = &card
		order = append(order, card.ID)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(cards) == 0 {
		return nil
	}
	revisions := map[string]*rates.RoutingCardRevision{}
	cardRevisions := map[string][]*rates.RoutingCardRevision{}
	revisionIDs := []string{}
	rows, err = q.Query(ctx, `SELECT id::text,rate_card_id::text,revision,markup::text,effective_at
 FROM (
  (SELECT DISTINCT ON (rate_card_id) *
   FROM olp.rate_card_revisions WHERE effective_at<=$1
   ORDER BY rate_card_id,effective_at DESC,revision DESC)
  UNION ALL
  (SELECT * FROM olp.rate_card_revisions WHERE effective_at>$1)
 ) active ORDER BY rate_card_id,revision DESC LIMIT 100001`, now)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cardID string
		var loaded rates.RoutingCardRevision
		if err = rows.Scan(&loaded.ID, &cardID, &loaded.Revision, &loaded.Markup, &loaded.EffectiveAt); err != nil {
			rows.Close()
			return err
		}
		revision, err := rates.NewRoutingCardRevision(loaded)
		if err != nil {
			rows.Close()
			return err
		}
		revisions[revision.ID] = revision
		revisionIDs = append(revisionIDs, revision.ID)
		if _, ok := cards[cardID]; ok {
			cardRevisions[cardID] = append(cardRevisions[cardID], revision)
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(revisionIDs) > 100000 {
		return errors.New("routing rate card revision catalogue exceeds bounded capacity")
	}
	if len(revisions) == 0 {
		for _, id := range order {
			in.RateCards = append(in.RateCards, *cards[id])
		}
		return nil
	}
	if err := loadCardPrices(ctx, q, revisionIDs, revisions); err != nil {
		return err
	}
	for _, id := range order {
		for _, revision := range cardRevisions[id] {
			cards[id].Revisions = append(cards[id].Revisions, *revision)
		}
		in.RateCards = append(in.RateCards, *cards[id])
	}
	return nil
}

func loadCardPrices(ctx context.Context, q Querier, revisionIDs []string, revisions map[string]*rates.RoutingCardRevision) error {
	rows, err := q.Query(ctx, `SELECT rate_card_revision_id::text,provider_kind,vendor_id,model,operation,
 input_per_million::text,cached_input_per_million::text,cache_write_input_per_million::text,
 cache_write_5m_input_per_million::text,cache_write_1h_input_per_million::text,
 output_per_million::text,audio_input_per_million::text,cached_audio_input_per_million::text,
 audio_output_per_million::text,image_input_per_million::text,cached_image_input_per_million::text,
 image_output_per_million::text,unit_price::text,per_request::text,batch_multiplier::text,
 tool_calls::text,tiers::text,windows::text,btrim(currency), training_per_million::text, storage_per_gib_day::text, cache_storage_per_million_token_hour::text, container_per_session::text
 FROM olp.rate_card_prices WHERE rate_card_revision_id=ANY($1::uuid[]) LIMIT 100001`, revisionIDs)
	if err != nil {
		return err
	}
	priceCount := 0
	for rows.Next() {
		priceCount++
		var revisionID string
		var p rates.RoutingPrice
		var toolCalls, tiers, windows, containerSessions *string
		if err = rows.Scan(&revisionID, &p.ProviderKind, &p.VendorID, &p.Model, &p.Operation,
			&p.InputPerMillion, &p.CachedInputPerMillion, &p.CacheWriteInputPerMillion,
			&p.CacheWrite5MInputPerMillion, &p.CacheWrite1HInputPerMillion,
			&p.OutputPerMillion, &p.AudioInputPerMillion, &p.CachedAudioInputPerMillion,
			&p.AudioOutputPerMillion, &p.ImageInputPerMillion, &p.CachedImageInputPerMillion,
			&p.ImageOutputPerMillion, &p.UnitPrice, &p.PerRequest, &p.BatchMultiplier,
			&toolCalls, &tiers, &windows, &p.Currency, &p.TrainingPerMillion, &p.StoragePerGiBDay, &p.CacheStoragePerMillionTokenHour, &containerSessions); err != nil {
			rows.Close()
			return err
		}
		if err = rates.DecodeContainerRates(&p.Price, containerSessions); err != nil {
			rows.Close()
			return err
		}
		if err = rates.UnmarshalPriceComponents(&p.Price, toolCalls, tiers, windows, "routing rate card"); err != nil {
			rows.Close()
			return err
		}
		if revision, ok := revisions[revisionID]; ok {
			revision.Prices = append(revision.Prices, *rates.NewRoutingPrice(p))
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if priceCount > 100000 {
		return errors.New("routing rate card price catalogue exceeds bounded capacity")
	}
	return nil
}
