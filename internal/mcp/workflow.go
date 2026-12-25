package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type WorkflowTool struct {
	ToolsetID  string
	RevisionID string
	Definition routing.MCPToolsetTool
}

type WorkflowError struct {
	Status  int
	Code    string
	Message string
}

func (e *WorkflowError) Error() string { return e.Message }

func workflowFailure(failure *apiError) error {
	return &WorkflowError{Status: failure.status, Code: failure.code, Message: failure.msg}
}

func workflowRequestRefusal(request *wire.Request) *WorkflowError {
	if request == nil {
		return nil
	}
	if request.Family != wire.Chat && request.Family != wire.Responses && request.Family != wire.Anthropic && request.Family.Surface() != "gemini" {
		return &WorkflowError{http.StatusBadRequest, "tool_execution_unsupported", "Gateway tool execution is unavailable on this surface."}
	}
	multiple := &WorkflowError{http.StatusBadRequest, "tool_execution_choices_unsupported", "Gateway tool execution requires a single choice."}
	root := request.OIF().Document().Root()
	if n, present := root.Lookup("n"); request.Family == wire.Chat && present && !wire.IsOne(n.Raw()) {
		return multiple
	}
	if request.Family.Surface() != "gemini" {
		return nil
	}
	for _, field := range []string{"generationConfig", "generation_config"} {
		config := wire.Field(root, field)
		if !wire.Present(config) {
			continue
		}
		if config.Kind() != oif.Object {
			return multiple
		}
		for _, name := range []string{"candidateCount", "candidate_count"} {
			value := wire.Field(config, name)
			if wire.Present(value) && !wire.IsOne(value.Raw()) {
				return multiple
			}
		}
	}
	return nil
}

type WorkflowControls struct {
	Bounds   limits.WorkflowBounds
	Caller   limits.WorkflowBounds
	Toolsets []string
}

func PrepareWorkflow(route *routing.Route, key *limits.WorkflowBounds, request *wire.Request) (*WorkflowControls, *wire.Request, *WorkflowError) {
	var rawLimits, rawTools json.RawMessage
	if request != nil {
		rawLimits, rawTools = request.Field("olp_run_limits"), request.Field("olp_toolsets")
	}
	clean, err := stripWorkflowControls(request, len(rawLimits) > 0, len(rawTools) > 0)
	if err != nil {
		return nil, nil, &WorkflowError{http.StatusBadRequest, "invalid_request", "The workflow controls could not be processed."}
	}
	caller, valid := limits.ParseWorkflowBounds(rawLimits)
	if !valid {
		return nil, clean, &WorkflowError{http.StatusBadRequest, "invalid_run_limits", "Use valid workflow run limits."}
	}
	selected, failure := selectWorkflowToolsets(route.Toolsets, rawTools)
	if failure == nil {
		failure = workflowRequestRefusal(clean)
	}
	return &WorkflowControls{
		Bounds: limits.ResolveWorkflowBounds(nil, route.RunLimits, key, &caller),
		Caller: caller, Toolsets: selected,
	}, clean, failure
}

func stripWorkflowControls(request *wire.Request, hasLimits, hasTools bool) (*wire.Request, error) {
	if !hasLimits && !hasTools {
		return request, nil
	}
	bounds := oif.Change{Pointer: oif.Pointer("", "olp_run_limits"), Remove: true, Reason: "gateway workflow bounds"}
	tools := oif.Change{Pointer: oif.Pointer("", "olp_toolsets"), Remove: true, Reason: "gateway toolset selection"}
	switch {
	case hasLimits && hasTools:
		return request.WithResourceBindings(bounds, tools)
	case hasLimits:
		return request.WithResourceBindings(bounds)
	default:
		return request.WithResourceBindings(tools)
	}
}

func (c *WorkflowControls) CapTimeout(timeout time.Duration) time.Duration {
	var duration *int64
	if c != nil {
		duration = c.Bounds.MaxDurationSeconds
	}
	return min(timeout, time.Duration(limits.MinWorkflowInteger(120, duration))*time.Second)
}

func selectWorkflowToolsets(allowed []string, raw json.RawMessage) ([]string, *WorkflowError) {
	if len(raw) == 0 {
		return slices.Clone(allowed), nil
	}
	var selected []string
	if err := json.Unmarshal(raw, &selected); err != nil || selected == nil {
		return nil, &WorkflowError{http.StatusBadRequest, "invalid_toolsets", "Use an array of toolset IDs."}
	}
	for i, id := range selected {
		if !slices.Contains(allowed, id) || slices.Index(selected, id) != i {
			return nil, &WorkflowError{http.StatusBadRequest, "toolset_not_permitted", "The request can only select distinct toolsets allowed by the route."}
		}
	}
	return selected, nil
}

type WorkflowBudget struct {
	Limit string
	Spent rates.Cost
}

type MetadataProvider interface {
	Metadata(model string) (routing.ModelMetadata, bool)
}

func (b WorkflowBudget) CheckModel(provider MetadataProvider, model string, price *rates.RoutingPrice, discount *rates.RoutingDiscount, generation *routing.TokenDemand) *WorkflowError {
	if price == nil {
		return unboundedWorkflowCost()
	}
	metadata, valid := provider.Metadata(model)
	if !valid || metadata.Validate() != nil || metadata.ContextLength == nil {
		return unboundedWorkflowCost()
	}
	output := metadata.MaxOutputTokens
	if generation != nil {
		output = generation.MaxOutputTokens
	}
	if output == nil {
		return unboundedWorkflowCost()
	}
	bound, priced := price.WorkflowModelCostBound(*metadata.ContextLength, *output, discount)
	if !priced {
		return unboundedWorkflowCost()
	}
	return b.CheckCost(bound)
}

