package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/providerinvoke"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

type PauseCall struct {
	ServerLabel string          `json:"server_label,omitempty"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Arguments   json.RawMessage `json:"arguments"`
}

type ApprovalItem struct {
	Type        string `json:"type"`
	ID          string `json:"id"`
	Name        string `json:"name"`
	ServerLabel string `json:"server_label"`
	Arguments   string `json:"arguments"`
}

type Pause struct {
	ID                string         `json:"id,omitempty"`
	CreatedAt         int64          `json:"created_at,omitempty"`
	Model             string         `json:"model,omitempty"`
	Object            string         `json:"object,omitempty"`
	Status            string         `json:"status,omitempty"`
	Output            []ApprovalItem `json:"output,omitempty"`
	Type              string         `json:"type"`
	ContinuationToken string         `json:"continuation_token"`
	Calls             []PauseCall    `json:"calls"`
}

type ResumeState struct {
	RunLimits     limits.WorkflowBounds     `json:"run_limits"`
	PriorCost     string                    `json:"prior_cost"`
	CostKnown     bool                      `json:"cost_known"`
	StartedAt     time.Time                 `json:"started_at"`
	Family        wire.Format               `json:"family"`
	Transcript    json.RawMessage           `json:"transcript"`
	Completion    *wire.Completion          `json:"completion"`
	Iteration     int                       `json:"iteration"`
	Calls         int                       `json:"calls"`
	ResponseMCP   bool                      `json:"response_mcp"`
	ResponseItems []workflowResponseMCPItem `json:"response_items,omitempty"`
	RecoveryCalls []string                  `json:"recovery_calls,omitempty"`
}

type ResumeRequest struct {
	ContinuationToken string                     `json:"continuation_token"`
	Arguments         map[string]json.RawMessage `json:"arguments"`
	Approved          bool                       `json:"approved"`
}

func stripWorkflowApproval(parsed *wire.Request) (*wire.Request, json.RawMessage, error) {
	raw := parsed.Field("olp_approval")
	if len(raw) == 0 {
		return parsed, nil, nil
	}
	clean, err := parsed.WithResourceBindings(oif.Change{Pointer: oif.Pointer("", "olp_approval"), Remove: true, Reason: "workflow approval control"})
	return clean, raw, err
}

func (e *workflowEngineState) PrepareResume(ctx context.Context, s *Server, x *Call, raw json.RawMessage) *fault.Error {
	if len(raw) == 0 {
		return nil
	}
	var request ResumeRequest
	if json.Unmarshal(raw, &request) != nil || !request.Approved || request.ContinuationToken == "" || len(request.Arguments) == 0 {
		return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
	}
	wf := x.workflow
	continuation, err := e.Runs.Continue(ctx, x.authority, request.ContinuationToken, wf.Transcript, request.Arguments, int(e.MaxBodyBytes))
	if err != nil || continuation.RouteRevisionID != x.named().RevisionID {
		return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
	}
	for _, approval := range continuation.Approvals {
		if !slices.ContainsFunc(wf.Tools, func(tool workflowTool) bool {
			return tool.ToolsetID == approval.Binding.ToolsetID && tool.RevisionID == approval.Binding.ToolsetRevisionID && tool.Definition.Alias == approval.Binding.ToolAlias
		}) {
			return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
		}
	}
	var state ResumeState
	if json.Unmarshal(continuation.State, &state) != nil || state.Family != x.family || state.Completion == nil || state.Iteration < 0 || state.Iteration >= 31 || continuation.StartOrdinal < 0 || continuation.NextOrdinal < continuation.StartOrdinal || state.Calls < 0 || state.Calls > 128 || !state.RunLimits.Valid() || state.RunLimits.MaxIterations == nil || state.RunLimits.MaxToolCalls == nil || state.RunLimits.MaxDurationSeconds == nil || state.StartedAt.IsZero() {
		return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
	}
	priorCost, validCost := rates.ParseCost(state.PriorCost)
	if !validCost {
		return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
	}
	callerLimits := x.generation.callerRunLimits
	bounds := limits.ResolveWorkflowBounds(&state.RunLimits, x.named().RunLimits, x.authority.Policy.RunLimits, &callerLimits)
	if int64(state.Iteration)+1 >= *bounds.MaxIterations {
		return fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)
	}
	if int64(state.Calls+len(state.Completion.ToolCalls)) > *bounds.MaxToolCalls {
		return fault.InvalidRequest("tool_call_limit", "The workflow reached its tool call limit.", nil)
	}
	if bounds.MaxRunCost != nil && !state.CostKnown {
		return workflowUnboundedCost()
	}
	x.generation.runLimits = bounds
	wf.PriorCost = priorCost
	wf.UnknownCost = !state.CostKnown
	wf.StartedAt = state.StartedAt
	x.updateWorkflowDeadline(state.StartedAt.Add(time.Duration(*bounds.MaxDurationSeconds) * time.Second))
	x.workflowRecoveryCalls = state.RecoveryCalls
	x.updateWorkflowDeadline(continuation.ExpiresAt)
	wf.RunID = continuation.RunID
	wf.Ordinal = continuation.NextOrdinal
	wf.ResumeStart = continuation.StartOrdinal
	wf.Resume = &state
	wf.Approvals = continuation.Approvals
	wf.ResponseMCP = wf.ResponseMCP && state.ResponseMCP
	if wf.ResponseMCP {
		wf.ResponseItems = state.ResponseItems
	} else {
		wf.ResponseItems = nil
	}
	return nil
}

func (e *workflowEngineState) callWorkflowTool(ctx context.Context, s *Server, x *Call, authority keyauthority.Authority, tool workflowTool, call wire.ToolCall, identityOrdinal int) (json.RawMessage, error) {
	if tool.Definition.Alias == workflowRecoveryToolName {
		return e.recoverContent(ctx, s, x, authority, call.ID, json.RawMessage(call.Arguments))
	}
	wf := x.workflow
	callID := fmt.Sprintf("%s:%d:%s", wf.RunID, identityOrdinal, call.ID)
	index := slices.IndexFunc(wf.Approvals, func(approval runs.WorkflowApproval) bool { return approval.CallID == call.ID })
	if index < 0 {
		return e.Tools.Call(ctx, authority, x.request.release, tool, wf.RunID, wf.Ordinal, callID, json.RawMessage(call.Arguments))
	}
	return e.Tools.CallApproved(ctx, authority, x.request.release, tool, wf.RunID, wf.Ordinal, callID, json.RawMessage(call.Arguments), wf.Approvals[index])
}

func (e *workflowEngineState) pauseWorkflow(ctx context.Context, s *Server, x *Call, completion *wire.Completion, iteration int) (*Pause, *fault.Error) {
	wf := x.workflow
	for _, call := range completion.ToolCalls {
		index := slices.IndexFunc(wf.Tools, func(tool workflowTool) bool { return tool.Definition.Alias == call.Name })
		if index < 0 || call.ID == "" || !json.Valid([]byte(call.Arguments)) {
			return nil, fault.InvalidRequest("invalid_tool_call", "The model requested an unavailable tool or invalid arguments.", nil)
		}
	}
	type candidate struct {
		request runs.WorkflowApprovalCall
		call    PauseCall
	}
	candidates := slices.Collect(func(yield func(candidate) bool) {
		for _, call := range completion.ToolCalls {
			index := slices.IndexFunc(wf.Tools, func(tool workflowTool) bool { return tool.Definition.Alias == call.Name })
			tool := wf.Tools[index]
			if tool.Definition.Classification == "read_only" {
				continue
			}
			maxCost := "0"
			if tool.Definition.UnitPrice != nil {
				maxCost = *tool.Definition.UnitPrice
			}
			if !yield(candidate{
				request: runs.WorkflowApprovalCall{CallID: call.ID, ToolsetID: tool.ToolsetID, ToolsetRevisionID: tool.RevisionID, ToolAlias: call.Name, Arguments: json.RawMessage(call.Arguments), MaxCost: maxCost},
				call:    PauseCall{ID: call.ID, Name: call.Name, Arguments: json.RawMessage(call.Arguments), ServerLabel: tool.ToolsetID},
			}) {
				return
			}
		}
	})
	if len(candidates) == 0 {
		return nil, nil
	}
	requests := make([]runs.WorkflowApprovalCall, len(candidates))
	calls := make([]PauseCall, len(candidates))
	for i, c := range candidates {
		requests[i], calls[i] = c.request, c.call
	}
	costKnown := x.workflowModelCostKnown() && !wf.UnknownCost && !x.workflowHasUncertainFacts()
	startedAt := wf.StartedAt
	if startedAt.IsZero() {
		startedAt = x.request.startedAt
	}
	priorCost := wf.PriorCost.Add(x.settledCost()).Add(wf.workflowToolCost)
	state, err := json.Marshal(ResumeState{
		RunLimits: x.generation.runLimits, PriorCost: priorCost.String(), CostKnown: costKnown, StartedAt: startedAt,
		Family: x.family, Transcript: x.generation.parsed.Field(x.family.WorkflowTranscriptField()),
		Completion: completion, Iteration: iteration, Calls: wf.Calls,
		ResponseMCP: wf.ResponseMCP, ResponseItems: wf.ResponseItems, RecoveryCalls: x.workflowRecoveryCalls,
	})
	if err != nil {
		return nil, fault.ServerError(503, "tool_approval_unavailable", "The approval could not be prepared.")
	}
	deadline, _ := ctx.Deadline()
	token, err := e.Runs.Pause(ctx, x.authority, runs.WorkflowApprovalRequest{
		RunID: wf.RunID, RouteRevisionID: x.named().RevisionID, StartOrdinal: wf.Ordinal,
		Transcript: wf.Transcript, State: state, Calls: requests, ExpiresAt: deadline,
	}, int(e.MaxBodyBytes))
	if err != nil {
		return nil, fault.ServerError(503, "tool_approval_unavailable", "The approval could not be prepared.")
	}
	if !wf.ResponseMCP {
		return &Pause{Type: "tool_approval_required", ContinuationToken: token, Calls: calls}, nil
	}
	output := make([]ApprovalItem, len(calls))
	for i, call := range calls {
		output[i] = ApprovalItem{Type: "mcp_approval_request", ID: call.ID, Name: call.Name, ServerLabel: call.ServerLabel, Arguments: string(call.Arguments)}
	}
	return &Pause{ID: "resp_" + x.request.accountingID(), CreatedAt: e.Now().Unix(), Model: x.named().Slug, Object: "response", Status: "incomplete", Output: output, Type: "tool_approval_required", ContinuationToken: token, Calls: calls}, nil
}

func approvalFrames(pause *Pause, maxEvent, maxResponse int) ([]byte, error) {
	// Frames must be buffered in order to enforce the response-size limit before delivery.
	var output bytes.Buffer
	sequence := 0
	for index, item := range pause.Output {
		for _, kind := range []string{"response.output_item.added", "response.output_item.done"} {
			payload, err := json.Marshal(struct {
				Type        string       `json:"type"`
				Sequence    int          `json:"sequence_number"`
				OutputIndex int          `json:"output_index"`
				Item        ApprovalItem `json:"item"`
			}{Type: kind, Sequence: sequence, OutputIndex: index, Item: item})
			if err != nil || len(payload) > maxEvent {
				return nil, providerinvoke.ErrResponseTooLarge
			}
			frame := sse.Frame{Event: &kind, Data: string(payload)}.Encode()
			if output.Len()+len(frame) > maxResponse {
				return nil, providerinvoke.ErrResponseTooLarge
			}
			output.Write(frame)
			sequence++
		}
	}
	kind := "response.incomplete"
	payload, err := json.Marshal(struct {
		Type     string `json:"type"`
		Sequence int    `json:"sequence_number"`
		Response *Pause `json:"response"`
	}{Type: kind, Sequence: sequence, Response: pause})
	if err != nil || len(payload) > maxEvent {
		return nil, providerinvoke.ErrResponseTooLarge
	}
	frame := sse.Frame{Event: &kind, Data: string(payload)}.Encode()
	if output.Len()+len(frame) > maxResponse {
		return nil, providerinvoke.ErrResponseTooLarge
	}
	output.Write(frame)
	return output.Bytes(), nil
}

type pauseSSEEvent struct {
	name string
	data json.RawMessage
}

type pauseChatDelta struct {
	Role string `json:"role"`
}

type pauseChatChoice struct {
	Index        int            `json:"index"`
	Delta        pauseChatDelta `json:"delta"`
	FinishReason string         `json:"finish_reason"`
}

type pauseChatEvent struct {
	ID       string            `json:"id"`
	Object   string            `json:"object"`
	Created  int64             `json:"created"`
	Model    string            `json:"model"`
	Choices  []pauseChatChoice `json:"choices"`
	Approval *Pause            `json:"olp_approval"`
}

type pauseMessageUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

type pauseMessage struct {
	ID      string            `json:"id"`
	Type    string            `json:"type"`
	Role    string            `json:"role"`
	Model   string            `json:"model"`
	Content []json.RawMessage `json:"content"`
	Usage   pauseMessageUsage `json:"usage"`
}

type pauseMessageStart struct {
	Type    string       `json:"type"`
	Message pauseMessage `json:"message"`
}

type pauseMessageDeltaFields struct {
	StopReason   string  `json:"stop_reason"`
	StopSequence *string `json:"stop_sequence"`
}

type pauseMessageDelta struct {
	Type     string                  `json:"type"`
	Delta    pauseMessageDeltaFields `json:"delta"`
	Usage    pauseMessageUsage       `json:"usage"`
	Approval *Pause                  `json:"olp_approval"`
}

type pauseMessageStop struct {
	Type string `json:"type"`
}

type pauseResponse struct {
	ID        string            `json:"id"`
	Object    string            `json:"object"`
	CreatedAt int64             `json:"created_at"`
	Model     string            `json:"model"`
	Status    string            `json:"status"`
	Output    []json.RawMessage `json:"output"`
	Approval  *Pause            `json:"olp_approval"`
}

type pauseResponseEvent struct {
	Type     string        `json:"type"`
	Sequence int           `json:"sequence_number"`
	Response pauseResponse `json:"response"`
}

type pauseGeminiContent struct {
	Role  string            `json:"role"`
	Parts []json.RawMessage `json:"parts"`
}

type pauseGeminiCandidate struct {
	Index        int                `json:"index"`
	Content      pauseGeminiContent `json:"content"`
	FinishReason string             `json:"finishReason"`
}

type pauseGeminiEvent struct {
	Candidates []pauseGeminiCandidate `json:"candidates"`
	Approval   *Pause                 `json:"olp_approval"`
}

func pauseEvents(family wire.Format, model, id string, pause *Pause, now time.Time) ([]pauseSSEEvent, error) {
	switch {
	case family == wire.Chat:
		data, err := json.Marshal(pauseChatEvent{ID: "chatcmpl_" + id, Object: "chat.completion.chunk", Created: now.Unix(), Model: model, Choices: []pauseChatChoice{{Delta: pauseChatDelta{Role: "assistant"}, FinishReason: "stop"}}, Approval: pause})
		return []pauseSSEEvent{{data: data}, {data: json.RawMessage("[DONE]")}}, err
	case family == wire.Anthropic:
		start, err := json.Marshal(pauseMessageStart{Type: "message_start", Message: pauseMessage{ID: "msg_" + id, Type: "message", Role: "assistant", Model: model, Content: []json.RawMessage{}}})
		if err != nil {
			return nil, err
		}
		delta, err := json.Marshal(pauseMessageDelta{Type: "message_delta", Delta: pauseMessageDeltaFields{StopReason: "end_turn"}, Approval: pause})
		if err != nil {
			return nil, err
		}
		stop, err := json.Marshal(pauseMessageStop{Type: "message_stop"})
		return []pauseSSEEvent{{name: "message_start", data: start}, {name: "message_delta", data: delta}, {name: "message_stop", data: stop}}, err
	case family == wire.Responses:
		data, err := json.Marshal(pauseResponseEvent{Type: "response.incomplete", Response: pauseResponse{ID: "resp_" + id, Object: "response", CreatedAt: now.Unix(), Model: model, Status: "incomplete", Output: []json.RawMessage{}, Approval: pause}})
		return []pauseSSEEvent{{name: "response.incomplete", data: data}}, err
	case family.Surface() == "gemini":
		data, err := json.Marshal(pauseGeminiEvent{Candidates: []pauseGeminiCandidate{{Content: pauseGeminiContent{Role: "model", Parts: []json.RawMessage{}}, FinishReason: "STOP"}}, Approval: pause})
		return []pauseSSEEvent{{data: data}}, err
	default:
		return nil, providerinvoke.ErrResponseTooLarge
	}
}

func workflowPauseFrames(family wire.Format, model, id string, pause *Pause, maxEvent, maxResponse int, now time.Time) ([]byte, error) {
	if len(pause.Output) > 0 {
		return approvalFrames(pause, maxEvent, maxResponse)
	}
	events, err := pauseEvents(family, model, id, pause, now)
	if err != nil {
		return nil, providerinvoke.ErrResponseTooLarge
	}
	var output bytes.Buffer
	for _, event := range events {
		if len(event.data) > maxEvent {
			return nil, providerinvoke.ErrResponseTooLarge
		}
		frame := sse.Frame{Data: string(event.data)}
		if event.name != "" {
			frame.Event = &event.name
		}
		encoded := frame.Encode()
		if output.Len()+len(encoded) > maxResponse {
			return nil, providerinvoke.ErrResponseTooLarge
		}
		output.Write(encoded)
	}
	return output.Bytes(), nil
}
