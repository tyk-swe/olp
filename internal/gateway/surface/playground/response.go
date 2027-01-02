package playground

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func winningAttempt(trail kernel.MemberTrail) *events.AttemptFact {
	for i := len(trail.Facts) - 1; i >= 0; i-- {
		if events.AttemptSuccessful(&trail.Facts[i]) {
			return &trail.Facts[i]
		}
	}
	for i := len(trail.Facts) - 1; i >= 0; i-- {
		if trail.Facts[i].Class == kernel.ClassSuccess {
			return &trail.Facts[i]
		}
	}
	if len(trail.Facts) > 0 {
		return &trail.Facts[len(trail.Facts)-1]
	}
	return nil
}

func attemptTTFT(trail kernel.MemberTrail) *int64 {
	if fact := winningAttempt(trail); fact != nil {
		if fact.FirstOutput != nil {
			ms := events.Milliseconds(*fact.FirstOutput)
			return &ms
		}
		if fact.FirstChunk != nil {
			ms := events.Milliseconds(*fact.FirstChunk)
			return &ms
		}
	}
	for i := len(trail.Facts) - 1; i >= 0; i-- {
		fact := &trail.Facts[i]
		if fact.FirstOutput != nil {
			ms := events.Milliseconds(*fact.FirstOutput)
			return &ms
		}
		if fact.FirstChunk != nil {
			ms := events.Milliseconds(*fact.FirstChunk)
			return &ms
		}
	}
	return nil
}

func attemptEstimatedCost(trail kernel.MemberTrail, c *wire.Completion, operation string) (*string, *string) {
	fact := winningAttempt(trail)
	if fact == nil || fact.Price == nil {
		return nil, nil
	}
	var attemptUsage usage.AttemptUsage
	if c != nil && c.Usage != nil {
		attemptUsage = usage.ObservedAttemptUsage(c.Usage, true, operation)
	} else {
		attemptUsage = events.AttemptUsage(fact, operation)
	}
	successful := events.AttemptSuccessful(fact) || fact.Class == kernel.ClassSuccess || (fact.Class == "" && fact.Status == 0)
	cost, ok := fact.Price.Cost(attemptUsage, fact.StartedAt, successful, fact.Discount)
	if !ok {
		return nil, nil
	}
	amount := cost.String()
	var currency *string
	if fact.Price.Currency != "" {
		cur := fact.Price.Currency
		currency = &cur
	}
	return &amount, currency
}

func routingEvidence(trail kernel.MemberTrail) []map[string]any {
	evidenceRows := []map[string]any{}
	for _, fact := range trail.Facts {
		var evidence routing.Decision
		for _, decision := range trail.Decisions {
			if decision.TargetID == fact.TargetID && decision.CredentialSlotID != nil && *decision.CredentialSlotID == fact.SlotID {
				evidence = decision
				break
			}
		}
		evidenceRows = append(evidenceRows, map[string]any{
			"target_id":      fact.TargetID,
			"provider_id":    fact.ProviderID,
			"upstream_model": fact.UpstreamModel,
			"eligible":       true,
			"priority":       attemptPriority(trail, fact.TargetID),
			"strategy":       fact.Strategy,
			"price":          fact.Price, "vendor_id": fact.VendorID, "performance": evidence.Performance, "metadata_observed_at": evidence.MetadataObservedAt,
			"attempt":            fact.Ordinal,
			"credential_slot_id": fact.SlotID,
			"reason":             fact.Class,
		})
	}
	return evidenceRows
}

func response(trail kernel.MemberTrail, c *wire.Completion, in request, toolExecutions []ToolExecution) map[string]any {
	routing := routingEvidence(trail)
	estimatedCost, currency := attemptEstimatedCost(trail, c, in.operation())
	if in.operation() != "generation" {
		res := map[string]any{
			"id":             trail.ID,
			"model":          trail.Route,
			"output_text":    "",
			"tool_calls":     []map[string]any{},
			"latency_ms":     trail.Elapsed.Milliseconds(),
			"ttft_ms":        attemptTTFT(trail),
			"estimated_cost": estimatedCost,
			"routing":        routing,
		}
		if currency != nil {
			res["currency"] = *currency
		}
		if json.Valid(c.Body) {
			// Keep the operation-owned native result intact. Decoding to any
			// rounds scores, vector values and large integer metadata to float64.
			res["response"] = json.RawMessage(c.Body)
			res["response_raw"] = string(c.Body)
		}
		if c.Usage != nil {
			res["usage"] = c.Usage
		}
		return res
	}
	res := map[string]any{
		"id":             trail.ID,
		"model":          trail.Route,
		"output_text":    c.OutputText,
		"tool_calls":     toolCallViews(c.ToolCalls),
		"latency_ms":     trail.Elapsed.Milliseconds(),
		"ttft_ms":        attemptTTFT(trail),
		"estimated_cost": estimatedCost,
		"routing":        routing,
	}
	if currency != nil {
		res["currency"] = *currency
	}
	if c.FinishReason != "" {
		res["finish_reason"] = c.FinishReason
	}
	if c.ProviderModel != "" {
		res["provider_model"] = c.ProviderModel
	}
	if c.Refusal != "" {
		res["refusal"] = c.Refusal
	}
	if c.Usage != nil {
		res["usage"] = c.Usage
	}
	if len(toolExecutions) > 0 {
		res["tool_executions"] = toolExecutions
	}
	if in.ResponseFormat != nil && in.ResponseFormat.Type != "text" && c.OutputText != "" {
		decoder := json.NewDecoder(strings.NewReader(c.OutputText))
		decoder.UseNumber()
		var structured any
		if decoder.Decode(&structured) == nil && decoder.Decode(new(any)) == io.EOF {
			res["structured_output"] = structured
		}
	}
	return res
}

func toolCallViews(calls []wire.ToolCall) []map[string]any {
	views := make([]map[string]any, 0, len(calls))
	for _, call := range calls {
		views = append(views, map[string]any{"id": call.ID, "name": call.Name, "arguments": call.Arguments})
	}
	return views
}

func attemptPriority(trail kernel.MemberTrail, targetID string) int {
	for _, a := range trail.Attempts {
		if a.TargetID == targetID {
			return a.Priority
		}
	}
	return 0
}
