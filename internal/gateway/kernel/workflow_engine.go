package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/platform/panics"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type workflowRunStore interface {
	Start(context.Context, keyauthority.Authority, string, string) (string, error)
	Prepare(context.Context, keyauthority.Authority, debits.Intent, int, []limits.Owner) (debits.State, error)
	Pause(context.Context, keyauthority.Authority, runs.WorkflowApprovalRequest, int) (string, error)
	Continue(context.Context, keyauthority.Authority, string, json.RawMessage, map[string]json.RawMessage, int) (runs.WorkflowContinuation, error)
}

type workflowTool = mcp.WorkflowTool

const workflowRecoveryToolName = "olp_recover_context"

type workflowToolRunner interface {
	Resolve(context.Context, keyauthority.Authority, *release.Release, []string) ([]workflowTool, error)
	AuthorizeWorkflowTool(keyauthority.Authority, workflowTool) error
	Call(context.Context, keyauthority.Authority, *release.Release, workflowTool, string, int, string, json.RawMessage) (json.RawMessage, error)
	CallApproved(context.Context, keyauthority.Authority, *release.Release, workflowTool, string, int, string, json.RawMessage, runs.WorkflowApproval) (json.RawMessage, error)
}

type workflowEngineState struct {
	MaxBodyBytes     int64
	MaxEventBytes    int64
	MaxResponseBytes int64
	Runs             workflowRunStore
	Tools            workflowToolRunner
	Debits           *debits.Session
	SettleWorkflow   func(context.Context, *usage.Event, int) ([]limits.Snapshot, error)
	Admission        *quota.Admission
	Log              *slog.Logger
	Now              func() time.Time
}

type workflowCall struct {
	workflowToolCost rates.Cost
	PriorCost        rates.Cost
	UnknownCost      bool
	StartedAt        time.Time
	RunID            string
	Token            string
	Tools            []workflowTool
	Ordinal          int
	Calls            int
	FinalFrames      []byte
	ResponseItems    []workflowResponseMCPItem
	ResponseMCP      bool
	Transcript       json.RawMessage
	Resume           *ResumeState
	ResumeStart      int
	Approvals        []runs.WorkflowApproval
}

type workflowStepOutcomeResult struct {
	Completion *wire.Completion
	Approval   *Pause
	Err        *fault.Error
	Committed  bool
	Cancelled  bool
}

func workflowBounds(route, key *limits.WorkflowBounds, request *wire.Request) (limits.WorkflowBounds, limits.WorkflowBounds, *wire.Request, *fault.Error) {
	raw := request.Field("olp_run_limits")
	caller, ok := limits.ParseWorkflowBounds(raw)
	if !ok {
		return limits.WorkflowBounds{}, limits.WorkflowBounds{}, nil, fault.InvalidRequest("invalid_run_limits", "Use valid workflow run limits.", nil)
	}
	resolved := limits.ResolveWorkflowBounds(nil, route, key, &caller)
	if len(raw) == 0 {
		return resolved, caller, request, nil
	}
	stripped, err := request.WithResourceBindings(oif.Change{Pointer: oif.Pointer("", "olp_run_limits"), Remove: true, Reason: "gateway workflow bounds"})
	if err != nil {
		return limits.WorkflowBounds{}, limits.WorkflowBounds{}, nil, fault.InvalidRequest("invalid_run_limits", "The workflow limits could not be processed.", nil)
	}
	return resolved, caller, stripped, nil
}

