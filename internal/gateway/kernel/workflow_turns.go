package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/providers/invoke"
)

func (e *workflowEngineState) Execute(ctx context.Context, s *Server, x *Call) workflowStepOutcomeResult {
	first, failure := e.resumeToolLoop(ctx, s, x)
	if failure != nil {
		return workflowStepOutcomeResult{Err: failure}
	}
	chatUsage := new(wire.Usage)
	for iteration := first; int64(iteration) < *x.generation.runLimits.MaxIterations; iteration++ {
		out, frames, failure := e.modelTurn(ctx, s, x, iteration)
		if failure != nil {
			return workflowStepOutcomeResult{Err: failure}
		}
		if out.Err != nil || out.Completion == nil {
			return out
		}
		if x.family == wire.Chat {
			chatUsage = protocols.AddChatWorkflowUsage(chatUsage, out.Completion.Usage)
		}
		if len(out.Completion.ToolCalls) == 0 {
			answer, err := e.finalAnswer(s, x, out.Completion.Body, frames, iteration > first, chatUsage)
			if err != nil {
				return workflowStepOutcomeResult{Err: fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The workflow response could not be prepared.")}
			}
			x.workflow.FinalFrames = answer.frames
			out.Completion.Body = answer.body
			return out
		}
		paused, failure := e.toolTurn(ctx, s, x, out.Completion, iteration)
		if failure != nil {
			return workflowStepOutcomeResult{Err: failure}
		}
		if paused != nil {
			return *paused
		}
	}
	return workflowStepOutcomeResult{Err: fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)}
}

func (e *workflowEngineState) resumeToolLoop(ctx context.Context, s *Server, x *Call) (int, *fault.Error) {
	wf := x.workflow
	if wf.Resume == nil {
		return 0, nil
	}
	state := wf.Resume
	wf.Calls = state.Calls
	parsed, err := x.generation.parsed.WithField(x.family.WorkflowTranscriptField(), state.Transcript)
	if err != nil {
		return 0, fault.InvalidRequest("tool_approval_invalid", "The approved workflow could not be resumed.", nil)
	}
	x.generation.parsed = parsed
	if x.guard.engine != nil && x.guard.engine.HasCompression() {
		if _, _, err := x.inspectWorkflowGuardrailInput(ctx, parsed.OIF().Document(), true); err != nil {
			return 0, guardrailError(err)
		}
	}
	continued, failure := e.continueToolLoop(ctx, s, x, state.Completion, wf.ResumeStart)
	if failure != nil {
		return 0, failure
	}
	x.generation.parsed = continued
	return state.Iteration + 1, nil
}

func (e *workflowEngineState) modelTurn(ctx context.Context, s *Server, x *Call, iteration int) (workflowStepOutcomeResult, []byte, *fault.Error) {
	if iteration > 0 {
		parsed, failure := e.pruneWorkflow(ctx, s, x, x.generation.parsed)
		if failure != nil {
			return workflowStepOutcomeResult{}, nil, failure
		}
		x.generation.parsed = parsed
	}
	authority, err := s.workflowAuthority(ctx, x, x.Route, "")
	if err != nil {
		return workflowStepOutcomeResult{}, nil, err
	}
	parsed := x.generation.parsed
	var frames bytes.Buffer
	if parsed.Stream {
		x.generation.emit = func(frame []byte) error {
			if int64(frames.Len()+len(frame)) > e.MaxResponseBytes {
				return invoke.ErrResponseTooLarge
			}
			_, err := frames.Write(frame)
			return err
		}
	}
	out := workflowStepOutcome(s.executeModelStep(ctx, x, parsed, *authority))
	if out.Err != nil || out.Completion == nil {
		return out, frames.Bytes(), nil
	}
	wf := x.workflow
	if wf.ResponseMCP && !x.workflowResponseMCPContractCertified() {
		wf.ResponseMCP = false
		wf.ResponseItems = nil
	}
	if parsed.Stream {
		if failure := e.readStreamedTurn(s, x, out.Completion, frames.Bytes()); failure != nil {
			return workflowStepOutcomeResult{}, nil, failure
		}
	}
	if !parsed.Stream && x.family.Surface() == "gemini" && !protocols.WorkflowSingleCandidate(out.Completion.Body) {
		return workflowStepOutcomeResult{}, nil, fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned multiple candidates.")
	}
	return out, frames.Bytes(), nil
}

func (e *workflowEngineState) readStreamedTurn(s *Server, x *Call, turn *wire.Completion, frames []byte) *fault.Error {
	invalid := fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid streaming response.")
	family := x.family
	completion, err := workflowStreamCompletion(family, bytes.NewReader(frames), int(e.MaxEventBytes), int(e.MaxResponseBytes), x.named().Slug)
	if err != nil {
		return invalid
	}
	turn.ToolCalls, turn.OutputText, turn.Refusal = completion.ToolCalls, completion.OutputText, completion.Refusal
	if len(completion.ToolCalls) == 0 || family == wire.Chat {
		return nil
	}
	if family == wire.Responses {
		turn.Body = completion.Body
		return nil
	}
	body, err := protocols.WorkflowStreamBody(family, bytes.NewReader(frames), int(e.MaxEventBytes))
	if err != nil {
		return invalid
	}
	turn.Body = body
	return nil
}

