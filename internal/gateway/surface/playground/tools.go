package playground

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/openai"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/mcp/registration"
	"github.com/tyk-swe/olp/internal/mcp/upstream"
	"github.com/tyk-swe/olp/internal/providers/invoke"
	"github.com/tyk-swe/olp/internal/routing"
)

const (
	ToolModeValidate = "validate"
	ToolModeLive     = "live"

	MaxAttachedMCPServers   = 16
	MaxAttachedToolsets     = 16
	MaxTotalTools           = 128
	DefaultMaxIterations    = 5
	MaxIterationsLimit      = 16
	DefaultMaxToolCalls     = 16
	MaxToolCallsLimit       = 32
	MaxDurationSecondsLimit = 120
	MaxToolOutputBytes      = 64 << 10
)

type ResolvedTool struct {
	Name              string
	UpstreamName      string
	Description       string
	InputSchema       json.RawMessage
	SourceType        string // "mcp_server" or "toolset"
	SourceID          string
	SourceName        string
	ServerID          string
	ServerName        string
	ProjectID         string
	Classification    string // "read_only", "approval_required", or ""
	RequiresUserGrant bool
	Server            *registration.Definition
}

type ToolCallOutcome struct {
	Valid             bool
	ValidationErrors  []string
	Executed          bool
	Status            string
	LatencyMS         int64
	IsError           bool
	Content           []upstream.ToolContent
	StructuredContent json.RawMessage
	ErrorCode         string
	ErrorMessage      string
}

type ToolExecution struct {
	Turn             int      `json:"turn"`
	ToolCallID       string   `json:"tool_call_id"`
	ToolName         string   `json:"tool_name"`
	SourceType       string   `json:"source_type"`
	SourceID         string   `json:"source_id,omitempty"`
	SourceName       string   `json:"source_name,omitempty"`
	ServerID         string   `json:"server_id,omitempty"`
	ServerName       string   `json:"server_name,omitempty"`
	Classification   string   `json:"classification,omitempty"`
	Mode             string   `json:"mode"`
	Arguments        string   `json:"arguments"`
	Valid            bool     `json:"valid"`
	ValidationErrors []string `json:"validation_errors"`
	Executed         bool     `json:"executed"`
	Status           string   `json:"status"`
	RequiresApproval bool     `json:"requires_approval,omitempty"`
	LatencyMS        int64    `json:"latency_ms"`
	IsError          bool     `json:"is_error"`
	Output           string   `json:"output,omitempty"`
	ErrorCode        string   `json:"error_code,omitempty"`
	ErrorMessage     string   `json:"error_message,omitempty"`
}

type ToolRuntime interface {
	ResolveTools(ctx context.Context, caller Caller, serverIDs, toolsetIDs []string, mode string) ([]ResolvedTool, error)
	ExecuteTool(ctx context.Context, tool ResolvedTool, args json.RawMessage) (ToolCallOutcome, error)
}

type effectiveRunLimits struct {
	maxIterations int
	maxToolCalls  int
	maxDuration   time.Duration
}

func (in *request) effectiveLimits() effectiveRunLimits {
	limits := effectiveRunLimits{
		maxIterations: DefaultMaxIterations,
		maxToolCalls:  DefaultMaxToolCalls,
		maxDuration:   Timeout,
	}
	if in.RunLimits != nil {
		if in.RunLimits.MaxIterations != nil {
			limits.maxIterations = int(*in.RunLimits.MaxIterations)
		}
		if in.RunLimits.MaxToolCalls != nil {
			limits.maxToolCalls = int(*in.RunLimits.MaxToolCalls)
		}
		if in.RunLimits.MaxDurationSeconds != nil {
			limits.maxDuration = min(Timeout, time.Duration(*in.RunLimits.MaxDurationSeconds)*time.Second)
		}
	}
	return limits
}

type loopHooks struct {
	onFrame      func([]byte) error
	onToolCall   func(ToolExecution) error
	onToolResult func(ToolExecution) error
}

type loopResult struct {
	outcome        *kernel.Outcome
	trail          kernel.MemberTrail
	toolExecutions []ToolExecution
}

type turnRunner func(ctx context.Context, parsed kernel.ParsedRequest, emit func([]byte) error) (*kernel.Outcome, kernel.MemberTrail)

