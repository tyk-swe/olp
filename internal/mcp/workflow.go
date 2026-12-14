package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/agents/runs"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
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

func (s *Server) Resolve(_ context.Context, authority keyauthority.Authority, release *release.Release, toolsets []string) ([]WorkflowTool, error) {
	if s == nil || s.runtime == nil || authority.ProjectID == nil || release == nil || release.Snapshot() == nil {
		return nil, workflowFailure(errToolsetNotFound)
	}
	var tools []WorkflowTool
	for _, id := range toolsets {
		resolved, failure := s.resolveToolset(authority, release.Snapshot(), id)
		if failure != nil {
			return nil, workflowFailure(failure)
		}
		if len(resolved.drifted) != 0 || len(resolved.invalid) != 0 || len(resolved.missing) != 0 {
			return nil, workflowFailure(errToolDefinitionChanged)
		}
		for _, tool := range resolved.tools {
			if slices.ContainsFunc(tools, func(existing WorkflowTool) bool { return existing.Definition.Alias == tool.Alias }) {
				return nil, &WorkflowError{Status: http.StatusBadRequest, Code: "duplicate_tool_alias", Message: "Selected toolsets must not contain duplicate aliases."}
			}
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
	resolved, failure := s.resolveToolset(call.Authority, call.Release.Snapshot(), call.Tool.ToolsetID)
	if failure != nil {
		return nil, workflowFailure(failure)
	}
	index := slices.IndexFunc(resolved.tools, func(tool routing.MCPToolsetTool) bool { return tool.Alias == call.Tool.Definition.Alias })
	if resolved.revisionID != call.Tool.RevisionID || index < 0 {
		return nil, workflowFailure(errToolDefinitionChanged)
	}
	tool := resolved.tools[index]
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