type workflowAnswer struct {
	body   []byte
	frames []byte
}

func (e *workflowEngineState) finalAnswer(s *Server, x *Call, body, frames []byte, multiTurn bool, chatUsage *wire.Usage) (workflowAnswer, error) {
	maxBytes, maxEvent := e.MaxResponseBytes, int(e.MaxEventBytes)
	projectUsage := multiTurn && x.family == wire.Chat
	parsed := x.generation.parsed
	wf := x.workflow
	if !parsed.Stream {
		if projectUsage {
			projected, err := protocols.ProjectChatWorkflowUsage(body, chatUsage, int(maxBytes))
			return workflowAnswer{body: projected}, err
		}
		if len(wf.ResponseItems) > 0 {
			projected, err := projectResponseMCPItems(body, wf.ResponseItems, maxBytes)
			return workflowAnswer{body: projected}, err
		}
		return workflowAnswer{body: body}, nil
	}
	if projectUsage && parsed.IncludeUsage {
		projected, err := protocols.ProjectChatWorkflowStreamUsage(frames, chatUsage, maxEvent, int(maxBytes))
		return workflowAnswer{body: body, frames: projected}, err
	}
	if len(wf.ResponseItems) == 0 {
		return workflowAnswer{body: body, frames: slices.Clone(frames)}, nil
	}
	projected, err := projectResponseMCPFrames(frames, wf.ResponseItems, maxEvent, maxBytes)
	return workflowAnswer{body: body, frames: projected}, err
}

func (e *workflowEngineState) toolTurn(ctx context.Context, s *Server, x *Call, completion *wire.Completion, iteration int) (*workflowStepOutcomeResult, *fault.Error) {
	runLimits := x.generation.runLimits
	wf := x.workflow
	if int64(iteration)+1 == *runLimits.MaxIterations {
		return nil, fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)
	}
	if int64(len(completion.ToolCalls)+wf.Calls) > *runLimits.MaxToolCalls {
		return nil, fault.InvalidRequest("tool_call_limit", "The workflow reached its tool call limit.", nil)
	}
	pause, failure := e.pauseWorkflow(ctx, s, x, completion, iteration)
	if failure != nil {
		return nil, failure
	}
	if pause != nil {
		return &workflowStepOutcomeResult{Completion: completion, Approval: pause}, nil
	}
	parsed, failure := e.continueToolLoop(ctx, s, x, completion, wf.Ordinal)
	if failure != nil {
		return nil, failure
	}
	x.generation.parsed = parsed
	return nil, nil
}

func workflowStreamCompletion(family wire.Format, frames *bytes.Reader, maxEvent, maxResponse int, route string) (*wire.Completion, error) {
	if family == wire.Responses {
		completion, err := openai.Aggregate(family, frames, maxEvent, maxResponse)
		if err != nil {
			return nil, err
		}
		return openai.DecodeResponse(completion.Body, route)
	}
	if family == wire.Chat {
		return openai.Stream(wire.Chat, frames, maxEvent, route)
	}
	source := family
	if family.Surface() == "gemini" {
		source = wire.Gemini
	}
	var translated bytes.Buffer
	_, err := protocols.StreamWithEvents(source, wire.Chat, frames, maxEvent, route, true, func(frame []byte) error {
		_, err := translated.Write(frame)
		return err
	}, nil, 1)
	if err != nil {
		return nil, err
	}
	return openai.Stream(wire.Chat, &translated, maxEvent, route)
}

func (e *workflowEngineState) continueToolLoop(ctx context.Context, s *Server, x *Call, completion *wire.Completion, identityStart int) (*wire.Request, *fault.Error) {
	family := x.family
	assistant, failure := assistantTurn(family, x.generation.parsed.Stream, completion)
	if failure != nil {
		return nil, failure
	}
	field := family.WorkflowTranscriptField()
	messages, failure := workflowTranscript(family, x.generation.parsed, field)
	if failure != nil {
		return nil, failure
	}
	if family == wire.Chat {
		messages = append(messages, assistant)
	}
	results := make([]protocols.WorkflowResult, 0, len(completion.ToolCalls))
	for callIndex, call := range completion.ToolCalls {
		result, failure := e.runToolCall(ctx, s, x, call, identityStart+callIndex)
		if failure != nil {
			return nil, failure
		}
		if family != wire.Chat {
			results = append(results, protocols.WorkflowResult{CallID: call.ID, Content: string(result)})
			continue
		}
		message, err := json.Marshal(struct {
			Role       string `json:"role"`
			ToolCallID string `json:"tool_call_id"`
			Content    string `json:"content"`
		}{Role: "tool", ToolCallID: call.ID, Content: string(result)})
		if err != nil {
			return nil, fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The tool result could not be continued.")
		}
		messages = append(messages, message)
	}
	if family != wire.Chat {
		turns, err := protocols.WorkflowTurns(family, completion, results)
		if err != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid tool response.")
		}
		messages = append(messages, turns...)
	}
	raw, err := json.Marshal(messages)
	if err != nil {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "tool_execution_unavailable", "The workflow could not be continued.")
	}
	parsed, err := x.generation.parsed.WithField(field, raw)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "The request messages could not be continued.", nil)
	}
	return parsed, nil
}

type chatToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type chatToolCallItem struct {
	ID       string               `json:"id"`
	Type     string               `json:"type"`
	Function chatToolCallFunction `json:"function"`
}

type chatAssistantMessage struct {
	Role      string             `json:"role"`
	Content   string             `json:"content"`
	ToolCalls []chatToolCallItem `json:"tool_calls"`
}

func assistantTurn(family wire.Format, stream bool, completion *wire.Completion) (json.RawMessage, *fault.Error) {
	invalid := fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid tool response.")
	if family != wire.Chat {
		return nil, nil
	}
	if stream {
		calls := make([]chatToolCallItem, len(completion.ToolCalls))
		for i, call := range completion.ToolCalls {
			calls[i] = chatToolCallItem{ID: call.ID, Type: "function", Function: chatToolCallFunction{Name: call.Name, Arguments: call.Arguments}}
		}
		assistant, err := json.Marshal(chatAssistantMessage{Role: "assistant", Content: completion.OutputText, ToolCalls: calls})
		if err != nil {
			return nil, invalid
		}
		return assistant, nil
	}
	var response struct {
		Choices []struct {
			Message json.RawMessage `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(completion.Body, &response) != nil || len(response.Choices) != 1 || len(response.Choices[0].Message) == 0 {
		return nil, invalid
	}
	return response.Choices[0].Message, nil
}

func workflowTranscript(family wire.Format, parsed *wire.Request, field string) ([]json.RawMessage, *fault.Error) {
	uncontinued := fault.InvalidRequest("invalid_request", "The request messages could not be continued.", nil)
	input := parsed.Field(field)
	if family == wire.Responses && len(input) > 0 && input[0] == '"' {
		message, err := json.Marshal(struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}{Role: "user", Content: input})
		if err != nil {
			return nil, uncontinued
		}
		return []json.RawMessage{message}, nil
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(input, &messages); err != nil {
		return nil, uncontinued
	}
	return messages, nil
}

func (e *workflowEngineState) runToolCall(ctx context.Context, s *Server, x *Call, call wire.ToolCall, identity int) (json.RawMessage, *fault.Error) {
	authority, err := s.workflowAuthority(ctx, x, x.Route, "")
	if err != nil {
		return nil, err
	}
	wf := x.workflow
	index := slices.IndexFunc(wf.Tools, func(tool workflowTool) bool { return tool.Definition.Alias == call.Name })
	if index < 0 || call.ID == "" || slices.Contains(x.workflowRecoveryCalls, call.ID) || !json.Valid([]byte(call.Arguments)) {
		return nil, fault.InvalidRequest("invalid_tool_call", "The model requested an unavailable tool or invalid arguments.", nil)
	}
	toolAuthority := authority.WithRequestContext(x.attribution, authority.EndUserDigest)
	toolCost, costKnown, costErr := workflowToolCost(wf, x.generation.runLimits, wf.Tools[index], x.settledCost())
	if costErr != nil {
		return nil, costErr
	}
	tool := wf.Tools[index]
	route := x.Route
	callCtx, finish := e.MonitorAuthority(ctx, func(checkCtx context.Context) *fault.Error {
		_, checkErr := s.workflowAuthority(checkCtx, x, route, tool.ToolsetID)
		return checkErr
	})
	result, callErr := e.callWorkflowTool(callCtx, s, x, toolAuthority, tool, call, identity)
	authorityErr := finish()
	wf.Ordinal++
	wf.Calls++
	if authorityErr != nil {
		return nil, authorityErr
	}
	if callErr != nil {
		return nil, workflowError(callErr)
	}
	if wf.ResponseMCP && call.Name != workflowRecoveryToolName {
		item, err := responseMCPCall(tool, call, result)
		if err != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The tool returned an invalid response.")
		}
		wf.ResponseItems = append(wf.ResponseItems, item)
	}
	wf.workflowToolCost = wf.workflowToolCost.Add(toolCost)
	wf.UnknownCost = wf.UnknownCost || !costKnown
	return result, nil
}
