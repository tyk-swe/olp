package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/pricebook"
)

// Single-attempt events write their counted markers directly; multi-attempt
// events write false and recompute once every fact of the request is in place.
const insertFactSQL = `INSERT INTO olp.attempt_usage_facts
        (attempt_id, event_id, request_id, request_started_at, attempt_ordinal,
         api_key_id, budget_group_id, provider_id, route_slug, upstream_model, operation, surface,
         observed_at, charge_status, usage_observed, usage_complete, input_tokens,
         output_tokens, cached_input_tokens, cache_write_input_tokens,
         cache_write_5m_input_tokens, cache_write_1h_input_tokens,
         media_units, estimated_cost, unpriced,
         pricing_revision_id, currency, request_counted, provider_request_counted,
         model_request_counted, target_request_counted, request_unpriced_counted,
         provider_unpriced_counted, model_unpriced_counted, target_unpriced_counted,
         request_incomplete_counted, provider_incomplete_counted,
         model_incomplete_counted, target_incomplete_counted, attribution,
         estimated_input_tokens, estimate_provenance, model_family, selector, baseline_cost, end_user_digest, budget_exempt,
         audio_input_tokens, cached_audio_input_tokens, audio_output_tokens,
         image_input_tokens, cached_image_input_tokens, image_output_tokens,
         tool_calls, batch, pricing_components,
         commitment_weight, commitment_amount, commitment_period,
         discount_id, charge, rate_card_revision_id,
         list_cost, contracted_cost, caller_credential, cost_lines, charge_lines,
         commitment_schedule_id, commitment_bucket, training_tokens, storage_byte_seconds, cache_token_seconds,
         container_sessions, invocation_count, agent_principal_id, delegation_pair_digest, member_principal_id,
         unpriced_cause, response_cache, cache_avoided_cost, cache_budget_cost, cache_budget_charge)
    VALUES (@attempt_id::uuid, @event_id::uuid, @request_id::uuid, @request_started_at, @attempt_ordinal,
            NULLIF(@api_key_id, '')::uuid, @budget_group_id::uuid, @provider_id::uuid, @route_slug,
            @upstream_model, @operation, @surface, @observed_at, @charge_status, @usage_observed, @usage_complete,
            @input_tokens, @output_tokens, @cached_input_tokens, @cache_write_input_tokens,
            @cache_write_5m_input_tokens, @cache_write_1h_input_tokens,
            @media_units::numeric, @estimated_cost::numeric, @unpriced, @pricing_revision_id::uuid, @currency,
            @counted, @counted, @counted, @counted,
            @unpriced_counted, @unpriced_counted, @unpriced_counted, @unpriced_counted,
            @incomplete_counted, @incomplete_counted, @incomplete_counted, @incomplete_counted, @attribution::jsonb,
            @estimated_input_tokens, @estimate_provenance, @model_family, @selector, @baseline_cost::numeric,
            @end_user_digest, @budget_exempt,
            @audio_input_tokens, @cached_audio_input_tokens, @audio_output_tokens,
            @image_input_tokens, @cached_image_input_tokens, @image_output_tokens,
            @tool_calls::jsonb, @batch, @pricing_components::text[],
            @commitment_weight::numeric, @commitment_amount::numeric, @commitment_period,
            @discount_id::uuid, @charge::numeric, @rate_card_revision_id::uuid,
            @list_cost::numeric, @contracted_cost::numeric, @caller_credential, @cost_lines::jsonb, @charge_lines::jsonb,
            @commitment_schedule_id::uuid, @commitment_bucket::timestamptz, @training_tokens,
            @storage_byte_seconds::text::numeric, @cache_token_seconds::text::numeric,
            @container_sessions::jsonb, @invocation_count, NULLIF(@agent_principal_id, '')::uuid,
            NULLIF(@delegation_pair_digest, ''), NULLIF(@member_principal_id, '')::uuid, NULLIF(@unpriced_cause, ''),
            @response_cache, @cache_avoided_cost::numeric, @cache_budget_cost::numeric, @cache_budget_charge::numeric)
    ON CONFLICT (request_id, attempt_ordinal) DO NOTHING`

