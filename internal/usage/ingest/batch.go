package ingest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/ledger"
	"github.com/tyk-swe/olp/internal/usage"
)

const markReceiptsPersistedBatchSQL = `UPDATE olp.request_metadata_event_receipts
       SET status = 'fact_persisted'
     WHERE event_id = ANY($1::uuid[]) AND status = 'pending'`

type batchItem struct {
	entry    StreamEntry
	accepted usage.AccountingEvent
}

type admittedBatchItem struct {
	item          batchItem
	delta         ledger.Delta
	factCount     int
	supplyCharges []supplyItemCharge
}

type supplyItemCharge struct {
	owners   []string
	cost     string
	unpriced int64
}

type batchPersistResult struct {
	committed []StreamEntry
	fallback  []StreamEntry
	snapshots []limits.Snapshot
}

func batchEligible(ev *usage.Event) bool {
	if workflowEvent(ev) {
		return false
	}
	if _, present := debitDispatchID(ev); present {
		return false
	}
	return true
}

var errBatchRequiresIndividualInit = errors.New("batch requires per-event account initialization")

const endUsersInitializedSQL = `SELECT NOT EXISTS (
 SELECT 1 FROM unnest($1::uuid[], $2::text[]) AS t(api_key_id, digest)
 LEFT JOIN olp.api_keys k ON k.id = t.api_key_id
 WHERE NOT EXISTS (SELECT 1 FROM olp.end_user_accounts a WHERE a.api_key_id = t.api_key_id AND a.end_user_digest = t.digest)
    OR (k.project_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM olp.end_user_accounts a WHERE a.project_id = k.project_id AND a.end_user_digest = t.digest))
)`