func mergeAndCheckTools(inline []tool, resolved []ResolvedTool) ([]tool, map[string]ResolvedTool, error) {
	seen := make(map[string]struct{}, len(inline)+len(resolved))
	for _, t := range inline {
		seen[strings.TrimSpace(t.Name)] = struct{}{}
	}
	extra := make([]tool, 0, len(resolved))
	byName := make(map[string]ResolvedTool, len(resolved))
	for _, rt := range resolved {
		name := strings.TrimSpace(rt.Name)
		if _, dup := seen[name]; dup {
			return nil, nil, problem.Invalid("tools", "duplicate tool name \""+name+"\" across attached sources")
		}
		seen[name] = struct{}{}
		byName[name] = rt
		var desc *string
		if rt.Description != "" {
			d := rt.Description
			desc = &d
		}
		extra = append(extra, tool{
			Name:        name,
			Description: desc,
			InputSchema: rt.InputSchema,
		})
	}
	if len(inline)+len(extra) > MaxTotalTools {
		return nil, nil, problem.Invalid("tools", "at most 128 total tools are allowed across inline tools, MCP servers, and toolsets")
	}
	return extra, byName, nil
}

func (p *Runner) runToolLoop(
	ctx context.Context,
	in request,
	parsed kernel.ParsedRequest,
	resolved map[string]ResolvedTool,
	streaming bool,
	execTurn turnRunner,
	hooks loopHooks,
) (loopResult, error) {
	limits := in.effectiveLimits()
	loopCtx, cancel := context.WithTimeout(ctx, limits.maxDuration)
	defer cancel()

	approved := make(map[string]struct{}, len(in.ApprovedTools))
	for _, name := range in.ApprovedTools {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			approved[trimmed] = struct{}{}
		}
	}
	inlineSet := make(map[string]struct{}, len(in.Tools))
	for _, t := range in.Tools {
		inlineSet[strings.TrimSpace(t.Name)] = struct{}{}
	}

	mode := in.toolExecutionMode()
	started := time.Now()
	var (
		executions     []ToolExecution
		aggregateTrail kernel.MemberTrail
		aggregateUsage *wire.Usage
		totalToolCalls int
		lastOut        *kernel.Outcome
	)
	maxBytes := p.maxResponseBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}

	current := parsed
	for iteration := 1; iteration <= limits.maxIterations; iteration++ {
		var turnFrames bytes.Buffer
		var turnEmit func([]byte) error
		if streaming {
			turnEmit = func(frame []byte) error {
				if int64(turnFrames.Len()+len(frame)) > maxBytes {
					return invoke.ErrResponseTooLarge
				}
				_, _ = turnFrames.Write(frame)
				if hooks.onFrame != nil {
					return hooks.onFrame(frame)
				}
				return nil
			}
		}

		out, trail := execTurn(loopCtx, current, turnEmit)
		if aggregateTrail.ID == "" {
			aggregateTrail.ID = trail.ID
		}
		if aggregateTrail.Route == "" {
			aggregateTrail.Route = trail.Route
		}
		aggregateTrail.Facts = append(aggregateTrail.Facts, trail.Facts...)
		aggregateTrail.Decisions = append(aggregateTrail.Decisions, trail.Decisions...)
		aggregateTrail.Attempts = append(aggregateTrail.Attempts, trail.Attempts...)
		aggregateTrail.Elapsed = time.Since(started)
		lastOut = out

		if out.Cancelled || out.Err != nil || out.Completion == nil {
			return loopResult{outcome: out, trail: aggregateTrail, toolExecutions: executions}, nil
		}

		if streaming && turnFrames.Len() > 0 {
			if err := hydrateStreamCompletion(current.Request.Family, out.Completion, turnFrames.Bytes(), maxBytes, cmp.Or(trail.Route, in.Model)); err != nil {
				return loopResult{
					outcome:        &kernel.Outcome{Err: fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model returned an invalid streaming response.")},
					trail:          aggregateTrail,
					toolExecutions: executions,
				}, nil
			}
		}

		aggregateUsage = addUsage(aggregateUsage, out.Completion.Usage)
		out.Completion.Usage = aggregateUsage

		if len(out.Completion.ToolCalls) == 0 || out.Completion.FinishReason == "cancelled" {
			return loopResult{outcome: out, trail: aggregateTrail, toolExecutions: executions}, nil
		}

		turnResults := make([]protocols.WorkflowResult, 0, len(out.Completion.ToolCalls))
		stopLoopReason := ""

		for _, call := range out.Completion.ToolCalls {
			if totalToolCalls >= limits.maxToolCalls {
				stopLoopReason = "tool_call_limit"
				break
			}
			totalToolCalls++

			execRecord := ToolExecution{
				Turn:             iteration,
				ToolCallID:       call.ID,
				ToolName:         call.Name,
				Mode:             mode,
				Arguments:        call.Arguments,
				ValidationErrors: []string{},
			}

			rt, isMCP := resolved[call.Name]
			if !isMCP {
				if _, isInline := inlineSet[call.Name]; isInline {
					execRecord.SourceType = "inline"
					execRecord.Status = "not_executed"
					execRecord.Valid = true
					execRecord.ErrorMessage = "Inline tool schemas are not executed by the server."
				} else {
					execRecord.SourceType = "inline"
					execRecord.Status = "unknown_tool"
					execRecord.IsError = true
					execRecord.ErrorCode = "unknown_tool"
					execRecord.ErrorMessage = "The model requested a tool that is not attached to this Playground session."
				}
				executions = append(executions, execRecord)
				if hooks.onToolResult != nil {
					if err := hooks.onToolResult(execRecord); err != nil {
						return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
					}
				}
				if stopLoopReason == "" {
					stopLoopReason = execRecord.Status
				}
				continue
			}

			execRecord.SourceType = rt.SourceType
			execRecord.SourceID = rt.SourceID
			execRecord.SourceName = rt.SourceName
			execRecord.ServerID = rt.ServerID
			execRecord.ServerName = rt.ServerName
			execRecord.Classification = rt.Classification

			if hooks.onToolCall != nil {
				pending := execRecord
				pending.Status = "pending"
				if err := hooks.onToolCall(pending); err != nil {
					return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
				}
			}

			argsRaw := normalizeToolArgs(call.Arguments)
			if err := routing.ValidateToolArguments(rt.InputSchema, argsRaw); err != nil {
				execRecord.Valid = false
				execRecord.ValidationErrors = registration.ExtractSchemaValidationErrors(err)
				execRecord.Executed = false
				execRecord.Status = "invalid_arguments"
				execRecord.IsError = true
				execRecord.ErrorCode = "invalid_arguments"
				execRecord.ErrorMessage = "Tool arguments failed certified JSON schema validation."
				executions = append(executions, execRecord)
				if hooks.onToolResult != nil {
					if err := hooks.onToolResult(execRecord); err != nil {
						return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
					}
				}
				turnResults = append(turnResults, protocols.WorkflowResult{
					CallID:  call.ID,
					Content: formatToolErrorForModel(execRecord.ErrorCode, execRecord.ErrorMessage, execRecord.ValidationErrors),
				})
				continue
			}
			execRecord.Valid = true

			if mode == ToolModeValidate {
				execRecord.Executed = false
				execRecord.Status = "valid"
				executions = append(executions, execRecord)
				if hooks.onToolResult != nil {
					if err := hooks.onToolResult(execRecord); err != nil {
						return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
					}
				}
				stopLoopReason = "validated"
				continue
			}

			if rt.RequiresUserGrant {
				execRecord.Executed = false
				execRecord.Status = "grant_required"
				execRecord.IsError = true
				execRecord.ErrorCode = "mcp_user_grant_required"
				execRecord.ErrorMessage = "This MCP server requires a personal OAuth or delegation grant and cannot run in live Playground mode without a member grant."
				executions = append(executions, execRecord)
				if hooks.onToolResult != nil {
					if err := hooks.onToolResult(execRecord); err != nil {
						return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
					}
				}
				if stopLoopReason == "" {
					stopLoopReason = "grant_required"
				}
				continue
			}

			if rt.Classification != "read_only" {
				if _, ok := approved[rt.Name]; !ok {
					execRecord.Executed = false
					execRecord.Status = "approval_required"
					execRecord.RequiresApproval = true
					execRecord.ErrorCode = "approval_required"
					execRecord.ErrorMessage = "Tool requires explicit approval before live execution because it is not classified as read_only."
					executions = append(executions, execRecord)
					if hooks.onToolResult != nil {
						if err := hooks.onToolResult(execRecord); err != nil {
							return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
						}
					}
					if stopLoopReason == "" {
						stopLoopReason = "approval_required"
					}
					continue
				}
			}

			outcome, execErr := p.tools.ExecuteTool(loopCtx, rt, argsRaw)
			if execErr != nil {
				execRecord.Executed = true
				execRecord.Status = "upstream_error"
				execRecord.IsError = true
				execRecord.ErrorCode = "tool_execution_error"
				execRecord.ErrorMessage = execErr.Error()
			} else {
				execRecord.Valid = outcome.Valid
				if len(outcome.ValidationErrors) > 0 {
					execRecord.ValidationErrors = outcome.ValidationErrors
				}
				execRecord.Executed = outcome.Executed
				execRecord.Status = outcome.Status
				execRecord.LatencyMS = outcome.LatencyMS
				execRecord.IsError = outcome.IsError
				execRecord.ErrorCode = outcome.ErrorCode
				execRecord.ErrorMessage = outcome.ErrorMessage
				execRecord.Output = formatToolOutcomeOutput(outcome, min(MaxToolOutputBytes, int(maxBytes)))
			}
			executions = append(executions, execRecord)
			if hooks.onToolResult != nil {
				if err := hooks.onToolResult(execRecord); err != nil {
					return loopResult{outcome: &kernel.Outcome{Cancelled: true}, trail: aggregateTrail, toolExecutions: executions}, nil
				}
			}
			if execRecord.Output != "" {
				turnResults = append(turnResults, protocols.WorkflowResult{CallID: call.ID, Content: execRecord.Output})
			} else {
				turnResults = append(turnResults, protocols.WorkflowResult{
					CallID:  call.ID,
					Content: formatToolErrorForModel(execRecord.ErrorCode, execRecord.ErrorMessage, execRecord.ValidationErrors),
				})
			}
		}

		if mode == ToolModeValidate || stopLoopReason != "" {
			if stopLoopReason != "" && stopLoopReason != "validated" {
				out.Completion.FinishReason = stopLoopReason
			}
			return loopResult{outcome: out, trail: aggregateTrail, toolExecutions: executions}, nil
		}

		if iteration == limits.maxIterations {
			out.Completion.FinishReason = "iteration_limit"
			return loopResult{outcome: out, trail: aggregateTrail, toolExecutions: executions}, nil
		}

		nextReq, err := appendToolTurn(current.Request, out.Completion, turnResults, streaming)
		if err != nil {
			return loopResult{
				outcome:        &kernel.Outcome{Err: fault.ServerError(http.StatusBadGateway, "invalid_tool_response", "The model tool turn could not be continued.")},
				trail:          aggregateTrail,
				toolExecutions: executions,
			}, nil
		}
		current = kernel.ParsedRequest{Request: nextReq}
	}

	return loopResult{outcome: lastOut, trail: aggregateTrail, toolExecutions: executions}, nil
}

