package playground

import (
	"cmp"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/kernel"
	"github.com/tyk-swe/olp/internal/platform/httpwire"
	"github.com/tyk-swe/olp/internal/routing"
)

const Timeout = 2 * time.Minute

const BodyLimit = 10 << 20

type Caller struct {
	UserID string
	Admit  func(*routing.Route) *fault.Error
}

type Result struct {
	Body                map[string]any
	DisableHTMLEscaping bool
}

type Runner struct {
	generate         func(*http.Request, kernel.Member) *kernel.MemberGeneration
	maxResponseBytes int64
}

func New(generate func(*http.Request, kernel.Member) *kernel.MemberGeneration, maxResponseBytes int64) *Runner {
	return &Runner{generate: generate, maxResponseBytes: maxResponseBytes}
}

func (p *Runner) member(r *http.Request, caller Caller, in request) *kernel.MemberGeneration {
	return p.generate(r, kernel.Member{UserID: caller.UserID, Preferences: in.Routing, Document: in.Request, Admit: caller.Admit})
}

func (p *Runner) Handle(r *http.Request, caller Caller) (Result, error) {
	var in request
	if err := httpwire.DecodeJSON(r, &in); err != nil {
		return Result{}, err
	}
	if err := in.validate(false); err != nil {
		return Result{}, err
	}
	run := p.member(r, caller, in)
	parsed, err := in.parse(in.operation(), "unary", run)
	if err != nil {
		return Result{}, err
	}
	out, trail := run.Run(r.Context(), parsed, nil)
	if e := out.Err; e != nil {
		return Result{}, problem.Fail(cmp.Or(e.Status, http.StatusBadGateway), e.Code, e.Message)
	}
	return Result{
		Body:                response(trail, out.Completion, in),
		DisableHTMLEscaping: in.operation() != "generation",
	}, nil
}
