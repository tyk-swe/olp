package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/connectors/contracts/interaction"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/guardrails"
)

type relevanceExchange struct {
	Calls   [][]string `json:"calls"`
	Results [][]string `json:"results"`
}

type pruningQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

type pruningRequest struct {
	Model     string                     `json:"model"`
	State     string                     `json:"state"`
	Questions map[string]pruningQuestion `json:"questions"`
}

type pruningResponse struct {
	Answers map[string]struct {
		Type string   `json:"type"`
		Noul *float64 `json:"noul"`
	} `json:"answers"`
}

func (run *Run) prune(ctx context.Context) (*wire.Request, *fault.Error) {
	request := run.Parsed
	engine := run.host.Inspection().Engine
	if engine == nil {
		return request, nil
	}
	return run.pruneWithPolicies(ctx, request, engine.TypeSafePolicies())
}

func (run *Run) pruneWithPolicies(ctx context.Context, request *wire.Request, policies []guardrails.TypeSafePolicy) (*wire.Request, *fault.Error) {
	if len(policies) == 0 {
		return request, nil
	}
	plan, err := protocols.PlanWorkflowPruning(request)
	if err != nil {
		return nil, fault.Guardrail(err)
	}
	candidates := plan.Candidates()
	if len(candidates) == 0 {
		return request, nil
	}
	processed, system, problem := run.pruningInput(ctx, request)
	if problem != nil {
		return nil, problem
	}
	if processed == nil {
		return request, nil
	}
	processedPlan, err := protocols.PlanWorkflowPruning(processed)
	if err != nil {
		return nil, fault.Guardrail(err)
	}
	processedCandidates := processedPlan.Candidates()
	if len(processedCandidates) != len(candidates) {
		return nil, fault.Guardrail(guardrails.ErrSurface)
	}
	surface, err := guardrails.NativeSurface(processed.OIF().Document(), false)
	if err != nil {
		return nil, fault.Guardrail(err)
	}
	var indexes []int
	var eligible []relevanceExchange
	for index, candidate := range candidates {
		if candidate.ContainsCallID(run.recoveryCalls) {
			continue
		}
		var exchange relevanceExchange
		for _, piece := range processedCandidates[index].PieceLocations(request.Family) {
			if piece.Call {
				exchange.Calls = append(exchange.Calls, surface.TextAt(piece.Pointer))
			} else {
				exchange.Results = append(exchange.Results, surface.TextAt(piece.Pointer))
			}
		}
		indexes = append(indexes, index)
		eligible = append(eligible, exchange)
	}
	pruneCtx, cancel := context.WithTimeout(ctx, time.Duration(policies[0].Revision.TimeoutMS)*time.Millisecond)
	defer cancel()
	var selected []int
	for start := 0; start < len(eligible); start += 256 {
		batch, problem := run.typeSafeRelevance(pruneCtx, policies[0], processed, system, eligible[start:min(start+256, len(eligible))])
		if problem != nil {
			return nil, problem
		}
		for _, index := range batch {
			selected = append(selected, indexes[start+index])
		}
	}
	pruned, err := plan.Apply(selected)
	if err != nil {
		return nil, fault.Guardrail(err)
	}
	return run.pruneWithPolicies(ctx, pruned, policies[1:])
}

func (run *Run) pruningInput(ctx context.Context, request *wire.Request) (*wire.Request, []string, *fault.Error) {
	document := request.OIF().Document()
	inspection := run.host.Inspection()
	engine := inspection.Engine
	if interaction.CheckGuardrailCoverage(request.Family, document) != nil && !engine.OnlyTypeSafe() {
		result, err := engine.Unavailable()
		inspection.Record(result.Decisions)
		return nil, nil, fault.Guardrail(err)
	}
	surface, err := guardrails.NativeSurface(document, false)
	if err != nil {
		result, failure := engine.Unavailable()
		inspection.Record(result.Decisions)
		return nil, nil, fault.Guardrail(failure)
	}
	recoveryCalls := run.recoveryCalls
	segments := slices.Clone(surface.Segments)
	for index, segment := range segments {
		if segment.Kind == guardrails.ToolResult && slices.Contains(recoveryCalls, segment.ToolCallID) {
			segments[index].Text = surface.Replacement(index, "[recovered content omitted]")
		}
	}
	document, err = surface.Apply(segments)
	if err != nil {
		return nil, nil, fault.Guardrail(err)
	}
	input, err := inspection.InspectInput(ctx, document, false, recoveryCalls)
	if err != nil {
		return nil, nil, fault.Guardrail(err)
	}
	processed, err := wire.NewRequest(request.Family, request.Route, request.Stream, input.Document)
	if err != nil {
		return nil, nil, fault.Guardrail(err)
	}
	var system []string
	for _, segment := range input.Segments {
		if segment.Role == "system" {
			system = append(system, segment.Text)
		}
	}
	return processed, system, nil
}

