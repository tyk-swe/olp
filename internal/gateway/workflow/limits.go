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
	"github.com/tyk-swe/olp/internal/mcp"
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

func (run *Run) ModelCostLimit(attempt routing.Attempt, evidence quota.Evidence, generation *routing.TokenDemand) *fault.Error {
	if run == nil || run.bounds.MaxRunCost == nil {
		return nil
	}
	if run.unknownCost || evidence.Snapshot == nil {
		return unboundedCost()
	}
	provider, ok := evidence.Snapshot.LookupProvider(attempt.ProviderID)
	if !ok {
		return unboundedCost()
	}
	budget := run.budget(evidence.Cost(""))
	if failure := budget.CheckModel(provider, attempt.UpstreamModel, attempt.Price, attempt.Discount, generation); failure != nil {
		return toolError(failure)
	}
	return nil
}

func (run *Run) budget(settled rates.Cost) mcp.WorkflowBudget {
	return mcp.WorkflowBudget{Limit: *run.bounds.MaxRunCost, Spent: run.priorCost.Add(settled).Add(run.toolCost)}
}

func (run *Run) checkToolBatchCost(tools []Tool) ([]rates.Cost, []bool, *fault.Error) {
	costs := make([]rates.Cost, len(tools))
	known := make([]bool, len(tools))
	var cumulative rates.Cost
	for i, tool := range tools {
		bound, ok := rates.ParseCost(ptr.Value(tool.Definition.UnitPrice))
		costs[i] = bound
		known[i] = ok
		if run.bounds.MaxRunCost == nil {
			continue
		}
		if !ok {
			return nil, nil, unboundedCost()
		}
		cumulative = cumulative.Add(bound)
	}
	if run.bounds.MaxRunCost != nil && len(tools) > 0 {
		if err := run.checkCost(run.host.Evidence().Cost(""), cumulative); err != nil {
			return nil, nil, err
		}
	}
	return costs, known, nil
}

func (run *Run) checkCost(settledCost, next rates.Cost) *fault.Error {
	if run.unknownCost {
		return unboundedCost()
	}
	if failure := run.budget(settledCost).CheckCost(next); failure != nil {
		return toolError(failure)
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
	if exceeded, ok := errors.AsType[*limits.ExceededError](err); ok {
		return nil, quota.RateLimited(exceeded.Dimension, exceeded.RetryAfter, exceeded.Estimate)
	}
	return nil, adm.Outage(keyID, false, err)
}
