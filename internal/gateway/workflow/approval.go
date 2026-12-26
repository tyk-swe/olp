package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/tyk-swe/olp/internal/agents/runs"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/sse"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/providers/invoke"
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

type resumeState struct {
	RunLimits     limits.WorkflowBounds `json:"run_limits"`
	PriorCost     string                `json:"prior_cost"`
	CostKnown     bool                  `json:"cost_known"`
	StartedAt     time.Time             `json:"started_at"`
	Family        wire.Format           `json:"family"`
	WildcardModel string                `json:"wildcard_model,omitempty"`
	Transcript    json.RawMessage       `json:"transcript"`
	Completion    *wire.Completion      `json:"completion"`
	Iteration     int                   `json:"iteration"`
	Calls         int                   `json:"calls"`
	ResponseMCP   bool                  `json:"response_mcp"`
	ResponseItems []responseMCPItem     `json:"response_items,omitempty"`
	RecoveryCalls []string              `json:"recovery_calls,omitempty"`
}

type resumeRequest struct {
	ContinuationToken string                     `json:"continuation_token"`
	Arguments         map[string]json.RawMessage `json:"arguments"`
	Approved          bool                       `json:"approved"`
}

func StripApproval(parsed *wire.Request) (*wire.Request, json.RawMessage, error) {
	raw := parsed.Field("olp_approval")
	if len(raw) == 0 {
		return parsed, nil, nil
	}
	clean, err := parsed.WithResourceBindings(oif.Change{Pointer: oif.Pointer("", "olp_approval"), Remove: true, Reason: "workflow approval control"})
	return clean, raw, err
}

func InvalidApproval() *fault.Error {
	return fault.PermissionError("tool_approval_invalid", "The workflow approval is invalid or expired.")
}

// A route revision identifies the model on exact routes. Wildcard approvals
// also need the concrete model because the transcript excludes it.
func (r *Request) approvalModel() string {
	if ids.IsWildcardRouteSlug(r.Named.Slug) {
		return r.Parsed.Route
	}
	return ""
}

func (state *resumeState) validFor(request *Request, continuation runs.WorkflowContinuation) bool {
	return state.Family == request.Family && state.WildcardModel == request.approvalModel() && state.Completion != nil &&
		state.Iteration >= 0 && state.Iteration < 31 &&
		continuation.StartOrdinal >= 0 && continuation.NextOrdinal >= continuation.StartOrdinal &&
		state.Calls >= 0 && state.Calls <= 128 &&
		state.RunLimits.Valid() && state.RunLimits.MaxIterations != nil &&
		state.RunLimits.MaxToolCalls != nil && state.RunLimits.MaxDurationSeconds != nil &&
		!state.StartedAt.IsZero()
}

func (run *Run) prepareResume(ctx context.Context) *fault.Error {
	raw := run.request.Approval
	if len(raw) == 0 {
		return nil
	}
	var request resumeRequest
	if json.Unmarshal(raw, &request) != nil || !request.Approved || request.ContinuationToken == "" || len(request.Arguments) == 0 {
		return InvalidApproval()
	}
	continuation, err := run.engine.Runs.Continue(ctx, run.request.Authority, request.ContinuationToken, run.transcript, request.Arguments, int(run.engine.MaxBodyBytes))
	if err != nil || continuation.RouteRevisionID != run.request.Named.RevisionID {
		return InvalidApproval()
	}
	for _, approval := range continuation.Approvals {
		if !slices.ContainsFunc(run.tools, func(tool Tool) bool {
			return tool.ToolsetID == approval.Binding.ToolsetID && tool.RevisionID == approval.Binding.ToolsetRevisionID && tool.Definition.Alias == approval.Binding.ToolAlias
		}) {
			return InvalidApproval()
		}
	}
	var state resumeState
	if json.Unmarshal(continuation.State, &state) != nil || !state.validFor(&run.request, continuation) {
		return InvalidApproval()
	}
	priorCost, validCost := rates.ParseCost(state.PriorCost)
	if !validCost {
		return InvalidApproval()
	}
	bounds := limits.ResolveWorkflowBounds(&state.RunLimits, run.request.Named.RunLimits, run.request.Authority.Policy.RunLimits, &run.request.Controls.Caller)
	if failure := checkToolTurn(bounds, state.Iteration, state.Calls+len(state.Completion.ToolCalls)); failure != nil {
		return failure
	}
	if bounds.MaxRunCost != nil && !state.CostKnown {
		return unboundedCost()
	}
	run.bounds = bounds
	run.priorCost = priorCost
	run.unknownCost = !state.CostKnown
	run.startedAt = state.StartedAt
	run.host.TightenDeadline(state.StartedAt.Add(time.Duration(*bounds.MaxDurationSeconds) * time.Second))
	run.recoveryCalls = state.RecoveryCalls
	run.host.TightenDeadline(continuation.ExpiresAt)
	run.id = continuation.RunID
	run.ordinal = continuation.NextOrdinal
	run.resumeStart = continuation.StartOrdinal
	run.resume = &state
	run.approvals = continuation.Approvals
	run.responseMCP = run.responseMCP && state.ResponseMCP
	if run.responseMCP {
		run.responseItems = state.ResponseItems
	} else {
		run.responseItems = nil
	}
	return nil
}

