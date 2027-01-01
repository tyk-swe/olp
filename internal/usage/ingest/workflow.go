package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/usage"
)

// WorkflowEventID gives each request in a workflow its own stable receipt identity.
func WorkflowEventID(runID, requestID string) (uuid.UUID, error) {
	run, err := uuid.Parse(runID)
	if err != nil {
		return uuid.Nil, err
	}
	request, err := uuid.Parse(requestID)
	if err != nil {
		return uuid.Nil, err
	}
	return uuid.NewSHA1(run, []byte("request:"+request.String())), nil
}

func workflowReferenceMatches(event *usage.Event, ref *usage.ExecutionReference, attemptID string) bool {
	if ref == nil || ref.RunID == "" || ref.DispatchID != attemptID {
		return false
	}
	if ref.RunID == event.EventID {
		return true
	}
	id, err := WorkflowEventID(ref.RunID, event.RequestID)
	return err == nil && id.String() == event.EventID
}

func workflowRunID(event *usage.Event) string {
	if event == nil {
		return ""
	}
	for _, attempt := range event.Attempts {
		if attempt.Execution != nil && attempt.Execution.RunID != "" {
			return attempt.Execution.RunID
		}
	}
	return ""
}

func workflowEvent(event *usage.Event) bool {
	return workflowRunID(event) != ""
}

func persistWorkflowTerminalTx(ctx context.Context, tx pgx.Tx, accepted usage.AccountingEvent) (Persisted, error) {
	event, validated := accepted.Event(), accepted.Validated()
	runID := workflowRunID(event)
	for _, attempt := range validated.Attempts {
		ref := attempt.Attempt.Execution
		if ref == nil {
			continue
		}
		if !workflowReferenceMatches(event, ref, attempt.Attempt.ID) || runID != ref.RunID {
			return Persisted{}, debits.ErrConflict
		}
	}
	digest := accepted.Digest()
	var claimed string
	claimErr := tx.QueryRow(ctx, `INSERT INTO olp.request_metadata_event_receipts(event_id,request_id,event_sha256,status,observed_at)
SELECT $1,$2,$3,'pending',$4 WHERE $4 >= now()-make_interval(days=>$5) AND $4 <= now()+make_interval(mins=>$6)
AND NOT EXISTS(SELECT 1 FROM olp.attempt_usage_facts WHERE (event_id=$1 OR request_id=$2) AND NOT (event_id=$1 AND request_id=$2))
ON CONFLICT DO NOTHING RETURNING event_id::text`, event.EventID, event.RequestID, digest[:], event.ObservedAt, usage.ReplayHorizonDays, usage.FutureSkewMinutes).Scan(&claimed)
	if errors.Is(claimErr, pgx.ErrNoRows) {
		var existing []byte
		if err := tx.QueryRow(ctx, `SELECT event_sha256 FROM olp.request_metadata_event_receipts WHERE event_id=$1 AND request_id=$2`, event.EventID, event.RequestID).Scan(&existing); err == nil && string(existing) == string(digest[:]) {
			return Persisted{Outcome: PersistOutcomeDuplicate}, nil
		}
		return Persisted{}, fmt.Errorf("%w: workflow receipt conflicts with accounting", usage.ErrInvalidEvent)
	}
	if claimErr != nil {
		return Persisted{}, claimErr
	}
	if err := insertRequestRows(ctx, tx, event, validated); err != nil {
		return Persisted{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE olp.requests SET completed_at=$3,status_code=$4,error_class=$5,total_latency_ms=$6,first_byte_ms=$7,attempt_count=$8,budget_boundary=$9,payload_captured=$10,payload_opted_out=$14,guardrail_decisions=$11::jsonb,evaluator_guardrail_id=$12::uuid,cache_result=NULLIF($13,'') WHERE id=$1 AND started_at=$2`, event.RequestID, event.RequestStartedAt, event.RequestCompletedAt, validated.StatusCode, event.ErrorClass, validated.LatencyMS, validated.FirstByteMS, validated.AttemptCount, event.BudgetBoundary, event.PayloadCaptured, guardrailJSON(event.GuardrailDecisions), event.EvaluatorGuardrailID, event.CacheResult, event.PayloadOptedOut); err != nil {
		return Persisted{}, err
	}
	if _, err := tx.Exec(ctx, insertAnchorSQL, event.RequestID, event.RequestStartedAt); err != nil {
		return Persisted{}, err
	}
	for _, attempt := range validated.Attempts {
		if _, err := tx.Exec(ctx, `UPDATE olp.attempts SET completed_at=$3,status_code=$4,error_class=$5,committed=$6,latency_ms=$7,first_byte_ms=$8 WHERE id=$1 AND request_id=$2`, attempt.Attempt.ID, event.RequestID, attempt.Attempt.CompletedAt, attempt.StatusCode, attempt.Attempt.ErrorClass, attempt.Attempt.Committed, attempt.LatencyMS, attempt.FirstByteMS); err != nil {
			return Persisted{}, err
		}
		ref := attempt.Attempt.Execution
		if ref != nil {
			var existing bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.execution_debits WHERE id=$1 AND run_id=$2 AND step_id=$3 AND api_key_id=$4 AND kind='model' AND state IN ('dispatched','outcome_unknown','settled'))`, ref.DispatchID, ref.RunID, ref.StepID, event.APIKeyID).Scan(&existing); err != nil {
				return Persisted{}, err
			}
			if !existing {
				return Persisted{}, debits.ErrConflict
			}
			continue
		}
		if attempt.Usage.Evidence.Observed() || attempt.Usage.Evidence.Uncertain() {
			return Persisted{}, debits.ErrConflict
		}
		if _, err := insertFact(ctx, tx, event, attempt, false); err != nil {
			return Persisted{}, err
		}
	}
	if _, err := tx.Exec(ctx, recomputeMarkersSQL, event.RequestID); err != nil {
		return Persisted{}, err
	}
	if err := markReceiptPersisted(ctx, tx, event); err != nil {
		return Persisted{}, err
	}
	return Persisted{Outcome: PersistOutcomePersisted}, nil
}