func normalizeToolArgs(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(trimmed)
}

func formatToolOutcomeOutput(outcome ToolCallOutcome, maxBytes int) string {
	var raw string
	switch {
	case len(outcome.StructuredContent) > 0:
		raw = string(outcome.StructuredContent)
	case len(outcome.Content) > 0:
		if len(outcome.Content) == 1 && outcome.Content[0].Type == "text" {
			raw = outcome.Content[0].Text
		} else {
			encoded, err := json.Marshal(outcome.Content)
			if err == nil {
				raw = string(encoded)
			}
		}
	case outcome.ErrorMessage != "":
		raw = formatToolErrorForModel(outcome.ErrorCode, outcome.ErrorMessage, outcome.ValidationErrors)
	default:
		raw = "{}"
	}
	return truncateString(raw, maxBytes)
}

func formatToolErrorForModel(code, message string, validationErrors []string) string {
	payload := map[string]any{
		"error": cmp.Or(message, "Tool call failed."),
	}
	if code != "" {
		payload["code"] = code
	}
	if len(validationErrors) > 0 {
		payload["validation_errors"] = validationErrors
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return `{"error":"Tool call failed."}`
	}
	return string(encoded)
}

func truncateString(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const suffix = "\n...[truncated]"
	if maxBytes <= len(suffix) {
		return s[:maxBytes]
	}
	return s[:maxBytes-len(suffix)] + suffix
}