// factTotalsSQL sums exactly the facts this event inserted. The receipt
// admission guarantees no other event's facts share this event identifier, and
// numeric keeps the sum exact.
const factTotalsSQL = `SELECT count(*), COALESCE(sum(COALESCE(estimated_cost,0)+cache_budget_cost) FILTER (WHERE NOT budget_exempt), 0)::text,
        count(*) FILTER (WHERE NOT budget_exempt AND charge_status <> 'not_billable' AND unpriced),
        COALESCE(sum(COALESCE(charge,0)+cache_budget_charge) FILTER (WHERE NOT budget_exempt), 0)::text,
        count(*) FILTER (WHERE NOT budget_exempt AND charge_status <> 'not_billable' AND charge IS NULL)
    FROM olp.attempt_usage_facts WHERE event_id = $1::uuid AND ($2::uuid IS NULL OR attempt_id = $2::uuid)`

// insertFact classifies one attempt and records what it may be charged for. An
// attempt that never reached a provider is not billable and carries no price; an
// attempt whose evidence never arrived is billing uncertain, priced if it can
// be, and never counted as complete.
type attemptMarkers struct {
	counted           bool
	unpricedCounted   bool
	incompleteCounted bool
}

func singleAttemptMarkers(singleAttempt bool, status string, unpriced, usageComplete bool) attemptMarkers {
	if !singleAttempt {
		return attemptMarkers{}
	}
	billable := status != chargeNotBillable
	return attemptMarkers{
		counted:           true,
		unpricedCounted:   billable && unpriced,
		incompleteCounted: billable && !usageComplete,
	}
}

type preparedFact struct {
	args   pgx.NamedArgs
	charge factCharge
}