func (b WorkflowBudget) CheckCost(next rates.Cost) *WorkflowError {
	limit, ok := rates.ParseCost(b.Limit)
	if !ok {
		return unboundedWorkflowCost()
	}
	if b.Spent.Add(next).Cmp(limit) > 0 {
		return &WorkflowError{http.StatusBadRequest, "run_cost_limit", "The next workflow step exceeds the run cost limit."}
	}
	return nil
}

func unboundedWorkflowCost() *WorkflowError {
	return &WorkflowError{http.StatusBadRequest, "run_cost_unbounded", "The workflow step cannot be bounded under the run cost limit."}
}

func (s *Server) Resolve(_ context.Context, authority keyauthority.Authority, release *release.Release, toolsets []string) ([]WorkflowTool, error) {
	if s == nil || s.runtime == nil || authority.ProjectID == nil || release == nil || release.Snapshot() == nil {
		return nil, workflowFailure(errToolsetNotFound)
	}
	var tools []WorkflowTool
	seen := map[string]struct{}{}
	for _, id := range toolsets {
		resolved, failure := s.resolveToolset(authority, release.Snapshot(), id)
		if failure != nil {
			return nil, workflowFailure(failure)
		}
		if len(resolved.drifted) != 0 || len(resolved.invalid) != 0 || len(resolved.missing) != 0 {
			return nil, workflowFailure(errToolDefinitionChanged)
		}
		for _, tool := range resolved.tools {
			if _, duplicate := seen[tool.Alias]; duplicate {
				return nil, &WorkflowError{Status: http.StatusBadRequest, Code: "duplicate_tool_alias", Message: "Selected toolsets must not contain duplicate aliases."}
			}
			seen[tool.Alias] = struct{}{}
			tools = append(tools, WorkflowTool{ToolsetID: id, RevisionID: resolved.revisionID, Definition: tool})
		}
	}
	return tools, nil
}

func (s *Server) AuthorizeWorkflowTool(authority keyauthority.Authority, tool WorkflowTool) error {
	if s == nil || s.runtime == nil {
		return workflowFailure(fail(http.StatusServiceUnavailable, "authority_unavailable", "api_error", "Key authority is unavailable; retry shortly."))
	}
	if authority.ProjectID == nil {
		return workflowFailure(errPermissionDenied)
	}
	failure := s.executor.currentToolAuthority(CallRequest{Authority: authority, ToolsetID: tool.ToolsetID, ToolsetRevisionID: tool.RevisionID, Tool: tool.Definition})
	if failure != nil {
		return workflowFailure(apiFailure(failure))
	}
	return nil
}

type WorkflowCall struct {
	Authority keyauthority.Authority
	Release   *release.Release
	Tool      WorkflowTool
	RunID     string
	Ordinal   int
	CallID    string
	Arguments json.RawMessage
	Approval  *runs.WorkflowApproval
}

func (s *Server) Call(ctx context.Context, call WorkflowCall) (json.RawMessage, error) {
	if s == nil || s.runtime == nil || !s.executor.available() || call.Authority.ProjectID == nil || call.Release == nil || call.Release.Snapshot() == nil {
		return nil, workflowFailure(errLedger)
	}
	snapshot := call.Release.Snapshot()
	resolved, failure := s.resolveToolsetSummary(call.Authority, snapshot, call.Tool.ToolsetID)
	if failure != nil {
		return nil, workflowFailure(failure)
	}
	if resolved.revisionID != call.Tool.RevisionID {
		return nil, workflowFailure(errToolDefinitionChanged)
	}
	tool, status, ok := snapshot.MCPToolsetLookup(resolved.revisionID, call.Tool.Definition.Alias)
	if !ok || status != routing.MCPToolsetLookupFound {
		return nil, workflowFailure(errToolDefinitionChanged)
	}
	if tool.Classification != "read_only" && call.Approval == nil {
		return nil, &WorkflowError{Status: http.StatusForbidden, Code: "tool_approval_required", Message: "This tool requires approval before it can be called."}
	}
	if len(call.Arguments) > maxCallBodyBytes || tool.ValidateArguments(call.Arguments) != nil {
		return nil, &WorkflowError{Status: http.StatusBadRequest, Code: "invalid_tool_arguments", Message: "The model supplied arguments that do not match the tool schema."}
	}
	result := s.executor.Execute(ctx, CallRequest{
		Authority: call.Authority, Approval: call.Approval, ToolsetID: resolved.id, ToolsetRevisionID: resolved.revisionID, Tool: tool, Arguments: call.Arguments,
		ReleaseID: releaseIDFor(call.Release, call.Release.Snapshot()), Release: call.Release, Policies: call.Release.Snapshot(),
		RunID: call.RunID, Ordinal: call.Ordinal, CallID: call.CallID,
	})
	switch outcome := result.Outcome.(type) {
	case Refused:
		return nil, workflowFailure(apiFailure(outcome.Failure))
	case Blocked:
		return nil, workflowFailure(apiFailure(outcome.Failure))
	case UpstreamFailed:
		message := "The upstream MCP server returned an error."
		if outcome.Error != nil && outcome.Error.Message != "" {
			message = outcome.Error.Message
		}
		return nil, &WorkflowError{Status: http.StatusBadGateway, Code: "upstream_error", Message: message}
	case Uncertain:
		return nil, &WorkflowError{Status: http.StatusBadGateway, Code: "tool_outcome_unknown", Message: outcome.Message}
	case ReplayUnavailable:
		return nil, &WorkflowError{Status: http.StatusConflict, Code: "tool_outcome_unknown", Message: "The prior tool result is unavailable."}
	case Replayed:
		return json.Marshal(outcome.Result)
	case Completed:
		return json.Marshal(outcome.Result)
	default:
		return nil, workflowFailure(errLedger)
	}
}
