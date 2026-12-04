package workflow

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func ModelCost(wf *Call, runLimits limits.WorkflowBounds, snapshot *routing.View, attempt routing.Attempt, settledCost rates.Cost, output *int64, useMetadataOutput bool) *fault.Error {
	if wf == nil || runLimits.MaxRunCost == nil {
		return nil
	}
	if attempt.Price == nil || snapshot == nil {
		return UnboundedCost()
	}
	provider, ok := snapshot.FindProvider(attempt.ProviderID)
	if !ok {
		return UnboundedCost()
	}
	metadata, valid := provider.Metadata(attempt.UpstreamModel)
	if !valid || metadata.ContextLength == nil || *metadata.ContextLength < 1 {
		return UnboundedCost()
	}
	resolvedOutput := output
	if useMetadataOutput {
		resolvedOutput = metadata.MaxOutputTokens
	}
	if resolvedOutput == nil || *resolvedOutput < 1 {
		return UnboundedCost()
	}
	bound, priced := attempt.Price.WorkflowModelCostBound(*metadata.ContextLength, *resolvedOutput, attempt.Discount)
	if !priced {
		return UnboundedCost()
	}
	return CheckCost(wf, runLimits, settledCost, bound)
}

func ToolCost(wf *Call, runLimits limits.WorkflowBounds, tool Tool, settledCost rates.Cost) (rates.Cost, bool, *fault.Error) {
	if tool.Definition.UnitPrice == nil {
		if runLimits.MaxRunCost == nil {
			return rates.Cost{}, false, nil
		}
		return rates.Cost{}, false, UnboundedCost()
	}
	bound, ok := rates.ParseCost(*tool.Definition.UnitPrice)
	if !ok {
		if runLimits.MaxRunCost == nil {
			return rates.Cost{}, false, nil
		}
		return rates.Cost{}, false, UnboundedCost()
	}
	if runLimits.MaxRunCost == nil {
		return bound, true, nil
	}
	return bound, true, CheckCost(wf, runLimits, settledCost, bound)
}

func CheckCost(wf *Call, runLimits limits.WorkflowBounds, settledCost, next rates.Cost) *fault.Error {
	limit, ok := rates.ParseCost(*runLimits.MaxRunCost)
	if !ok || wf.UnknownCost {
		return UnboundedCost()
	}
	if wf.PriorCost.Add(settledCost).Add(wf.ToolCost).Add(next).Cmp(limit) > 0 {
		return fault.InvalidRequest("run_cost_limit", "The next workflow step exceeds the run cost limit.", nil)
	}
	return nil
}

func UnboundedCost() *fault.Error {
	return fault.InvalidRequest("run_cost_unbounded", "The workflow step cannot be bounded under the run cost limit.", nil)
}

func ReserveRun(ctx context.Context, adm *quota.Admission, wf *Call, keyID string, runLimits limits.WorkflowBounds) (*admission.Lease, *fault.Error) {
	if wf == nil {
		return nil, nil
	}
	if !adm.Ready() {
		if runLimits.MaxConcurrentRuns == nil {
			return nil, nil
		}
		return nil, quota.LimitsUnavailable()
	}
	reserveCtx, cancel := context.WithTimeout(ctx, quota.ReserveTimeout)
	defer cancel()
	lease, err := adm.Reserve(reserveCtx, admission.Request{
		Lookup:   "run_" + strings.ReplaceAll(keyID, "-", ""),
		LeaseTTL: time.Duration(*runLimits.MaxDurationSeconds)*time.Second + time.Minute,
		Rate:     admission.RateLimits{MaxConcurrency: runLimits.MaxConcurrentRuns, TrackConcurrency: true},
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