func PersistWorkflowAttempt(ctx context.Context, pool *pgxpool.Pool, event *usage.Event, index int) ([]limits.Snapshot, error) {
	validated, err := usage.Validate(event)
	if err != nil {
		return nil, err
	}
	if index < 0 || index != len(validated.Attempts)-1 {
		return nil, debits.ErrConflict
	}
	attempt := validated.Attempts[index]
	ref := attempt.Attempt.Execution
	if !workflowReferenceMatches(event, ref, attempt.Attempt.ID) {
		return nil, debits.ErrConflict
	}
	payload, err := json.Marshal(attempt.Attempt)
	if err != nil {
		return nil, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	single := &usage.Event{APIKeyID: event.APIKeyID, RuntimeGenerationID: event.RuntimeGenerationID, Attempts: []usage.Attempt{*attempt.Attempt}}
	currency, owners, err := validateDebitEvent(ctx, tx, single, ref.DispatchID)
	if err != nil {
		return nil, err
	}
	replayed, err := replayWorkflowDebitResult(ctx, tx, ref.DispatchID, event, payload)
	if replayed || err != nil {
		return nil, err
	}
	allSnapshots, complete, err := settleWorkflowAttemptTx(ctx, tx, event, validated, attempt, ref.DispatchID, payload, currency, owners)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if !complete {
		return allSnapshots, fmt.Errorf("workflow model usage is incomplete")
	}
	return allSnapshots, nil
}

func replayWorkflowDebitResult(ctx context.Context, tx pgx.Tx, dispatchID string, event *usage.Event, payload []byte) (bool, error) {
	identity := sessionDebitResult(dispatchID, event, payload, "0", "0", false)
	var retainedCost, retainedCharge string
	var retainedComplete bool
	err := tx.QueryRow(ctx, `SELECT cost::text,charge::text,complete FROM olp.execution_debit_results WHERE dispatch_id=$1 AND result_digest=$2`,
		dispatchID, identity.ResultDigest).Scan(&retainedCost, &retainedCharge, &retainedComplete)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	retained := sessionDebitResult(dispatchID, event, payload, retainedCost, retainedCharge, retainedComplete)
	if _, err := debits.ResultReplayTx(ctx, tx, retained); err != nil {
		return true, err
	}
	if !retainedComplete {
		return true, fmt.Errorf("workflow model usage is incomplete")
	}
	return true, nil
}

func settleWorkflowAttemptTx(ctx context.Context, tx pgx.Tx, event *usage.Event, validated *usage.Validated,
	attempt usage.ValidatedAttempt, dispatchID string, payload []byte, currency string, owners []string) ([]limits.Snapshot, bool, error) {
	if err := insertRequestRows(ctx, tx, event, validated); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE olp.requests SET completed_at=NULL,status_code=NULL,error_class=NULL,total_latency_ms=NULL,first_byte_ms=NULL,attempt_count=$3 WHERE id=$1 AND started_at=$2`,
		event.RequestID, event.RequestStartedAt, validated.AttemptCount); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(ctx, insertAnchorSQL, event.RequestID, event.RequestStartedAt); err != nil {
		return nil, false, err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.attempt_usage_facts WHERE attempt_id=$1 OR (request_id=$2 AND attempt_ordinal=$3))`,
		attempt.Attempt.ID, event.RequestID, attempt.Ordinal).Scan(&exists); err != nil {
		return nil, false, err
	}
	if exists {
		return nil, false, debits.ErrConflict
	}
	charge, err := insertFact(ctx, tx, event, attempt, false)
	if err != nil {
		return nil, false, err
	}
	supply := map[string]limits.Snapshot{}
	if err := chargeSupply(ctx, tx, event, attempt, charge, supply, owners); err != nil {
		return nil, false, err
	}
	snapshots, err := applyAttemptCostDelta(ctx, tx, event, &attempt.Attempt.ID)
	if err != nil {
		return nil, false, err
	}
	supplySnapshots := slices.Collect(func(yield func(limits.Snapshot) bool) {
		for _, owner := range slices.Sorted(maps.Keys(supply)) {
			if !yield(supply[owner]) {
				return
			}
		}
	})
	allSnapshots := slices.Concat(snapshots, supplySnapshots)
	if _, err := tx.Exec(ctx, recomputeMarkersSQL, event.RequestID); err != nil {
		return nil, false, err
	}
	var cost, billed string
	var factsComplete bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(estimated_cost,0)::text,COALESCE(charge,0)::text,charge_status='not_billable' OR (usage_complete AND NOT unpriced AND estimated_cost IS NOT NULL AND charge IS NOT NULL AND (currency=$2 OR (estimated_cost=0 AND charge=0))) FROM olp.attempt_usage_facts WHERE attempt_id=$1`,
		attempt.Attempt.ID, currency).Scan(&cost, &billed, &factsComplete); err != nil {
		return nil, false, err
	}
	complete := factsComplete && attempt.Attempt.Usage != nil && attempt.Attempt.Usage.Evidence.Complete() && !attempt.Attempt.Usage.Evidence.Uncertain()
	result := sessionDebitResult(dispatchID, event, payload, cost, billed, complete)
	if err := debits.SettleTx(ctx, tx, result, allSnapshots); err != nil {
		return nil, false, err
	}
	return allSnapshots, complete, nil
}
