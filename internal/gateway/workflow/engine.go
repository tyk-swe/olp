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
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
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
	Start(context.Context, authority.Authority, string, string) (string, error)
	Prepare(context.Context, authority.Authority, debits.Intent, int, []limits.Owner) (debits.State, error)
	Pause(context.Context, authority.Authority, runs.WorkflowApprovalRequest, int) (string, error)
	Continue(context.Context, authority.Authority, string, json.RawMessage, map[string]json.RawMessage, int) (runs.WorkflowContinuation, error)
}

type Tool = mcp.WorkflowTool

const RecoveryToolName = "olp_recover_context"

type ToolRunner interface {
	Resolve(context.Context, authority.Authority, *release.Release, []string) ([]Tool, error)
	AuthorizeWorkflowTool(authority.Authority, Tool) error
	Call(context.Context, authority.Authority, *release.Release, Tool, string, int, string, json.RawMessage) (json.RawMessage, error)
	CallApproved(context.Context, authority.Authority, *release.Release, Tool, string, int, string, json.RawMessage, runs.WorkflowApproval) (json.RawMessage, error)
}

type Services struct {
	Runs  RunStore
	Tools ToolRunner
}

type Ledger struct {
	*debits.Session
	SettleWorkflow func(context.Context, *usage.Event, int) ([]limits.Snapshot, error)
}

type Engine struct {
	Services
	exposures        exposures
	MaxBodyBytes     int64
	MaxEventBytes    int64
	MaxResponseBytes int64
	Ledger           *Ledger
	Admission        *quota.Admission
	Log              *slog.Logger
	Now              func() time.Time
}

func (e *Engine) Ready() bool {
	return e != nil && e.Runs != nil && e.Tools != nil && e.Ledger != nil && e.Ledger.Session != nil
}

type State struct {
	workflowToolCost rates.Cost
	PriorCost        rates.Cost
	UnknownCost      bool
	StartedAt        time.Time
	RunID            string
	Token            string
	Tools            []Tool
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

type Outcome struct {
	Completion *wire.Completion
	Approval   *Pause
	Err        *fault.Error
	Committed  bool
	Cancelled  bool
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

func (e *Engine) Prepare(ctx context.Context, x *Request, guards *guardrails.Engine, token string) *fault.Error {
	parsed := x.Parsed
	switch refusal := mcp.WorkflowRequestRefusal(parsed); refusal {
	case "tool_execution_unsupported":
		return fault.InvalidRequest("tool_execution_unsupported", "Gateway tool execution is unavailable on this surface.", nil)
	case "tool_execution_choices_unsupported":
		return fault.InvalidRequest(refusal, "Gateway tool execution requires a single choice.", nil)
	}
	tools, err := e.Tools.Resolve(ctx, x.Authority, x.Release, x.Toolsets)
	if err != nil {
		return ToolError(err)
	}
	if guards.HasCompression() {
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
		x.Parsed = parsed
		x.State = &State{Token: token, Tools: tools, Transcript: parsed.Field(x.Family.WorkflowTranscriptField())}
		return nil
	}
	raw, err := workflowDefinitions(x.Family, tools)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The route tools could not be prepared.")
	}
	updated, err := parsed.WithField("tools", raw)
	if err != nil {
		return fault.InvalidRequest("invalid_request", "The route tools could not be added to the request.", nil)
	}
	x.Parsed = updated
	wf := &State{Token: token, Tools: tools, Transcript: updated.Field(x.Family.WorkflowTranscriptField()), ResponseMCP: x.Family == wire.Responses && x.Named.ResponsesMCPItems}
	if wf.ResponseMCP {
		wf.ResponseItems = responseMCPListings(x.Toolsets, tools)
	}
	x.State = wf
	return nil
}

func workflowDefinitions(family wire.Format, tools []Tool) (json.RawMessage, error) {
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

func (e *Engine) monitorLoop(ctx context.Context, label string, interval time.Duration, start <-chan struct{}, ignoreCancel bool, panicFault *fault.Error, tick func(context.Context) *fault.Error, final func(context.Context) *fault.Error) (context.Context, func() *fault.Error) {
	callCtx, cancel := context.WithCancel(ctx)
	result := make(chan *fault.Error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer panics.Recover(e.Log, label, func(error) {
			result <- panicFault
			cancel()
		})
		if start != nil {
			select {
			case <-callCtx.Done():
				return
			case <-start:
			}
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-callCtx.Done():
				return
			case <-ticker.C:
				checkCtx, stop := context.WithTimeout(callCtx, time.Second)
				err := tick(checkCtx)
				stop()
				if err != nil {
					if ignoreCancel && callCtx.Err() != nil {
						return
					}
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
		}
		if final != nil {
			return final(ctx)
		}
		return nil
	}
}

func (e *Engine) MonitorAuthority(ctx context.Context, check func(context.Context) *fault.Error) (context.Context, func() *fault.Error) {
	return e.monitorLoop(
		ctx,
		"workflow authority monitor",
		4*time.Second,
		nil,
		false,
		fault.ServerError(http.StatusInternalServerError, "internal_error", "The workflow tool authority could not be checked."),
		check,
		nil,
	)
}

func (e *Engine) MonitorModelLease(ctx context.Context, debit *Debit) (context.Context, func() *fault.Error) {
	if debit == nil {
		return ctx, func() *fault.Error { return nil }
	}
	lost := fault.ServerError(http.StatusServiceUnavailable, "workflow_owner_lost", "The workflow step owner could not be verified.")
	renew := func(checkCtx context.Context) *fault.Error {
		if err := e.Ledger.RenewWorkflowModelLease(checkCtx, debit.id, debit.claim); err != nil {
			return lost
		}
		return nil
	}
	return e.monitorLoop(ctx, "workflow model lease renewal", debits.WorkflowModelLeaseDuration/3, debit.leaseStarted, true, lost, renew, func(parent context.Context) *fault.Error {
		select {
		case <-debit.leaseStarted:
			checkCtx, stop := context.WithTimeout(context.WithoutCancel(parent), time.Second)
			defer stop()
			return renew(checkCtx)
		default:
			return nil
		}
	})
}

func ToolError(err error) *fault.Error {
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

func StartRun(ctx context.Context, runs RunStore, state *State, authority authority.Authority, named *routing.Route) *fault.Error {
	if state == nil || state.RunID != "" {
		return nil
	}
	runID, err := runs.Start(ctx, authority, named.ID, named.RevisionID)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The workflow run could not be reserved.")
	}
	state.RunID = runID
	return nil
}
