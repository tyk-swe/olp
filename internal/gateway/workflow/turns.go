package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/providers/invoke"
)

func (run *Run) Execute(ctx context.Context) Outcome {
	first, failure := run.resumeTools(ctx)
	if failure != nil {
		return Outcome{Err: failure}
	}
	chatUsage := new(wire.Usage)
	for iteration := first; int64(iteration) < *run.bounds.MaxIterations; iteration++ {
		out, frames := run.modelTurn(ctx, iteration)
		if out.Err != nil || out.Completion == nil {
			return out
		}
		if run.request.Family == wire.Chat {
			chatUsage = protocols.AddChatWorkflowUsage(chatUsage, out.Completion.Usage)
		}
		if len(out.Completion.ToolCalls) == 0 || out.Completion.FinishReason == "cancelled" {
			answer, err := run.finalAnswer(out.Completion.Body, frames, iteration > first, chatUsage)
			if err != nil {
				return Outcome{Err: fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The workflow response could not be prepared.")}
			}
			run.FinalFrames = answer.frames
			out.Completion.Body = answer.body
			return out
		}
		if terminal := run.toolTurn(ctx, out.Completion, iteration); terminal != nil {
			return *terminal
		}
	}
	return Outcome{Err: fault.InvalidRequest("tool_iteration_limit", "The workflow reached its model iteration limit.", nil)}
}

func (run *Run) resumeTools(ctx context.Context) (int, *fault.Error) {
	if run.resume == nil {
		return 0, nil
	}
	state := run.resume
	run.calls = state.Calls
	parsed, err := run.Parsed.WithField(run.request.Family.WorkflowTranscriptField(), state.Transcript)
	if err != nil {
		return 0, fault.InvalidRequest("tool_approval_invalid", "The approved workflow could not be resumed.", nil)
	}
	run.Parsed = parsed
	if inspection := run.host.Inspection(); inspection.Engine.HasCompression() {
		inspection.Context = ctx
		if _, err := run.InspectInput(ctx, inspection, parsed.OIF().Document()); err != nil {
			return 0, fault.Guardrail(err)
		}
	}
	continued, failure := run.continueTools(ctx, state.Completion, run.resumeStart)
	if failure != nil {
		return 0, failure
	}
	run.Parsed = continued
	return state.Iteration + 1, nil
}

func (run *Run) modelTurn(ctx context.Context, iteration int) (Outcome, []byte) {
	if iteration > 0 {
		parsed, failure := run.prune(ctx)
		if failure != nil {
			return Outcome{Err: failure}, nil
		}
		run.Parsed = parsed
	}
	authority, err := run.host.CheckAuthority(ctx, run.host.CurrentRoute(), "")
	if err != nil {
		return Outcome{Err: err}, nil
	}
	parsed := run.Parsed
	var frames bytes.Buffer
	var emit func([]byte) error
	if parsed.Stream {
		emit = func(frame []byte) error {
			if int64(frames.Len()+len(frame)) > run.engine.MaxResponseBytes {
				return invoke.ErrResponseTooLarge
			}
			_, err := frames.Write(frame)
			return err
		}
	}
	out := run.host.RunModel(ctx, parsed, *authority, emit)
	if out.Err != nil || out.Completion == nil {
		return out, nil
	}
	if run.responseMCP && !responseMCPCertified(run.host.Evidence()) {
		run.responseMCP = false
		run.responseItems = nil
	}
	if parsed.Stream {
		if failure := run.readStreamedTurn(out.Completion, frames.Bytes()); failure != nil {
			return Outcome{Err: failure}, nil
		}
	}
	if !parsed.Stream && run.request.Family.Surface() == "gemini" && !protocols.WorkflowSingleCandidate(out.Completion.Body) {
		return Outcome{Err: fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned multiple candidates.")}, nil
	}
	return out, frames.Bytes()
}

func (run *Run) readStreamedTurn(turn *wire.Completion, frames []byte) *fault.Error {
	invalid := fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid streaming response.")
	family := run.request.Family
	completion, err := streamCompletion(family, bytes.NewReader(frames), int(run.engine.MaxEventBytes), int(run.engine.MaxResponseBytes), run.request.Parsed.Route)
	if err != nil {
		return invalid
	}
	turn.ToolCalls, turn.OutputText, turn.Refusal = completion.ToolCalls, completion.OutputText, completion.Refusal
	turn.ReasoningText, turn.ReasoningState = completion.ReasoningText, completion.ReasoningState
	if len(completion.ToolCalls) == 0 || family == wire.Chat {
		return nil
	}
	if family == wire.Responses {
		turn.Body = completion.Body
		return nil
	}
	body, err := protocols.WorkflowStreamBody(family, bytes.NewReader(frames), int(run.engine.MaxEventBytes))
	if err != nil {
		return invalid
	}
	turn.Body = body
	return nil
}

type answer struct {
	body   []byte
	frames []byte
}

func (run *Run) finalAnswer(body, frames []byte, multiTurn bool, chatUsage *wire.Usage) (answer, error) {
	maxBytes, maxEvent := run.engine.MaxResponseBytes, int(run.engine.MaxEventBytes)
	projectUsage := multiTurn && run.request.Family == wire.Chat
	parsed := run.Parsed
	if !parsed.Stream {
		if projectUsage {
			projected, err := protocols.ProjectChatWorkflowUsage(body, chatUsage, int(maxBytes))
			return answer{body: projected}, err
		}
		if len(run.responseItems) > 0 {
			projected, err := projectResponseMCPItems(body, run.responseItems, maxBytes)
			return answer{body: projected}, err
		}
		return answer{body: body}, nil
	}
	if projectUsage && parsed.IncludeUsage {
		projected, err := protocols.ProjectChatWorkflowStreamUsage(frames, chatUsage, maxEvent, int(maxBytes))
		return answer{body: body, frames: projected}, err
	}
	if len(run.responseItems) == 0 {
		return answer{body: body, frames: slices.Clone(frames)}, nil
	}
	projected, err := projectResponseMCPFrames(frames, run.responseItems, maxEvent, maxBytes)
	return answer{body: body, frames: projected}, err
}

func (run *Run) toolTurn(ctx context.Context, completion *wire.Completion, iteration int) *Outcome {
	if failure := checkToolTurn(run.bounds, iteration, run.calls+len(completion.ToolCalls)); failure != nil {
		return &Outcome{Err: failure}
	}
	pause, failure := run.pause(ctx, completion, iteration)
	if failure != nil {
		return &Outcome{Err: failure}
	}
	if pause != nil {
		return &Outcome{Completion: completion, Approval: pause}
	}
	parsed, failure := run.continueTools(ctx, completion, run.ordinal)
	if failure != nil {
		return &Outcome{Err: failure}
	}
	run.Parsed = parsed
	return nil
}

func streamCompletion(family wire.Format, frames *bytes.Reader, maxEvent, maxResponse int, route string) (*wire.Completion, error) {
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

func (run *Run) continueTools(ctx context.Context, completion *wire.Completion, identityStart int) (*wire.Request, *fault.Error) {
	family := run.request.Family
	assistant, failure := assistantTurn(family, run.Parsed.Stream, completion)
	if failure != nil {
		return nil, failure
	}
	field := family.WorkflowTranscriptField()
	messages, failure := transcript(family, run.Parsed, field)
	if failure != nil {
		return nil, failure
	}
	if family == wire.Chat {
		messages = append(messages, assistant)
	}
	results := make([]protocols.WorkflowResult, 0, len(completion.ToolCalls))
	for callIndex, call := range completion.ToolCalls {
		result, failure := run.callTool(ctx, call, identityStart+callIndex)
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
	parsed, err := run.Parsed.WithField(field, raw)
	if err != nil {
		return nil, fault.InvalidRequest("invalid_request", "The request messages could not be continued.", nil)
	}
	return parsed, nil
}

func assistantTurn(family wire.Format, stream bool, completion *wire.Completion) (json.RawMessage, *fault.Error) {
	invalid := fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid tool response.")
	if family != wire.Chat {
		return nil, nil
	}
	if stream {
		assistant, err := protocols.WorkflowChatAssistant(completion)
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

func transcript(family wire.Format, parsed *wire.Request, field string) ([]json.RawMessage, *fault.Error) {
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

func (run *Run) toolForCall(call wire.ToolCall, recoveryCalls []string) (Tool, *fault.Error) {
	index := slices.IndexFunc(run.tools, func(tool Tool) bool { return tool.Definition.Alias == call.Name })
	if index < 0 || call.ID == "" || slices.Contains(recoveryCalls, call.ID) || !json.Valid([]byte(call.Arguments)) {
		return Tool{}, fault.InvalidRequest("invalid_tool_call", "The model requested an unavailable tool or invalid arguments.", nil)
	}
	return run.tools[index], nil
}

func (run *Run) callTool(ctx context.Context, call wire.ToolCall, identity int) (json.RawMessage, *fault.Error) {
	authority, err := run.host.CheckAuthority(ctx, run.host.CurrentRoute(), "")
	if err != nil {
		return nil, err
	}
	tool, failure := run.toolForCall(call, run.recoveryCalls)
	if failure != nil {
		return nil, failure
	}
	toolAuthority := authority.WithRequestContext(run.request.Attribution, authority.EndUserDigest)
	toolCost, costKnown, costErr := run.checkToolCost(tool)
	if costErr != nil {
		return nil, costErr
	}
	route := run.host.CurrentRoute()
	callCtx, finish := run.engine.MonitorAuthority(ctx, func(checkCtx context.Context) *fault.Error {
		_, checkErr := run.host.CheckAuthority(checkCtx, route, tool.ToolsetID)
		return checkErr
	})
	var result json.RawMessage
	var callErr error
	if tool.Definition.Alias == recoveryToolName {
		result, callErr = run.recoverContent(callCtx, toolAuthority, call.ID, json.RawMessage(call.Arguments))
	} else {
		result, callErr = run.engine.Tools.Call(callCtx, mcp.WorkflowCall{
			Authority: toolAuthority, Release: run.request.Release, Tool: tool,
			RunID: run.id, Ordinal: run.ordinal, CallID: fmt.Sprintf("%s:%d:%s", run.id, identity, call.ID),
			Arguments: json.RawMessage(call.Arguments), Approval: run.approvalFor(call.ID),
		})
	}
	authorityErr := finish()
	run.ordinal++
	run.calls++
	if authorityErr != nil {
		return nil, authorityErr
	}
	if callErr != nil {
		return nil, toolError(callErr)
	}
	if run.responseMCP && call.Name != recoveryToolName {
		item, err := responseMCPCall(tool, call, result)
		if err != nil {
			return nil, fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The tool returned an invalid response.")
		}
		run.responseItems = append(run.responseItems, item)
	}
	run.toolCost = run.toolCost.Add(toolCost)
	run.unknownCost = run.unknownCost || !costKnown
	return result, nil
}
