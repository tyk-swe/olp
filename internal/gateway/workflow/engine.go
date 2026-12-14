package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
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

const recoveryToolName = "olp_recover_context"

type ToolRunner interface {
	mcp.WorkflowResolver
	AuthorizeWorkflowTool(authority.Authority, Tool) error
	Call(context.Context, mcp.WorkflowCall) (json.RawMessage, error)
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

type Run struct {
	engine           *Engine
	host             Host
	request          Request
	Parsed           *wire.Request
	bounds           limits.WorkflowBounds
	toolCost         rates.Cost
	priorCost        rates.Cost
	unknownCost      bool
	startedAt        time.Time
	id               string
	Token            string
	tools            []Tool
	recoverySegments []guardrails.Segment
	recoveryCalls    []string
	ordinal          int
	calls            int
	FinalFrames      []byte
	responseItems    []responseMCPItem
	responseMCP      bool
	transcript       json.RawMessage
	resume           *resumeState
	resumeStart      int
	approvals        []runs.WorkflowApproval
}

type Outcome struct {
	Completion *wire.Completion
	Approval   *Pause
	Err        *fault.Error
	Committed  bool
	Cancelled  bool
}

type Controls struct {
	bounds   limits.WorkflowBounds
	caller   limits.WorkflowBounds
	toolsets []string
}

func ParseControls(route *routing.Route, key *limits.WorkflowBounds, parsed *wire.Request) (*Controls, *wire.Request, *fault.Error) {
	raw := parsed.Field("olp_run_limits")
	caller, ok := limits.ParseWorkflowBounds(raw)
	if !ok {
		return nil, parsed, fault.InvalidRequest("invalid_run_limits", "Use valid workflow run limits.", nil)
	}
	bounds := limits.ResolveWorkflowBounds(nil, route.RunLimits, key, &caller)
	bounded := parsed
	if len(raw) != 0 {
		stripped, err := parsed.WithResourceBindings(oif.Change{Pointer: oif.Pointer("", "olp_run_limits"), Remove: true, Reason: "gateway workflow bounds"})
		if err != nil {
			return nil, parsed, fault.InvalidRequest("invalid_run_limits", "The workflow limits could not be processed.", nil)
		}
		bounded = stripped
	}
	toolsets, stripped, failure := selectToolsets(route.Toolsets, bounded)
	if failure != nil {
		return nil, bounded, failure
	}
	return &Controls{bounds: bounds, caller: caller, toolsets: toolsets}, stripped, nil
}

func (c *Controls) CapTimeout(timeout time.Duration) time.Duration {
	var duration *int64
	if c != nil {
		duration = c.bounds.MaxDurationSeconds
	}
	return min(timeout, time.Duration(limits.MinWorkflowInteger(120, duration))*time.Second)
}

func (e *Engine) Prepare(ctx context.Context, host Host, request Request) (*Run, *fault.Error) {
	run := &Run{
		engine: e, host: host, request: request, Token: request.Token,
		Parsed: request.Parsed, bounds: request.Controls.bounds, startedAt: request.StartedAt,
	}
	if failure := run.resolve(ctx); failure != nil {
		return nil, failure
	}
	run.transcript = run.Parsed.Field(request.Family.WorkflowTranscriptField())
	return run, run.prepareResume(ctx)
}

func (run *Run) resolve(ctx context.Context) *fault.Error {
	x := &run.request
	parsed := x.Parsed
	switch refusal := mcp.WorkflowRequestRefusal(parsed); refusal {
	case "tool_execution_unsupported":
		return fault.InvalidRequest("tool_execution_unsupported", "Gateway tool execution is unavailable on this surface.", nil)
	case "tool_execution_choices_unsupported":
		return fault.InvalidRequest(refusal, "Gateway tool execution requires a single choice.", nil)
	}
	tools, err := run.engine.Tools.Resolve(ctx, x.Authority, x.Release, x.Controls.toolsets)
	if err != nil {
		return toolError(err)
	}
	if run.host.Inspection().Engine.HasCompression() {
		zero := "0"
		tools = append(tools, Tool{Definition: routing.MCPToolsetTool{
			Alias: recoveryToolName, Name: recoveryToolName, Classification: "read_only", UnitPrice: &zero,
			Description: "Recover the original content of a compressed input using the recovery id shown beside it.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":0}},"required":["id"],"additionalProperties":false}`),
		}})
	}
	run.tools = tools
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
		run.Parsed = parsed
		return nil
	}
	raw, err := toolDefinitions(x.Family, tools)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The route tools could not be prepared.")
	}
	updated, err := parsed.WithField("tools", raw)
	if err != nil {
		return fault.InvalidRequest("invalid_request", "The route tools could not be added to the request.", nil)
	}
	run.Parsed = updated
	run.responseMCP = x.Family == wire.Responses && x.Named.ResponsesMCPItems
	if run.responseMCP {
		run.responseItems = responseMCPListings(x.Controls.toolsets, tools)
	}
	return nil
}

func toolDefinitions(family wire.Format, tools []Tool) (json.RawMessage, error) {
	if family == wire.Responses {
		advertised := make([]responseAdvertisedTool, len(tools))
		for i, tool := range tools {
			advertised[i] = responseAdvertisedTool{Type: "function", Name: tool.Definition.Alias, Description: tool.Definition.Description, Parameters: tool.Definition.InputSchema}
		}
		return json.Marshal(advertised)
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

func (run *Run) AuthorizeTools(current authority.Authority) *fault.Error {
	for _, tool := range run.tools {
		if tool.ToolsetID == "" && tool.Definition.Alias == recoveryToolName {
			continue
		}
		if err := run.engine.Tools.AuthorizeWorkflowTool(current, tool); err != nil {
			return toolError(err)
		}
	}
	return nil
}

func toolError(err error) *fault.Error {
	var failure *mcp.WorkflowError
	if errors.As(err, &failure) {
		return &fault.Error{Status: failure.Status, Type: "invalid_request_error", Code: failure.Code, Message: failure.Message}
	}
	return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The workflow tool service is unavailable.")
}

func selectToolsets(allowed []string, request *wire.Request) ([]string, *wire.Request, *fault.Error) {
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

func (run *Run) Start(ctx context.Context, authority authority.Authority) *fault.Error {
	if run == nil || run.id != "" {
		return nil
	}
	named := run.request.Named
	runID, err := run.engine.Runs.Start(ctx, authority, named.ID, named.RevisionID)
	if err != nil {
		return fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The workflow run could not be reserved.")
	}
	run.id = runID
	return nil
}
