package playground

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/providers/invoke"
)

func (p *Runner) Stream(w http.ResponseWriter, r *http.Request, caller Caller) error {
	var in request
	if err := httpwire.DecodeJSON(r, &in); err != nil {
		return err
	}
	if err := in.validate(true); err != nil {
		return err
	}
	var (
		extraTools   []tool
		resolvedByNm map[string]ResolvedTool
	)
	if in.hasAttachedTools() {
		if p.tools == nil {
			return problem.Fail(http.StatusServiceUnavailable, "mcp_tools_unavailable", "MCP tool execution is not available in this Playground.")
		}
		resolved, err := p.tools.ResolveTools(r.Context(), caller, in.MCPServers, in.Toolsets, in.toolExecutionMode())
		if err != nil {
			return err
		}
		extraTools, resolvedByNm, err = mergeAndCheckTools(in.Tools, resolved)
		if err != nil {
			return err
		}
	}
	run := p.member(r, caller, in)
	parsed, err := in.parse("generation", "streaming", run, extraTools...)
	if err != nil {
		return err
	}
	sw := &streamWriter{w: w, maxTotal: p.maxResponseBytes}
	if !in.hasAttachedTools() {
		out, trail := run.Run(r.Context(), parsed, sw.emit)
		if out.Cancelled {
			return nil
		}
		if out.Err != nil && !sw.committed {
			return problem.Fail(out.Err.Status, out.Err.Code, out.Err.Message)
		}
		sw.finish(trail, out, nil)
		return nil
	}
	loop, err := p.runToolLoop(r.Context(), in, parsed, resolvedByNm, true, run.Run, loopHooks{
		onFrame:      sw.emit,
		onToolCall:   sw.emitToolCall,
		onToolResult: sw.emitToolResult,
	})
	if err != nil {
		return err
	}
	if loop.outcome.Cancelled {
		return nil
	}
	if loop.outcome.Err != nil && !sw.committed {
		return problem.Fail(loop.outcome.Err.Status, loop.outcome.Err.Code, loop.outcome.Err.Message)
	}
	sw.finish(loop.trail, loop.outcome, loop.toolExecutions)
	return nil
}

type streamWriter struct {
	w               http.ResponseWriter
	rc              *http.ResponseController
	deadlineUpdated time.Time
	committed       bool
	total           int64
	maxTotal        int64
}

func (sw *streamWriter) emit(frame []byte) error {
	payload, _ := json.Marshal(struct {
		Data string `json:"data"`
	}{Data: string(frame)})
	return sw.write("frame", payload, true)
}

func (sw *streamWriter) emitToolCall(exec ToolExecution) error {
	payload, _ := json.Marshal(exec)
	return sw.write("tool_call", payload, true)
}

func (sw *streamWriter) emitToolResult(exec ToolExecution) error {
	payload, _ := json.Marshal(exec)
	return sw.write("tool_result", payload, true)
}

// write sends one SSE event. Only provider frames count against maxTotal: the
// terminal done or error event is gateway-generated and must still arrive after
// the frames have exhausted the budget, or the client sees a silent truncation.
func (sw *streamWriter) write(event string, data []byte, limited bool) error {
	chunk := int64(len(event) + len(data) + len("event: \ndata: \n\n"))
	if limited && sw.total+chunk > sw.maxTotal {
		return invoke.ErrResponseTooLarge
	}
	if sw.rc == nil {
		sw.rc = http.NewResponseController(sw.w)
	}
	rc := sw.rc
	if !sw.committed {
		// The playground answers a signed-in member, not an API key: there is no
		// allowance or key policy to state, so it adds no response headers.
		sw.w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		sw.w.Header().Set("X-Accel-Buffering", "no")
		sw.w.WriteHeader(http.StatusOK)
		sw.committed = true
	}
	if now := time.Now(); sw.deadlineUpdated.IsZero() || now.Sub(sw.deadlineUpdated) >= time.Second {
		_ = rc.SetWriteDeadline(now.Add(fault.ResponseWriteTimeout))
		sw.deadlineUpdated = now
	}
	if _, err := fmt.Fprintf(sw.w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return fmt.Errorf("%w: %v", fault.ErrClientWrite, err)
	}
	sw.total += chunk
	if err := rc.Flush(); err != nil {
		return fmt.Errorf("%w: %v", fault.ErrClientWrite, err)
	}
	return nil
}

func (sw *streamWriter) finish(trail kernel.MemberTrail, out *kernel.Outcome, toolExecutions []ToolExecution) {
	if out.Err != nil {
		data, _ := json.Marshal(map[string]any{"code": out.Err.Code, "message": out.Err.Message, "status": out.Err.Status})
		_ = sw.write("error", data, false)
		return
	}
	estimatedCost, currency := attemptEstimatedCost(trail, out.Completion, "generation")
	meta := map[string]any{
		"id":             trail.ID,
		"model":          trail.Route,
		"latency_ms":     trail.Elapsed.Milliseconds(),
		"ttft_ms":        attemptTTFT(trail),
		"estimated_cost": estimatedCost,
		"routing":        routingEvidence(trail),
	}
	if currency != nil {
		meta["currency"] = *currency
	}
	if len(toolExecutions) > 0 {
		meta["tool_executions"] = toolExecutions
	}
	if out.Completion != nil {
		if out.Completion.ProviderModel != "" {
			meta["provider_model"] = out.Completion.ProviderModel
		} else {
			meta["provider_model"] = nil
		}
		if out.Completion.FinishReason != "" {
			meta["finish_reason"] = out.Completion.FinishReason
		} else {
			meta["finish_reason"] = nil
		}
		if out.Completion.Usage != nil {
			meta["usage"] = out.Completion.Usage
		}
	} else {
		meta["provider_model"] = nil
		meta["finish_reason"] = nil
	}
	data, _ := json.Marshal(meta)
	_ = sw.write("done", data, false)
}