func prepareFact(ctx context.Context, tx pgx.Tx, ev *usage.Event, attempt usage.ValidatedAttempt, singleAttempt bool) (preparedFact, error) {
	u := attempt.Usage
	status := chargeNotBillable
	switch {
	case u.Evidence.Uncertain():
		status = chargeBillingUncertain
	case u.Evidence.Observed():
		status = chargeBillable
	}
	pricing := pricebook.AttemptPricing{Complete: true}
	if status != chargeNotBillable {
		var err error
		if pricing, err = pricebook.PriceAttempt(ctx, tx, ev, attempt); err != nil {
			return preparedFact{}, err
		}
	}
	usageComplete := status == chargeNotBillable || u.Evidence.Complete()
	cause := classifyUnpriced(status, u.Evidence, pricing)
	unpriced := cause != costKnown
	markers := singleAttemptMarkers(singleAttempt, status, unpriced, usageComplete)
	var selector, baselineCost *string
	if routing := attempt.Attempt.Routing; routing != nil {
		selector = routing.Selector
		if routing.Baseline != nil && pricing.EstimatedCost != nil {
			var err error
			if baselineCost, err = pricebook.PriceBaseline(ctx, tx, ev, attempt); err != nil {
				return preparedFact{}, err
			}
		}
	}
	toolCalls := any("{}")
	if len(u.ToolCalls) > 0 {
		data, err := json.Marshal(u.ToolCalls)
		if err != nil {
			return preparedFact{}, fmt.Errorf("persist attempt usage fact: %w", err)
		}
		toolCalls = string(data)
	}
	responseCache := false
	avoidedCost, cacheBudgetCost, cacheBudgetCharge := "0", "0", "0"
	if attempt.Attempt.Routing != nil && attempt.Attempt.Routing.Cache != nil {
		c := attempt.Attempt.Routing.Cache
		responseCache = true
		if c.AvoidedCost != "" {
			avoidedCost = c.AvoidedCost
		}
		if c.BudgetCost != "" {
			cacheBudgetCost = c.BudgetCost
		}
		if c.BudgetCharge != "" {
			cacheBudgetCharge = c.BudgetCharge
		}
	}
	budgetExempt := attempt.Attempt.Routing != nil && attempt.Attempt.Routing.BudgetExempt
	estimatedTokens, estimateProvenance := attempt.Attempt.InputEstimate.Columns()
	args := pgx.NamedArgs{
		"attempt_id":                  attempt.Attempt.ID,
		"event_id":                    ev.EventID,
		"request_id":                  ev.RequestID,
		"request_started_at":          ev.RequestStartedAt,
		"attempt_ordinal":             attempt.Ordinal,
		"api_key_id":                  ev.APIKeyID,
		"budget_group_id":             ev.BudgetGroupID,
		"provider_id":                 attempt.Attempt.ProviderID,
		"route_slug":                  ev.RouteSlug,
		"upstream_model":              attempt.Attempt.UpstreamModel,
		"operation":                   ev.Operation,
		"surface":                     ev.Surface,
		"observed_at":                 ev.ObservedAt,
		"charge_status":               status,
		"usage_observed":              u.Evidence.Observed(),
		"usage_complete":              usageComplete,
		"input_tokens":                u.InputTokens,
		"output_tokens":               u.OutputTokens,
		"cached_input_tokens":         u.CachedInputTokens,
		"cache_write_input_tokens":    u.CacheWriteInputTokens,
		"cache_write_5m_input_tokens": u.CacheWrite5MInputTokens,
		"cache_write_1h_input_tokens": u.CacheWrite1HInputTokens,
		"media_units":                 u.MediaUnits,
		"estimated_cost":              pricing.EstimatedCost,
		"unpriced":                    unpriced,
		"pricing_revision_id":         pricing.PricingRevisionID,
		"currency":                    pricing.Currency,
		"counted":                     markers.counted,
		"unpriced_counted":            markers.unpricedCounted,
		"incomplete_counted":          markers.incompleteCounted,
		"attribution":                 string(attribution.JSON(ev.Attribution)),
		"estimated_input_tokens":      estimatedTokens,
		"estimate_provenance":         estimateProvenance,
		"model_family":                attempt.Attempt.ModelFamily,
		"selector":                    selector,
		"baseline_cost":               baselineCost,
		"end_user_digest":             ev.EndUserDigest,
		"budget_exempt":               budgetExempt,
		"audio_input_tokens":          u.AudioInputTokens,
		"cached_audio_input_tokens":   u.CachedAudioInputTokens,
		"audio_output_tokens":         u.AudioOutputTokens,
		"image_input_tokens":          u.ImageInputTokens,
		"cached_image_input_tokens":   u.CachedImageInputTokens,
		"image_output_tokens":         u.ImageOutputTokens,
		"tool_calls":                  toolCalls,
		"batch":                       u.Batch,
		"pricing_components":          pricing.Components,
		"commitment_weight":           pricing.CommitmentWeight,
		"commitment_amount":           pricing.CommitmentAmount,
		"commitment_period":           pricing.CommitmentPeriod,
		"discount_id":                 pricing.DiscountID,
		"charge":                      pricing.Charge,
		"rate_card_revision_id":       pricing.RateCardRevisionID,
		"list_cost":                   pricing.ListCost,
		"contracted_cost":             pricing.ContractedCost,
		"caller_credential":           attempt.Attempt.Routing != nil && attempt.Attempt.Routing.CredentialSource == "caller",
		"cost_lines":                  pricing.CostLines,
		"charge_lines":                pricing.ChargeLines,
		"commitment_schedule_id":      pricing.CommitmentScheduleID,
		"commitment_bucket":           pricing.CommitmentBucket,
		"training_tokens":             u.TrainingTokens,
		"storage_byte_seconds":        u.StorageByteSeconds,
		"cache_token_seconds":         u.CacheTokenSeconds,
		"container_sessions":          pricebook.OptionalJSON(u.ContainerSessions),
		"invocation_count":            u.InvocationCount,
		"agent_principal_id":          ev.AgentPrincipalID,
		"delegation_pair_digest":      ev.DelegationPairDigest,
		"member_principal_id":         ev.MemberPrincipalID,
		"unpriced_cause":              cause,
		"response_cache":              responseCache,
		"cache_avoided_cost":          avoidedCost,
		"cache_budget_cost":           cacheBudgetCost,
		"cache_budget_charge":         cacheBudgetCharge,
	}
	return preparedFact{
		args: args,
		charge: factCharge{
			billable:          status != chargeNotBillable,
			cost:              pricing.EstimatedCost,
			charge:            pricing.Charge,
			cacheBudgetCost:   cacheBudgetCost,
			cacheBudgetCharge: cacheBudgetCharge,
			unpriced:          unpriced,
			uncharged:         pricing.Charge == nil,
			budgetExempt:      budgetExempt,
		},
	}, nil
}

func insertFact(ctx context.Context, tx pgx.Tx, ev *usage.Event, attempt usage.ValidatedAttempt, singleAttempt bool) (factCharge, error) {
	prepared, err := prepareFact(ctx, tx, ev, attempt, singleAttempt)
	if err != nil {
		return factCharge{}, err
	}
	if _, err := tx.Exec(ctx, insertFactSQL, prepared.args); err != nil {
		return factCharge{}, fmt.Errorf("persist attempt usage fact: %w", err)
	}
	return prepared.charge, nil
}

type unpricedCause string

const (
	costKnown             unpricedCause = ""
	incompleteUsage       unpricedCause = "incomplete_usage"
	noApplicablePrice     unpricedCause = "no_applicable_price"
	missingPriceComponent unpricedCause = "missing_price_component"
)

