package workflow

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
	"github.com/tyk-swe/olp/internal/providerinvoke"
)

func (e *Engine) Execute(ctx context.Context, host Host) StepOutcome {
	first, failure := e.resumeToolLoop(ctx, host)
	if failure != nil {
		return StepOutcome{Err: failure}
	}
	chatUsage := new(wire.Usage)
	for iteration := first; int64(iteration) < *host.RunLimits().MaxIterations; iteration++ {
		out, frames, failure := e.modelTurn(ctx, host, iteration)
		if failure != nil {
			return StepOutcome{Err: failure}
		}
		if out.Err != nil || out.Completion == nil {
			return out
		}
		if host.Family() == wire.Chat {
			chatUsage = protocols.AddChatWorkflowUsage(chatUsage, out.Completion.Usage)
		}
		if len(out.Completion.ToolCalls) == 0 {
			answer, err := e.finalAnswer(host, out.Completion.Body, frames, iteration > first, chatUsage)
			if err != nil {
				return StepOutcome{Err: fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The workflow response could not be prepared.")}
			}
			host.Workflow().FinalFrames = answer.frames
			out.Completion.Body = answer.body
			return out
		}
		paused, failure := e.toolTurn(ctx, host, out.Completion, iteration)
		if failure != nil {
			return StepOutcome{Err: failure}
		}
		if paused != nil {
			return *paused
		}
	}
	return StepOutcome{Err: fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)}
}

func (e *Engine) resumeToolLoop(ctx context.Context, host Host) (int, *fault.Error) {
	wf := host.Workflow()
	if wf.Resume == nil {
		return 0, nil
	}
	state := wf.Resume
	wf.Calls = state.Calls
	parsed, err := host.Parsed().WithField(host.Family().WorkflowTranscriptField(), state.Transcript)
	if err != nil {
		return 0, fault.InvalidRequest("tool_approval_invalid", "The approved workflow could not be resumed.", nil)
	}
	host.SetParsed(parsed)
	if host.GuardrailEngine() != nil && host.GuardrailEngine().HasCompression() {
		if _, _, err := host.InspectGuardrailInput(ctx, parsed.OIF().Document(), true); err != nil {
			return 0, host.GuardrailError(err)
		}
	}
	continued, failure := e.continueToolLoop(ctx, host, state.Completion, wf.ResumeStart)
	if failure != nil {
		return 0, failure
	}
	host.SetParsed(continued)
	return state.Iteration + 1, nil
}

func (e *Engine) modelTurn(ctx context.Context, host Host, iteration int) (StepOutcome, []byte, *fault.Error) {
	if iteration > 0 {
		parsed, failure := e.pruneWorkflow(ctx, host, host.Parsed())
		if failure != nil {
			return StepOutcome{}, nil, failure
		}
		host.SetParsed(parsed)
	}
	authority, err := host.Authorize(ctx, host.Route(), "")
	if err != nil {
		return StepOutcome{}, nil, err
	}
	parsed := host.Parsed()
	var frames bytes.Buffer
	if parsed.Stream {
		host.SetEmit(func(frame []byte) error {
			if int64(frames.Len()+len(frame)) > e.MaxResponseBytes {
				return providerinvoke.ErrResponseTooLarge
			}
			_, err := frames.Write(frame)
			return err
		})
	}
	out := host.ExecuteModelStep(ctx, parsed, *authority)
	if out.Err != nil || out.Completion == nil {
		return out, frames.Bytes(), nil
	}
	wf := host.Workflow()
	if wf.ResponseMCP && !host.ResponseMCPContractCertified() {
		wf.ResponseMCP = false
		wf.ResponseItems = nil
	}
	if parsed.Stream {
		if failure := e.readStreamedTurn(host, out.Completion, frames.Bytes()); failure != nil {
			return StepOutcome{}, nil, failure
		}
	}
	if !parsed.Stream && host.Family().Surface() == "gemini" && !protocols.WorkflowSingleCandidate(out.Completion.Body) {
		return StepOutcome{}, nil, fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned multiple candidates.")
	}
	return out, frames.Bytes(), nil
}