func (run *Run) typeSafeRelevance(ctx context.Context, policy guardrails.TypeSafePolicy, request *wire.Request, system []string, candidates []relevanceExchange) ([]int, *fault.Error) {
	route, ok := run.request.Release.Snapshot().FindRoute(policy.Config.Route)
	if !ok || !slices.Contains(route.Operations, "decision") {
		return pruningSurfaceError(policy, guardrails.ErrSurface)
	}
	current, problem := run.host.CheckAuthority(ctx, &route, "")
	if problem != nil {
		return nil, problem
	}
	body, err := buildPruningBody(route.Slug, request, system, candidates)
	if err != nil {
		return nil, fault.Guardrail(err)
	}
	if len(body) > int(run.engine.MaxBodyBytes) && len(candidates) > 1 {
		middle := len(candidates) / 2
		first, problem := run.typeSafeRelevance(ctx, policy, request, system, candidates[:middle])
		if problem != nil {
			return nil, problem
		}
		second, problem := run.typeSafeRelevance(ctx, policy, request, system, candidates[middle:])
		if problem != nil {
			return nil, problem
		}
		for _, index := range second {
			first = append(first, middle+index)
		}
		return first, nil
	}
	raw, problem := run.host.RunDecision(ctx, &route, *current, policy, body)
	if problem != nil || raw == nil {
		return nil, problem
	}
	return parsePruningSelection(raw, len(candidates), policy)
}

func pruningSurfaceError(policy guardrails.TypeSafePolicy, err error) ([]int, *fault.Error) {
	if policy.Revision.OnError == guardrail.FailOpen {
		return nil, nil
	}
	return nil, fault.Guardrail(err)
}

func buildPruningBody(slug string, request *wire.Request, system []string, candidates []relevanceExchange) ([]byte, error) {
	exchanges := make(map[string]relevanceExchange, len(candidates))
	questions := make(map[string]pruningQuestion, len(candidates))
	for index, candidate := range candidates {
		name := protocols.WorkflowExchangeName(index)
		exchanges[name] = candidate
		questions[name] = pruningQuestion{Type: "noul", Instructions: "Is the completed tool exchange " + name + " relevant to the current task?"}
	}
	state, err := json.Marshal(struct {
		Task      string                       `json:"task"`
		System    []string                     `json:"system,omitempty"`
		Exchanges map[string]relevanceExchange `json:"exchanges"`
	}{Task: protocols.WorkflowPruningTask(request, guardrails.MaxContentBytes), System: system, Exchanges: exchanges})
	if err != nil {
		return nil, err
	}
	return json.Marshal(pruningRequest{Model: slug, State: string(state), Questions: questions})
}

func parsePruningSelection(raw []byte, count int, policy guardrails.TypeSafePolicy) ([]int, *fault.Error) {
	var decoded pruningResponse
	if json.Unmarshal(raw, &decoded) != nil || len(decoded.Answers) != count {
		return pruningSurfaceError(policy, guardrails.ErrSurface)
	}
	var drop []int
	for index := range count {
		answer, exists := decoded.Answers[protocols.WorkflowExchangeName(index)]
		if !exists || answer.Type != "noul" || answer.Noul == nil || *answer.Noul < 0 || *answer.Noul > 1 {
			return pruningSurfaceError(policy, guardrails.ErrSurface)
		}
		if *answer.Noul < 0.2 {
			drop = append(drop, index)
		}
	}
	return drop, nil
}
