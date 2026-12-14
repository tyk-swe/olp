package workflow

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func checkToolTurn(bounds limits.WorkflowBounds, iteration, projectedCalls int) *fault.Error {
	if int64(iteration)+1 >= *bounds.MaxIterations {
		return fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)
	}
	if int64(projectedCalls) > *bounds.MaxToolCalls {
		return fault.InvalidRequest("tool_call_limit", "The workflow reached its tool call limit.", nil)
	}
	return nil
}

func (run *Run) ModelCostLimit(attempt routing.Attempt, evidence quota.Evidence, generationOutput func() *int64) *fault.Error {
	if run == nil || run.bounds.MaxRunCost == nil {
		return nil
	}
	if attempt.Price == nil || evidence.Snapshot == nil {
		return unboundedCost()
	}
	provider, ok := evidence.Snapshot.FindProvider(attempt.ProviderID)
	if !ok {
		return unboundedCost()
	}
	metadata, valid := provider.Metadata(attempt.UpstreamModel)
	if !valid || metadata.ContextLength == nil || *metadata.ContextLength < 1 {
		return unboundedCost()
	}
	output := metadata.MaxOutputTokens
	if generationOutput != nil {
		output = generationOutput()
	}
	if output == nil || *output < 1 {
		return unboundedCost()
	}
	bound, priced := attempt.Price.WorkflowModelCostBound(*metadata.ContextLength, *output, attempt.Discount)
	if !priced {
		return unboundedCost()
	}
	return run.checkCost(evidence.Cost(""), bound)
}

func (run *Run) checkToolCost(tool Tool) (rates.Cost, bool, *fault.Error) {
	bound, ok := rates.ParseCost(ptr.Value(tool.Definition.UnitPrice))
	if run.bounds.MaxRunCost == nil {
		return bound, ok, nil
	}
	if !ok {
		return rates.Cost{}, false, unboundedCost()
	}
	return bound, true, run.checkCost(run.host.Evidence().Cost(""), bound)
}

func (run *Run) checkCost(settledCost, next rates.Cost) *fault.Error {
	limit, ok := rates.ParseCost(*run.bounds.MaxRunCost)
	if !ok || run.unknownCost {
		return unboundedCost()
	}
	if run.priorCost.Add(settledCost).Add(run.toolCost).Add(next).Cmp(limit) > 0 {
		return fault.InvalidRequest("run_cost_limit", "The next workflow step exceeds the run cost limit.", nil)
	}
	return nil
}

func unboundedCost() *fault.Error {
	return fault.InvalidRequest("run_cost_unbounded", "The workflow step cannot be bounded under the run cost limit.", nil)
}

func (run *Run) Reserve(ctx context.Context, keyID string) (*admission.Lease, *fault.Error) {
	if run == nil {
		return nil, nil
	}
	adm := run.engine.Admission
	if !adm.Ready() {
		if run.bounds.MaxConcurrentRuns == nil {
			return nil, nil
		}
		return nil, quota.LimitsUnavailable()
	}
	reserveCtx, cancel := context.WithTimeout(ctx, quota.ReserveTimeout)
	defer cancel()
	lease, err := adm.Reserve(reserveCtx, admission.Request{
		Lookup:   "run_" + strings.ReplaceAll(keyID, "-", ""),
		LeaseTTL: time.Duration(*run.bounds.MaxDurationSeconds)*time.Second + time.Minute,
		Rate:     admission.RateLimits{MaxConcurrency: run.bounds.MaxConcurrentRuns, TrackConcurrency: true},
	})
	if err == nil {
		return lease, nil
	}
	var exceeded *limits.ExceededError
	if errors.As(err, &exceeded) {
		return nil, quota.RateLimited(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate)
	}
	return nil, adm.Outage(keyID, false, err)
}