func batchAccountState(ctx context.Context, tx pgx.Tx, items []batchItem) (hasAggregates, canBatch bool, err error) {
	var hasUninitializedAggregates bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.aggregate_budget_accounts),
		EXISTS(SELECT 1 FROM olp.aggregate_budget_accounts WHERE NOT initialized)`).Scan(&hasAggregates, &hasUninitializedAggregates); err != nil {
		return false, false, fmt.Errorf("check aggregate budget accounts: %w", err)
	}
	if hasUninitializedAggregates {
		return hasAggregates, false, nil
	}
	var keyIDs, digests []string
	seen := map[[2]string]struct{}{}
	for _, item := range items {
		ev := item.accepted.Event()
		if ev.EndUserDigest == "" || ev.APIKeyID == "" {
			continue
		}
		pair := [2]string{ev.APIKeyID, ev.EndUserDigest}
		if _, ok := seen[pair]; ok {
			continue
		}
		seen[pair] = struct{}{}
		keyIDs = append(keyIDs, ev.APIKeyID)
		digests = append(digests, ev.EndUserDigest)
	}
	if len(keyIDs) == 0 {
		return hasAggregates, true, nil
	}
	var initialized bool
	if err = tx.QueryRow(ctx, endUsersInitializedSQL, keyIDs, digests).Scan(&initialized); err != nil {
		return false, false, fmt.Errorf("check end-user budget accounts: %w", err)
	}
	return hasAggregates, initialized, nil
}

func persistBatch(ctx context.Context, pool *pgxpool.Pool, items []batchItem) (batchPersistResult, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return batchPersistResult{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	hasAggregates, canBatch, err := batchAccountState(ctx, tx, items)
	if err != nil {
		return batchPersistResult{}, err
	}
	if !canBatch {
		fallback := make([]StreamEntry, len(items))
		for i, item := range items {
			fallback[i] = item.entry
		}
		return batchPersistResult{fallback: fallback}, nil
	}

	admitted, fallback, err := batchAdmitReceipts(ctx, tx, items)
	if err != nil {
		return batchPersistResult{}, err
	}
	if len(admitted) == 0 {
		return batchPersistResult{fallback: fallback}, nil
	}

	multiAttempts, err := batchInsertData(ctx, tx, admitted)
	if err != nil {
		return batchPersistResult{}, err
	}
	snapshots, err := batchApplyCostDeltas(ctx, tx, admitted, hasAggregates)
	if err != nil {
		return batchPersistResult{}, err
	}
	if err := batchFinalize(ctx, tx, admitted, multiAttempts); err != nil {
		return batchPersistResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return batchPersistResult{}, err
	}
	committed := make([]StreamEntry, len(admitted))
	for i, item := range admitted {
		committed[i] = item.item.entry
	}
	return batchPersistResult{committed: committed, fallback: fallback, snapshots: snapshots}, nil
}

func batchAdmitReceipts(ctx context.Context, tx pgx.Tx, items []batchItem) ([]admittedBatchItem, []StreamEntry, error) {
	b := &pgx.Batch{}
	for _, item := range items {
		ev, digest := item.accepted.Event(), item.accepted.Digest()
		b.Queue(admitReceiptSQL, ev.EventID, ev.RequestID, digest[:], ev.ObservedAt,
			usage.ReplayHorizonDays, usage.FutureSkewMinutes)
	}
	br := tx.SendBatch(ctx, b)
	var admitted []admittedBatchItem
	var fallback []StreamEntry
	for _, item := range items {
		var claimed string
		err := br.QueryRow().Scan(&claimed)
		if err == nil {
			admitted = append(admitted, admittedBatchItem{item: item})
			continue
		}
		if errors.Is(err, pgx.ErrNoRows) {
			fallback = append(fallback, item.entry)
			continue
		}
		_ = br.Close()
		return nil, nil, fmt.Errorf("admit request metadata receipt batch: %w", err)
	}
	if err := br.Close(); err != nil {
		return nil, nil, fmt.Errorf("admit request metadata receipt batch: %w", err)
	}
	return admitted, fallback, nil
}

func batchInsertData(ctx context.Context, tx pgx.Tx, admitted []admittedBatchItem) ([]string, error) {
	b := &pgx.Batch{}
	var multiAttempts []string
	for i := range admitted {
		ev, validated := admitted[i].item.accepted.Event(), admitted[i].item.accepted.Validated()
		queueRequestRows(b, ev, validated)
		if !validated.HasAttempts {
			admitted[i].delta = ledger.Delta{ObservedAt: ev.ObservedAt, Cost: "0", Charge: "0"}
			continue
		}
		b.Queue(insertAnchorSQL, ev.RequestID, ev.RequestStartedAt)
		singleAttempt := len(validated.Attempts) == 1
		if !singleAttempt {
			multiAttempts = append(multiAttempts, ev.RequestID)
		}
		charges := make([]factCharge, 0, len(validated.Attempts))
		for _, attempt := range validated.Attempts {
			prepared, err := prepareFact(ctx, tx, ev, attempt, singleAttempt)
			if err != nil {
				return nil, err
			}
			b.Queue(insertFactSQL, prepared.args...)
			charges = append(charges, prepared.charge)
			if sc, ok := collectSupplyCharge(attempt, prepared.charge); ok {
				admitted[i].supplyCharges = append(admitted[i].supplyCharges, sc)
			}
		}
		delta, err := sumFactCharges(ev.ObservedAt, charges)
		if err != nil {
			return nil, err
		}
		admitted[i].delta = delta
		admitted[i].factCount = len(charges)
	}
	br := tx.SendBatch(ctx, b)
	for range b.Len() {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return nil, fmt.Errorf("persist request metadata batch: %w", err)
		}
	}
	if err := br.Close(); err != nil {
		return nil, fmt.Errorf("persist request metadata batch: %w", err)
	}
	return multiAttempts, nil
}

func queueRequestRows(b *pgx.Batch, ev *usage.Event, validated *usage.Validated) {
	var completedAt, latency any = ev.RequestCompletedAt, validated.LatencyMS
	if ev.HTTPOutcomePending {
		completedAt, latency = nil, nil
	}
	b.Queue(insertRequestSQL, ev.RequestID, ev.RuntimeGenerationID, ev.APIKeyID,
		ev.RouteSlug, ev.Operation, ev.Surface, ev.RequestStartedAt, completedAt,
		validated.StatusCode, ev.ErrorClass, latency, validated.FirstByteMS,
		validated.AttemptCount, ev.BudgetGroupID, string(attribution.JSON(ev.Attribution)),
		cmp.Or(ev.Origin, usage.OriginCaller),
		ev.ParentRequestID, ev.EndUserDigest, ev.BudgetBoundary, ev.PayloadCaptured,
		guardrailJSON(ev.GuardrailDecisions), ev.EvaluatorGuardrailID, ev.CacheResult, ev.CacheLookupReason)
	for _, attempt := range validated.Attempts {
		var attemptCompletedAt, attemptLatency any = attempt.Attempt.CompletedAt, attempt.LatencyMS
		if ev.HTTPOutcomePending && attempt.Ordinal == validated.AttemptCount {
			attemptCompletedAt, attemptLatency = nil, nil
		}
		var routing any
		if attempt.Attempt.Routing != nil {
			routing = attempt.Attempt.Routing
		}
		b.Queue(insertAttemptSQL, attempt.Attempt.ID, ev.RequestID,
			ev.RequestStartedAt, attempt.Ordinal, attempt.Attempt.ProviderID,
			attempt.Attempt.UpstreamModel, attempt.Attempt.StartedAt, attemptCompletedAt,
			attempt.StatusCode, attempt.Attempt.ErrorClass, attempt.Attempt.Committed,
			attemptLatency, attempt.FirstByteMS, routing, guardrailJSON(attempt.Attempt.GuardrailDecisions), attempt.Attempt.ProviderRequestID)
	}
}

func collectSupplyCharge(attempt usage.ValidatedAttempt, charge factCharge) (supplyItemCharge, bool) {
	if !charge.billable || attempt.Attempt.Routing == nil || len(attempt.Attempt.Routing.Budgets) == 0 {
		return supplyItemCharge{}, false
	}
	cost, unpriced := "0", int64(0)
	if charge.cost != nil {
		cost = *charge.cost
	}
	if charge.unpriced {
		unpriced = 1
	}
	owners := slices.Clone(attempt.Attempt.Routing.Budgets)
	slices.Sort(owners)
	return supplyItemCharge{owners: slices.Compact(owners), cost: cost, unpriced: unpriced}, true
}

type ownerDeltaKey struct {
	kind    limits.OwnerKind
	ownerID string
	bucket  time.Time
}

type aggregatedOwnerDelta struct {
	key        ownerDeltaKey
	delta      ledger.Delta
	requestIDs []string
}

func accumulateOwnerDelta(groups map[ownerDeltaKey]*aggregatedOwnerDelta, kind limits.OwnerKind, ownerID string, d ledger.Delta, requestID string) error {
	key := ownerDeltaKey{kind: kind, ownerID: ownerID, bucket: d.ObservedAt.UTC().Truncate(15 * time.Minute)}
	agg, ok := groups[key]
	if !ok {
		groups[key] = &aggregatedOwnerDelta{key: key, delta: d, requestIDs: []string{requestID}}
		return nil
	}
	cost, err := addDecimalStrings(agg.delta.Cost, d.Cost)
	if err != nil {
		return err
	}
	charge, err := addDecimalStrings(agg.delta.Charge, d.Charge)
	if err != nil {
		return err
	}
	agg.delta.Cost = cost
	agg.delta.Charge = charge
	agg.delta.Unpriced += d.Unpriced
	agg.delta.Uncharged += d.Uncharged
	if d.ObservedAt.After(agg.delta.ObservedAt) {
		agg.delta.ObservedAt = d.ObservedAt
	}
	agg.requestIDs = append(agg.requestIDs, requestID)
	return nil
}

func batchApplyCostDeltas(ctx context.Context, tx pgx.Tx, admitted []admittedBatchItem, hasAggregates bool) ([]limits.Snapshot, error) {
	groups := make(map[ownerDeltaKey]*aggregatedOwnerDelta)
	var snapshots []limits.Snapshot
	for _, item := range admitted {
		ev := item.item.accepted.Event()
		if err := collectBatchOwnerDeltas(groups, item, ev); err != nil {
			return nil, err
		}
		endUsers, err := applyEndUserCostDelta(ctx, tx, ev, item.delta)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, endUsers...)
		if hasAggregates {
			agg, initializedAny, err := ledger.AddAggregateDeltasChecked(ctx, tx, ledger.AggregateEvent{
				EventID: ev.EventID, KeyID: ev.APIKeyID, ProviderID: ev.ProviderID,
				Route: ev.RouteSlug, Labels: ev.Attribution, At: ev.ObservedAt,
			})
			if err != nil {
				return nil, fmt.Errorf("apply aggregate cost delta: %w", err)
			}
			if initializedAny && len(admitted) > 1 {
				return nil, errBatchRequiresIndividualInit
			}
			snapshots = append(snapshots, named(agg, ev.RequestID)...)
		}
	}
	ordered := make([]*aggregatedOwnerDelta, 0, len(groups))
	for _, g := range groups {
		ordered = append(ordered, g)
	}
	slices.SortFunc(ordered, func(a, b *aggregatedOwnerDelta) int {
		return cmp.Or(
			cmp.Compare(string(a.key.kind), string(b.key.kind)),
			cmp.Compare(a.key.ownerID, b.key.ownerID),
			a.key.bucket.Compare(b.key.bucket),
		)
	})
	for _, g := range ordered {
		applied, err := ledger.AddDelta(ctx, tx, g.key.kind, g.key.ownerID, g.delta)
		if err != nil {
			return nil, fmt.Errorf("apply batched %s cost delta: %w", g.key.kind, err)
		}
		slices.Sort(g.requestIDs)
		for _, reqID := range slices.Compact(g.requestIDs) {
			snapshots = append(snapshots, named(applied, reqID)...)
		}
	}
	return snapshots, nil
}

func collectBatchOwnerDeltas(groups map[ownerDeltaKey]*aggregatedOwnerDelta, item admittedBatchItem, ev *usage.Event) error {
	for _, sc := range item.supplyCharges {
		sd := ledger.Delta{ObservedAt: ev.ObservedAt, Cost: sc.cost, Unpriced: sc.unpriced, Charge: "0"}
		for _, owner := range sc.owners {
			if err := accumulateOwnerDelta(groups, limits.OwnerSupply, owner, sd, ev.RequestID); err != nil {
				return err
			}
		}
	}
	if item.factCount == 0 || ev.APIKeyID == "" {
		return nil
	}
	if err := accumulateOwnerDelta(groups, limits.OwnerKey, ev.APIKeyID, item.delta, ev.RequestID); err != nil {
		return err
	}
	if ev.AgentPrincipalID != "" {
		if err := accumulateOwnerDelta(groups, limits.OwnerKey, ev.AgentPrincipalID, item.delta, ev.RequestID); err != nil {
			return err
		}
	}
	if ev.BudgetGroupID != nil {
		if err := accumulateOwnerDelta(groups, limits.OwnerGroup, *ev.BudgetGroupID, item.delta, ev.RequestID); err != nil {
			return err
		}
	}
	return nil
}

func batchFinalize(ctx context.Context, tx pgx.Tx, admitted []admittedBatchItem, multiAttempts []string) error {
	for _, reqID := range multiAttempts {
		if _, err := tx.Exec(ctx, recomputeMarkersSQL, reqID); err != nil {
			return fmt.Errorf("recompute usage markers: %w", err)
		}
	}
	eventIDs := make([]string, len(admitted))
	for i, item := range admitted {
		eventIDs[i] = item.item.accepted.Event().EventID
	}
	if _, err := tx.Exec(ctx, markReceiptsPersistedBatchSQL, eventIDs); err != nil {
		return fmt.Errorf("mark request metadata receipts persisted: %w", err)
	}
	return nil
}