// decodeStreamCompletion reassembles the completion from relayed stream frames.
func decodeStreamCompletion(family wire.Format, frames []byte, maxEvent int, route string) (*wire.Completion, error) {
	if family == wire.Chat {
		return openai.Stream(wire.Chat, bytes.NewReader(frames), maxEvent, route)
	}
	source := family
	if family.Surface() == "gemini" {
		source = wire.Gemini
	}
	var translated bytes.Buffer
	if _, err := protocols.StreamWithEvents(source, wire.Chat, bytes.NewReader(frames), maxEvent, route, true, func(frame []byte) error {
		_, werr := translated.Write(frame)
		return werr
	}, nil, 1); err != nil {
		return nil, err
	}
	return openai.Stream(wire.Chat, &translated, maxEvent, route)
}

func hydrateStreamCompletion(family wire.Format, turn *wire.Completion, frames []byte, maxResponseBytes int64, route string) error {
	maxEvent := int(min(maxResponseBytes, 1<<20))
	completion, err := decodeStreamCompletion(family, frames, maxEvent, route)
	if err != nil {
		return err
	}
	if len(completion.ToolCalls) > 0 {
		turn.ToolCalls = completion.ToolCalls
	}
	if completion.OutputText != "" && turn.OutputText == "" {
		turn.OutputText = completion.OutputText
	}
	if completion.Refusal != "" && turn.Refusal == "" {
		turn.Refusal = completion.Refusal
	}
	if len(turn.ToolCalls) > 0 && family != wire.Chat {
		body, bodyErr := protocols.WorkflowStreamBody(family, bytes.NewReader(frames), maxEvent)
		if bodyErr != nil {
			return bodyErr
		}
		turn.Body = body
	}
	return nil
}