func (e *workflowEngineState) Prepare(ctx context.Context, s *Server, x *Call, token string) *fault.Error {
	parsed := x.generation.parsed
	switch refusal := mcp.WorkflowRequestRefusal(parsed); refusal {
	case "tool_execution_unsupported":
		return fault.InvalidRequest("tool_execution_unsupported", "Gateway tool execution is unavailable on this surface.", nil)
	case "tool_execution_choices_unsupported":
		return fault.InvalidRequest(refusal, "Gateway tool execution requires a single choice.", nil)
	}
	tools, err := e.Tools.Resolve(ctx, x.authority, x.request.release, x.generation.toolsets)
	if err != nil {
		return workflowError(err)
	}
	if x.guard.engine.HasCompression() {
		zero := "0"
		tools = append(tools, workflowTool{Definition: routing.MCPToolsetTool{
			Alias: workflowRecoveryToolName, Name: workflowRecoveryToolName, Classification: "read_only", UnitPrice: &zero,
			Description: "Recover the original content of a compressed input using the recovery id shown beside it.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":0}},"required":["id"],"additionalProperties":false}`),
		}})
	}
	if len(tools) == 0 {
		for _, field := range []string{"tools", "tool_choice", "parallel_tool_calls", "toolConfig"} {
			if len(parsed.Field(field)) == 0 {
				continue
			}
			next, err := parsed.WithResourceBindings(oif.Change{Pointer: oif.Pointer("", field), Remove: true, Reason: "empty gateway toolset selection"})
			if err != nil {
				return fault.InvalidRequest("invalid_request", "The route tools could not be removed from the request.", nil)
			}
			parsed = next
		}
		x.generation.parsed = parsed
		x.workflow = &workflowCall{Token: token, Tools: tools, Transcript: parsed.Field(x.family.WorkflowTranscriptField())}
		return nil
	}
	raw, err := workflowDefinitions(x.family, tools)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The route tools could not be prepared.")
	}
	updated, err := parsed.WithField("tools", raw)
	if err != nil {
		return fault.InvalidRequest("invalid_request", "The route tools could not be added to the request.", nil)
	}
	x.generation.parsed = updated
	wf := &workflowCall{Token: token, Tools: tools, Transcript: updated.Field(x.family.WorkflowTranscriptField()), ResponseMCP: x.family == wire.Responses && x.named().ResponsesMCPItems}
	if wf.ResponseMCP {
		wf.ResponseItems = responseMCPListings(x.generation.toolsets, tools)
	}
	x.workflow = wf
	return nil
}

func workflowDefinitions(family wire.Format, tools []workflowTool) (json.RawMessage, error) {
	if family == wire.Responses {
		return json.Marshal(slices.Collect(func(yield func(responseAdvertisedTool) bool) {
			for _, tool := range tools {
				if !yield(responseAdvertisedTool{Type: "function", Name: tool.Definition.Alias, Description: tool.Definition.Description, Parameters: tool.Definition.InputSchema}) {
					return
				}
			}
		}))
	}
	if family == wire.Chat {
		advertised := make([]advertisedTool, len(tools))
		for i, tool := range tools {
			advertised[i] = advertisedTool{Type: "function", Function: advertisedFunction{Name: tool.Definition.Alias, Description: tool.Definition.Description, Parameters: tool.Definition.InputSchema}}
		}
		return json.Marshal(advertised)
	}
	definitions := make([]protocols.Tool, len(tools))
	for i, tool := range tools {
		definitions[i] = protocols.Tool{Name: tool.Definition.Alias, Description: tool.Definition.Description, Schema: tool.Definition.InputSchema}
	}
	return protocols.WorkflowDefinitions(family, definitions)
}

func (e *workflowEngineState) MonitorAuthority(ctx context.Context, check func(context.Context) *fault.Error) (context.Context, func() *fault.Error) {
	callCtx, cancel := context.WithCancel(ctx)
	result := make(chan *fault.Error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer panics.Recover(e.Log, "workflow authority monitor", func(error) {
			result <- fault.ServerError(http.StatusInternalServerError, "internal_error", "The workflow tool authority could not be checked.")
			cancel()
		})
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-callCtx.Done():
				return
			case <-ticker.C:
				checkCtx, stopCheck := context.WithTimeout(callCtx, time.Second)
				err := check(checkCtx)
				stopCheck()
				if err != nil {
					result <- err
					cancel()
					return
				}
			}
		}
	}()
	return callCtx, func() *fault.Error {
		cancel()
		<-done
		select {
		case err := <-result:
			return err
		default:
			return nil
		}
	}
}

func workflowError(err error) *fault.Error {
	var failure *mcp.WorkflowError
	if errors.As(err, &failure) {
		return &fault.Error{Status: failure.Status, Type: "invalid_request_error", Code: failure.Code, Message: failure.Message}
	}
	return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The workflow tool service is unavailable.")
}

func workflowSelectToolsets(allowed []string, request *wire.Request) ([]string, *wire.Request, *fault.Error) {
	raw := request.Field("olp_toolsets")
	selected, err := mcp.SelectWorkflowToolsets(allowed, raw)
	if errors.Is(err, mcp.ErrWorkflowToolsetsInvalid) {
		return nil, nil, fault.InvalidRequest("invalid_toolsets", "Use an array of toolset IDs.", nil)
	}
	if err != nil {
		return nil, nil, fault.InvalidRequest("toolset_not_permitted", "The request can only select distinct toolsets allowed by the route.", nil)
	}
	if len(raw) == 0 {
		return selected, request, nil
	}
	stripped, err := request.WithResourceBindings(oif.Change{Pointer: oif.Pointer("", "olp_toolsets"), Remove: true, Reason: "gateway toolset selection"})
	if err != nil {
		return nil, nil, fault.InvalidRequest("invalid_toolsets", "The request toolsets could not be processed.", nil)
	}
	return selected, stripped, nil
}
