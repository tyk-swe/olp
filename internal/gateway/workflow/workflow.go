package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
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

type RunStore interface {
	Start(context.Context, keyauthority.Authority, string, string) (string, error)
	Prepare(context.Context, keyauthority.Authority, debits.Intent, int, []limits.Owner) (debits.State, error)
	Pause(context.Context, keyauthority.Authority, runs.WorkflowApprovalRequest, int) (string, error)
	Continue(context.Context, keyauthority.Authority, string, json.RawMessage, map[string]json.RawMessage, int) (runs.WorkflowContinuation, error)
}

type Tool = mcp.WorkflowTool

const RecoveryToolName = "olp_recover_context"

type ToolRunner interface {
	Resolve(context.Context, keyauthority.Authority, *release.Release, []string) ([]Tool, error)
	AuthorizeWorkflowTool(keyauthority.Authority, Tool) error
	Call(context.Context, keyauthority.Authority, *release.Release, Tool, string, int, string, json.RawMessage) (json.RawMessage, error)
	CallApproved(context.Context, keyauthority.Authority, *release.Release, Tool, string, int, string, json.RawMessage, runs.WorkflowApproval) (json.RawMessage, error)
}

type Engine struct {
	MaxBodyBytes     int64
	MaxEventBytes    int64
	MaxResponseBytes int64
	Runs             RunStore
	Tools            ToolRunner
	Debits           *debits.Session
	SettleWorkflow   func(context.Context, *usage.Event, int) ([]limits.Snapshot, error)
	Admission        *quota.Admission
	Log              *slog.Logger
	Now              func() time.Time
}

type Call struct {
	ToolCost      rates.Cost
	PriorCost     rates.Cost
	UnknownCost   bool
	StartedAt     time.Time
	RunID         string
	Token         string
	Tools         []Tool
	Ordinal       int
	Calls         int
	FinalFrames   []byte
	ResponseItems []ResponseMCPItem
	ResponseMCP   bool
	Transcript    json.RawMessage
	Resume        *ResumeState
	ResumeStart   int
	Approvals     []runs.WorkflowApproval
}

type StepOutcome struct {
	Completion *wire.Completion
	Approval   *Pause
	Err        *fault.Error
	Committed  bool
	Cancelled  bool
}

type Host interface {
	Workflow() *Call
	SetWorkflow(*Call)
	Family() wire.Format
	Parsed() *wire.Request
	SetParsed(*wire.Request)
	SetEmit(func([]byte) error)
	Release() *release.Release
	Snapshot() *routing.View
	Route() *routing.Route
	Named() *routing.Route
	Authority() keyauthority.Authority
	Attribution() map[string]string
	Toolsets() []string
	RunLimits() limits.WorkflowBounds
	SetRunLimits(limits.WorkflowBounds)
	CallerRunLimits() limits.WorkflowBounds
	UpdateDeadline(time.Time)
	AccountingID() string
	StartedAt() time.Time
	SettledCost() rates.Cost
	ModelCostKnown() bool
	HasUncertainFacts() bool
	ResponseMCPContractCertified() bool
	CostBoundaries(keyauthority.Authority) keyauthority.CostBoundaries
	GuardrailEngine() *guardrails.Engine
	RecordGuardrailDecisions([]guardrailpolicy.Evidence)
	InspectGuardrailInput(context.Context, oif.Document, bool) (oif.Document, []guardrails.Segment, error)
	GuardrailError(error) *fault.Error
	RecoverySegments() []guardrails.Segment
	RecoveryCalls() []string
	AddRecoveryCall(string)
	SetRecoveryCalls([]string)
	Authorize(context.Context, *routing.Route, string) (*keyauthority.Authority, *fault.Error)
	ExecuteModelStep(context.Context, *wire.Request, keyauthority.Authority) StepOutcome
	RunPruningDecision(context.Context, *routing.Route, keyauthority.Authority, guardrails.TypeSafePolicy, []byte) ([]byte, *fault.Error)
}

func Bounds(route, key *limits.WorkflowBounds, request *wire.Request) (limits.WorkflowBounds, limits.WorkflowBounds, *wire.Request, *fault.Error) {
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

func (e *Engine) Prepare(ctx context.Context, host Host, token string) *fault.Error {
	parsed := host.Parsed()
	switch refusal := mcp.WorkflowRequestRefusal(parsed); refusal {
	case "tool_execution_unsupported":
		return fault.InvalidRequest("tool_execution_unsupported", "Gateway tool execution is unavailable on this surface.", nil)
	case "tool_execution_choices_unsupported":
		return fault.InvalidRequest(refusal, "Gateway tool execution requires a single choice.", nil)
	}
	tools, err := e.Tools.Resolve(ctx, host.Authority(), host.Release(), host.Toolsets())
	if err != nil {
		return Error(err)
	}
	if host.GuardrailEngine().HasCompression() {
		zero := "0"
		tools = append(tools, Tool{Definition: routing.MCPToolsetTool{
			Alias: RecoveryToolName, Name: RecoveryToolName, Classification: "read_only", UnitPrice: &zero,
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
		host.SetParsed(parsed)
		host.SetWorkflow(&Call{Token: token, Tools: tools, Transcript: parsed.Field(host.Family().WorkflowTranscriptField())})
		return nil
	}
	raw, err := Definitions(host.Family(), tools)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The route tools could not be prepared.")
	}
	updated, err := parsed.WithField("tools", raw)
	if err != nil {
		return fault.InvalidRequest("invalid_request", "The route tools could not be added to the request.", nil)
	}
	host.SetParsed(updated)
	wf := &Call{Token: token, Tools: tools, Transcript: updated.Field(host.Family().WorkflowTranscriptField()), ResponseMCP: host.Family() == wire.Responses && host.Named().ResponsesMCPItems}
	if wf.ResponseMCP {
		wf.ResponseItems = responseMCPListings(host.Toolsets(), tools)
	}
	host.SetWorkflow(wf)
	return nil
}

func Definitions(family wire.Format, tools []Tool) (json.RawMessage, error) {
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

func (e *Engine) MonitorAuthority(ctx context.Context, check func(context.Context) *fault.Error) (context.Context, func() *fault.Error) {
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

func Error(err error) *fault.Error {
	var failure *mcp.WorkflowError
	if errors.As(err, &failure) {
		return &fault.Error{Status: failure.Status, Type: "invalid_request_error", Code: failure.Code, Message: failure.Message}
	}
	return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The workflow tool service is unavailable.")
}

func SelectToolsets(allowed []string, request *wire.Request) ([]string, *wire.Request, *fault.Error) {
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
