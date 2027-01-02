package playground

import (
	"cmp"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/routing"
)

const Timeout = 2 * time.Minute

const BodyLimit = 10 << 20

type Caller struct {
	UserID           string
	Admit            func(*routing.Route) *fault.Error
	AuthorizeProject func(*string, authz.Need) error
}

type Result struct {
	Body                map[string]any
	DisableHTMLEscaping bool
}

type Runner struct {
	generate         func(*http.Request, kernel.Member) *kernel.MemberGeneration
	maxResponseBytes int64
	tools            ToolRuntime
}

func New(generate func(*http.Request, kernel.Member) *kernel.MemberGeneration, maxResponseBytes int64) *Runner {
	return &Runner{generate: generate, maxResponseBytes: maxResponseBytes}
}

func (p *Runner) WithTools(tools ToolRuntime) *Runner {
	p.tools = tools
	return p
}

func (p *Runner) member(r *http.Request, caller Caller, in request) *kernel.MemberGeneration {
	return p.generate(r, kernel.Member{UserID: caller.UserID, Preferences: in.Routing, Document: in.Request, Admit: caller.Admit})
}

// attachedTools resolves the MCP tools referenced by a request that declares
// them, merging them with the inline schemas the caller already supplied.
func (p *Runner) attachedTools(r *http.Request, caller Caller, in request) ([]tool, map[string]ResolvedTool, error) {
	if !in.hasAttachedTools() {
		return nil, nil, nil
	}
	if p.tools == nil {
		return nil, nil, problem.Fail(http.StatusServiceUnavailable, "mcp_tools_unavailable", "MCP tool execution is not available in this Playground.")
	}
	resolved, err := p.tools.ResolveTools(r.Context(), caller, in.MCPServers, in.Toolsets, in.toolExecutionMode())
	if err != nil {
		return nil, nil, err
	}
	return mergeAndCheckTools(in.Tools, resolved)
}

func (p *Runner) Handle(r *http.Request, caller Caller) (Result, error) {
	var in request
	if err := httpwire.DecodeJSON(r, &in); err != nil {
		return Result{}, err
	}
	if err := in.validate(false); err != nil {
		return Result{}, err
	}
	extraTools, resolvedByNm, err := p.attachedTools(r, caller, in)
	if err != nil {
		return Result{}, err
	}
	run := p.member(r, caller, in)
	parsed, err := in.parse(in.operation(), "unary", run, extraTools...)
	if err != nil {
		return Result{}, err
	}
	if !in.hasAttachedTools() {
		out, trail := run.Run(r.Context(), parsed, nil)
		if e := out.Err; e != nil {
			return Result{}, problem.Fail(cmp.Or(e.Status, http.StatusBadGateway), e.Code, e.Message)
		}
		return Result{
			Body:                response(trail, out.Completion, in, nil),
			DisableHTMLEscaping: in.operation() != "generation",
		}, nil
	}
	loop, err := p.runToolLoop(r.Context(), in, parsed, resolvedByNm, false, run.Run, loopHooks{})
	if err != nil {
		return Result{}, err
	}
	if e := loop.outcome.Err; e != nil {
		return Result{}, problem.Fail(cmp.Or(e.Status, http.StatusBadGateway), e.Code, e.Message)
	}
	return Result{
		Body:                response(loop.trail, loop.outcome.Completion, in, loop.toolExecutions),
		DisableHTMLEscaping: in.operation() != "generation",
	}, nil
}