// Incomplete usage is never costed, so it is unpriced whatever rates exist. A
// provider that answered without reporting usage lands here, never as free.
func classifyUnpriced(status string, evidence usage.UsageEvidence, pricing pricebook.AttemptPricing) unpricedCause {
	switch {
	case status == chargeNotBillable:
		return costKnown
	case !evidence.Complete():
		return incompleteUsage
	case pricing.Complete:
		return costKnown
	case pricing.PricingRevisionID == nil:
		return noApplicablePrice
	default:
		return missingPriceComponent
	}
}

// factCharge is what one attempt fact may be charged: its estimated cost, nil
// when it has none, and whether it is billable without a price.
type factCharge struct {
	billable          bool
	cost              *string
	charge            *string
	cacheBudgetCost   string
	cacheBudgetCharge string
	unpriced          bool
	uncharged         bool
	budgetExempt      bool
}

func sumFactCharges(observedAt time.Time, charges []factCharge) (ledger.Delta, error) {
	costSum, chargeSum := decimal.Zero, decimal.Zero
	var unpriced, uncharged int64
	for _, c := range charges {
		if c.budgetExempt {
			continue
		}
		if c.cost != nil && *c.cost != "" && *c.cost != "0" {
			v, err := decimal.NewFromString(*c.cost)
			if err != nil {
				return ledger.Delta{}, err
			}
			costSum = costSum.Add(v)
		}
		if c.cacheBudgetCost != "" && c.cacheBudgetCost != "0" {
			v, err := decimal.NewFromString(c.cacheBudgetCost)
			if err != nil {
				return ledger.Delta{}, err
			}
			costSum = costSum.Add(v)
		}
		if c.charge != nil && *c.charge != "" && *c.charge != "0" {
			v, err := decimal.NewFromString(*c.charge)
			if err != nil {
				return ledger.Delta{}, err
			}
			chargeSum = chargeSum.Add(v)
		}
		if c.cacheBudgetCharge != "" && c.cacheBudgetCharge != "0" {
			v, err := decimal.NewFromString(c.cacheBudgetCharge)
			if err != nil {
				return ledger.Delta{}, err
			}
			chargeSum = chargeSum.Add(v)
		}
		if c.billable && c.unpriced {
			unpriced++
		}
		if c.billable && c.uncharged {
			uncharged++
		}
	}
	return ledger.Delta{
		ObservedAt: observedAt,
		Cost:       formatDecimal(costSum),
		Unpriced:   unpriced,
		Charge:     formatDecimal(chargeSum),
		Uncharged:  uncharged,
	}, nil
}