func (run *Run) approvalFor(callID string) *runs.WorkflowApproval {
	for _, approval := range run.approvals {
		if approval.CallID == callID {
			return &approval
		}
	}
	return nil
}

func (run *Run) pause(ctx context.Context, completion *wire.Completion, iteration int) (*Pause, *fault.Error) {
	var requests []runs.WorkflowApprovalCall
	var calls []PauseCall
	for _, call := range completion.ToolCalls {
		tool, failure := run.toolForCall(call, nil)
		if failure != nil {
			return nil, failure
		}
		if tool.Definition.Classification == "read_only" {
			continue
		}
		maxCost := "0"
		if tool.Definition.UnitPrice != nil {
			maxCost = *tool.Definition.UnitPrice
		}
		arguments := json.RawMessage(call.Arguments)
		requests = append(requests, runs.WorkflowApprovalCall{
			CallID: call.ID, ToolsetID: tool.ToolsetID, ToolsetRevisionID: tool.RevisionID,
			ToolAlias: call.Name, Arguments: arguments, MaxCost: maxCost,
		})
		calls = append(calls, PauseCall{ID: call.ID, Name: call.Name, Arguments: arguments, ServerLabel: tool.ToolsetID})
	}
	if len(requests) == 0 {
		return nil, nil
	}
	evidence := run.host.Evidence()
	_, known := evidence.ResponseCost()
	costKnown := known && !slices.ContainsFunc(evidence.Attempts, func(fact events.AttemptFact) bool {
		return fact.BillingUncertain && !fact.UsageObserved
	}) && !run.unknownCost
	priorCost := run.priorCost.Add(evidence.Cost("")).Add(run.toolCost)
	state, err := json.Marshal(resumeState{
		RunLimits: run.bounds, PriorCost: priorCost.String(), CostKnown: costKnown, StartedAt: run.startedAt,
		Family: run.request.Family, WildcardModel: run.request.approvalModel(),
		Transcript: run.Parsed.Field(run.request.Family.WorkflowTranscriptField()),
		Completion: completion, Iteration: iteration, Calls: run.calls,
		ResponseMCP: run.responseMCP, ResponseItems: run.responseItems, RecoveryCalls: run.recoveryCalls,
	})
	if err != nil {
		return nil, fault.ServerError(503, "tool_approval_unavailable", "The approval could not be prepared.")
	}
	deadline, _ := ctx.Deadline()
	token, err := run.engine.Runs.Pause(ctx, run.request.Authority, runs.WorkflowApprovalRequest{
		RunID: run.id, RouteRevisionID: run.request.Named.RevisionID, StartOrdinal: run.ordinal,
		Transcript: run.transcript, State: state, Calls: requests, ExpiresAt: deadline,
	}, int(run.engine.MaxBodyBytes))
	if err != nil {
		return nil, fault.ServerError(503, "tool_approval_unavailable", "The approval could not be prepared.")
	}
	if !run.responseMCP {
		return &Pause{Type: "tool_approval_required", ContinuationToken: token, Calls: calls}, nil
	}
	output := make([]ApprovalItem, len(calls))
	for i, call := range calls {
		output[i] = ApprovalItem{Type: "mcp_approval_request", ID: call.ID, Name: call.Name, ServerLabel: call.ServerLabel, Arguments: string(call.Arguments)}
	}
	return &Pause{ID: "resp_" + run.request.AccountingID, CreatedAt: run.engine.Now().Unix(), Model: run.request.Parsed.Route, Object: "response", Status: "incomplete", Output: output, Type: "tool_approval_required", ContinuationToken: token, Calls: calls}, nil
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
				return nil, invoke.ErrResponseTooLarge
			}
			frame := sse.Frame{Event: &kind, Data: string(payload)}.Encode()
			if output.Len()+len(frame) > maxResponse {
				return nil, invoke.ErrResponseTooLarge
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
		return nil, invoke.ErrResponseTooLarge
	}
	frame := sse.Frame{Event: &kind, Data: string(payload)}.Encode()
	if output.Len()+len(frame) > maxResponse {
		return nil, invoke.ErrResponseTooLarge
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
		return nil, invoke.ErrResponseTooLarge
	}
}

func (run *Run) PauseFrames(pause *Pause) ([]byte, error) {
	maxEvent, maxResponse := int(run.engine.MaxEventBytes), int(run.engine.MaxResponseBytes)
	now := run.engine.Now()
	if len(pause.Output) > 0 {
		return approvalFrames(pause, maxEvent, maxResponse)
	}
	events, err := pauseEvents(run.request.Family, run.request.Parsed.Route, run.request.AccountingID, pause, now)
	if err != nil {
		return nil, invoke.ErrResponseTooLarge
	}
	var output bytes.Buffer
	for _, event := range events {
		if len(event.data) > maxEvent {
			return nil, invoke.ErrResponseTooLarge
		}
		frame := sse.Frame{Data: string(event.data)}
		if event.name != "" {
			frame.Event = &event.name
		}
		encoded := frame.Encode()
		if output.Len()+len(encoded) > maxResponse {
			return nil, invoke.ErrResponseTooLarge
		}
		output.Write(encoded)
	}
	return output.Bytes(), nil
}