func appendToolTurn(req *wire.Request, completion *wire.Completion, results []protocols.WorkflowResult, streaming bool) (*wire.Request, error) {
	family := req.Family
	field := family.WorkflowTranscriptField()
	rawTranscript := req.Field(field)
	var messages []json.RawMessage
	if err := json.Unmarshal(rawTranscript, &messages); err != nil {
		return nil, err
	}
	if family == wire.Chat {
		var assistant json.RawMessage
		if !streaming && len(completion.Body) > 0 {
			var resp struct {
				Choices []struct {
					Message json.RawMessage `json:"message"`
				} `json:"choices"`
			}
			if json.Unmarshal(completion.Body, &resp) == nil && len(resp.Choices) == 1 && len(resp.Choices[0].Message) > 0 {
				assistant = resp.Choices[0].Message
			}
		}
		if len(assistant) == 0 {
			var err error
			assistant, err = protocols.WorkflowChatAssistant(completion)
			if err != nil {
				return nil, err
			}
		}
		messages = append(messages, assistant)
		for _, res := range results {
			msg, err := json.Marshal(struct {
				Role       string `json:"role"`
				ToolCallID string `json:"tool_call_id"`
				Content    string `json:"content"`
			}{Role: "tool", ToolCallID: res.CallID, Content: res.Content})
			if err != nil {
				return nil, err
			}
			messages = append(messages, msg)
		}
	} else {
		turns, err := protocols.WorkflowTurns(family, completion, results)
		if err != nil {
			return nil, err
		}
		messages = append(messages, turns...)
	}
	encoded, err := json.Marshal(messages)
	if err != nil {
		return nil, err
	}
	return req.WithField(field, encoded)
}

func addUsage(total, next *wire.Usage) *wire.Usage {
	if next == nil {
		return total
	}
	if total == nil {
		copied := *next
		return &copied
	}
	merged := *total
	merged.InputTokens += next.InputTokens
	merged.OutputTokens += next.OutputTokens
	merged.TotalTokens += next.TotalTokens
	if next.CachedInputTokens != nil {
		var v int64
		if merged.CachedInputTokens != nil {
			v = *merged.CachedInputTokens
		}
		v += *next.CachedInputTokens
		merged.CachedInputTokens = &v
	}
	if next.ReasoningTokens != nil {
		var v int64
		if merged.ReasoningTokens != nil {
			v = *merged.ReasoningTokens
		}
		v += *next.ReasoningTokens
		merged.ReasoningTokens = &v
	}
	return &merged
}