func (e *Engine) readStreamedTurn(host Host, turn *wire.Completion, frames []byte) *fault.Error {
	invalid := fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid streaming response.")
	family := host.Family()
	completion, err := workflowStreamCompletion(family, bytes.NewReader(frames), int(e.MaxEventBytes), int(e.MaxResponseBytes), host.Named().Slug)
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

func (e *Engine) finalAnswer(host Host, body, frames []byte, multiTurn bool, chatUsage *wire.Usage) (workflowAnswer, error) {
	maxBytes, maxEvent := e.MaxResponseBytes, int(e.MaxEventBytes)
	projectUsage := multiTurn && host.Family() == wire.Chat
	parsed := host.Parsed()
	wf := host.Workflow()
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

func (e *Engine) toolTurn(ctx context.Context, host Host, completion *wire.Completion, iteration int) (*StepOutcome, *fault.Error) {
	runLimits := host.RunLimits()
	wf := host.Workflow()
	if int64(iteration)+1 == *runLimits.MaxIterations {
		return nil, fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)
	}
	if int64(len(completion.ToolCalls)+wf.Calls) > *runLimits.MaxToolCalls {
		return nil, fault.InvalidRequest("tool_call_limit", "The workflow reached its tool call limit.", nil)
	}
	pause, failure := e.pauseWorkflow(ctx, host, completion, iteration)
	if failure != nil {
		return nil, failure
	}
	if pause != nil {
		return &StepOutcome{Completion: completion, Approval: pause}, nil
	}
	parsed, failure := e.continueToolLoop(ctx, host, completion, wf.Ordinal)
	if failure != nil {
		return nil, failure
	}
	host.SetParsed(parsed)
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

func (e *Engine) continueToolLoop(ctx context.Context, host Host, completion *wire.Completion, identityStart int) (*wire.Request, *fault.Error) {
	family := host.Family()
	assistant, failure := assistantTurn(family, host.Parsed().Stream, completion)
	if failure != nil {
		return nil, failure
	}
	field := family.WorkflowTranscriptField()
	messages, failure := workflowTranscript(family, host.Parsed(), field)
	if failure != nil {
		return nil, failure
	}
	if family == wire.Chat {
		messages = append(messages, assistant)
	}
	results := make([]protocols.WorkflowResult, 0, len(completion.ToolCalls))
	for callIndex, call := range completion.ToolCalls {
		result, failure := e.runToolCall(ctx, host, call, identityStart+callIndex)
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
	parsed, err := host.Parsed().WithField(field, raw)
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

func (e *Engine) runToolCall(ctx context.Context, host Host, call wire.ToolCall, identity int) (json.RawMessage, *fault.Error) {
	authority, err := host.Authorize(ctx, host.Route(), "")
	if err != nil {
		return nil, err
	}
	wf := host.Workflow()
	index := slices.IndexFunc(wf.Tools, func(tool Tool) bool { return tool.Definition.Alias == call.Name })
	if index < 0 || call.ID == "" || slices.Contains(host.RecoveryCalls(), call.ID) || !json.Valid([]byte(call.Arguments)) {
		return nil, fault.InvalidRequest("invalid_tool_call", "The model requested an unavailable tool or invalid arguments.", nil)
	}
	toolAuthority := *authority
	toolAuthority.Attribution = host.Attribution()
	toolCost, costKnown, costErr := ToolCost(wf, host.RunLimits(), wf.Tools[index], host.SettledCost())
	if costErr != nil {
		return nil, costErr
	}
	tool := wf.Tools[index]
	route := host.Route()
	callCtx, finish := e.MonitorAuthority(ctx, func(checkCtx context.Context) *fault.Error {
		_, checkErr := host.Authorize(checkCtx, route, tool.ToolsetID)
		return checkErr
	})
	result, callErr := e.callWorkflowTool(callCtx, host, toolAuthority, tool, call, identity)
	authorityErr := finish()
	wf.Ordinal++
	wf.Calls++
	if authorityErr != nil {
		return nil, authorityErr
	}
	if callErr != nil {
		return nil, Error(callErr)
	}
	if wf.ResponseMCP && call.Name != RecoveryToolName {
		item, err := responseMCPCall(tool, call, result)
		if err != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The tool returned an invalid response.")
		}
		wf.ResponseItems = append(wf.ResponseItems, item)
	}
	wf.ToolCost = wf.ToolCost.Add(toolCost)
	wf.UnknownCost = wf.UnknownCost || !costKnown
	return result, nil
}