func formatDecimal(d decimal.Decimal) string {
	if d.IsZero() {
		return "0"
	}
	s := d.String()
	if strings.ContainsRune(s, '.') {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

// chargeSupply folds an attempt's cost into the spend windows of every capped
// or durably recorded owner it was dispatched against, keeping
// each owner's latest balance. The balances name the request, so installing
// them also removes what the gateway reserved against those caps.
func chargeSupply(ctx context.Context, tx pgx.Tx, ev *usage.Event, attempt usage.ValidatedAttempt, charge factCharge, balances map[string]limits.Snapshot, recordedOwners []string) error {
	if (!charge.billable || attempt.Attempt.Routing == nil) && len(recordedOwners) == 0 {
		return nil
	}
	cost, unpriced := "0", int64(0)
	if charge.cost != nil {
		cost = *charge.cost
	}
	if charge.unpriced {
		unpriced = 1
	}
	// Durable intents include uncapped owners. Their accounting cannot depend
	// on the optional list of currently capped owners in routing provenance.
	owners := slices.Clone(recordedOwners)
	if attempt.Attempt.Routing != nil {
		owners = append(owners, attempt.Attempt.Routing.Budgets...)
	}
	slices.Sort(owners)
	for _, owner := range slices.Compact(owners) {
		snapshots, err := ledger.AddDelta(ctx, tx, limits.OwnerSupply, owner, ledger.Delta{ObservedAt: ev.ObservedAt, Cost: cost, Unpriced: unpriced, Charge: "0"})
		if err != nil {
			return fmt.Errorf("apply supply cost delta: %w", err)
		}
		for _, snapshot := range named(snapshots, ev.RequestID) {
			balances[owner] = snapshot
		}
	}
	return nil
}

func applyComputedCostDelta(ctx context.Context, tx pgx.Tx, ev *usage.Event, factCount int, delta ledger.Delta) ([]limits.Snapshot, error) {
	endUsers, err := applyAttemptIdentityCostDelta(ctx, tx, ev, delta, nil)
	if err != nil {
		return nil, err
	}
	if factCount == 0 || ev.APIKeyID == "" {
		return endUsers, nil
	}
	snapshot, err := ledger.AddDelta(ctx, tx, limits.OwnerKey, ev.APIKeyID, delta)
	if err != nil {
		return nil, fmt.Errorf("apply request metadata cost delta: %w", err)
	}
	agent, err := applyAgentCostDelta(ctx, tx, ev, delta)
	if err != nil {
		return nil, err
	}
	snapshots := slices.Concat(named(slices.Concat(snapshot, agent), ev.RequestID), endUsers)
	if ev.BudgetGroupID == nil {
		return snapshots, nil
	}
	group, err := ledger.AddDelta(ctx, tx, limits.OwnerGroup, *ev.BudgetGroupID, delta)
	if err != nil {
		return nil, fmt.Errorf("apply request metadata group cost delta: %w", err)
	}
	return append(snapshots, named(group, ev.RequestID)...), nil
}

func applyAttemptCostDelta(ctx context.Context, tx pgx.Tx, ev *usage.Event, attemptID *string) ([]limits.Snapshot, error) {
	var facts int64
	delta := ledger.Delta{ObservedAt: ev.ObservedAt}
	if err := tx.QueryRow(ctx, factTotalsSQL, ev.EventID, attemptID).Scan(&facts, &delta.Cost, &delta.Unpriced, &delta.Charge, &delta.Uncharged); err != nil {
		return nil, fmt.Errorf("total attempt usage facts: %w", err)
	}
	endUsers, err := applyAttemptIdentityCostDelta(ctx, tx, ev, delta, attemptID)
	if err != nil {
		return nil, err
	}

	if facts == 0 || ev.APIKeyID == "" {
		return endUsers, nil
	}
	snapshot, err := ledger.AddDelta(ctx, tx, limits.OwnerKey, ev.APIKeyID, delta)
	if err != nil {
		return nil, fmt.Errorf("apply request metadata cost delta: %w", err)
	}
	agent, err := applyAgentCostDelta(ctx, tx, ev, delta)
	if err != nil {
		return nil, err
	}
	snapshots := slices.Concat(named(slices.Concat(snapshot, agent), ev.RequestID), endUsers)
	if ev.BudgetGroupID == nil {
		return snapshots, nil
	}
	group, err := ledger.AddDelta(ctx, tx, limits.OwnerGroup, *ev.BudgetGroupID, delta)
	if err != nil {
		return nil, fmt.Errorf("apply request metadata group cost delta: %w", err)
	}
	return append(snapshots, named(group, ev.RequestID)...), nil
}

func applyAgentCostDelta(ctx context.Context, tx pgx.Tx, ev *usage.Event, delta ledger.Delta) ([]limits.Snapshot, error) {
	if ev.AgentPrincipalID == "" {
		return nil, nil
	}
	snapshots, err := ledger.AddDelta(ctx, tx, limits.OwnerKey, ev.AgentPrincipalID, delta)
	if err != nil {
		return nil, fmt.Errorf("apply agent cost delta: %w", err)
	}
	return snapshots, nil
}

// A refusal before dispatch still establishes the durable current-window
// balance. It must not assume zero when this identity already has usage.
func applyEndUserCostDelta(ctx context.Context, tx pgx.Tx, ev *usage.Event, delta ledger.Delta) ([]limits.Snapshot, error) {
	if ev.EndUserDigest == "" || ev.APIKeyID == "" {
		return nil, nil
	}
	snapshots, err := ledger.AddEndUserDelta(ctx, tx, ev.APIKeyID, ev.EndUserDigest, delta)
	if err != nil {
		return nil, fmt.Errorf("apply end-user cost delta: %w", err)
	}
	return named(snapshots, ev.RequestID), nil
}

func applyAttemptIdentityCostDelta(ctx context.Context, tx pgx.Tx, ev *usage.Event, delta ledger.Delta, attemptID *string) ([]limits.Snapshot, error) {
	snapshots, err := applyEndUserCostDelta(ctx, tx, ev, delta)
	if err != nil {
		return nil, err
	}
	aggregates, err := ledger.AddAggregateDeltas(ctx, tx, ledger.AggregateEvent{
		EventID: ev.EventID, AttemptID: attemptID, KeyID: ev.APIKeyID, ProviderID: ev.ProviderID,
		Route: ev.RouteSlug, Labels: ev.Attribution, At: ev.ObservedAt,
	})
	if err != nil {
		return nil, fmt.Errorf("apply aggregate cost delta: %w", err)
	}
	return append(snapshots, named(aggregates, ev.RequestID)...), nil
}
