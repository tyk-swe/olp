package guardeval

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
)

type Member struct {
	UserID string
	Admit  func(*routing.Route) *fault.Error
}

type Evaluator struct {
	Gate       *ingress.Gate
	Ready      func() bool
	OpenPinned func(context.Context, Member) (Session, func(*fault.Error))
	BindTool   func(authority.Authority, *release.Release, *guardrails.Engine, string) *guardrails.Engine
}

type Session struct {
	Available  bool
	APIKey     bool
	ProjectID  *string
	RequestID  func() string
	Bind       func(*guardrails.Engine) *guardrails.Engine
	Reserve    func(context.Context, int64) *fault.Error
	Dispatched func()
	Record     func([]guardrail.Evidence)
}

func (e Evaluator) EvaluateGuardrails(r *http.Request, member Member, pinned guardrails.Pinned, in guardrails.Application) (guardrails.Result, error) {
	if err := e.admit(r.Context()); err != nil {
		return guardrails.Result{}, err
	}
	defer e.Gate.Release(r.Context())
	return e.evaluatePinned(r.Context(), member, pinned, in, nil)
}

func (e Evaluator) EvaluateGuardrailsBatch(r *http.Request, member Member, batch []guardrails.PinnedApplication) ([]guardrails.Result, error) {
	if err := e.admit(r.Context()); err != nil {
		return nil, err
	}
	defer e.Gate.Release(r.Context())
	results := make([]guardrails.Result, len(batch))
	for i, item := range batch {
		result, err := e.evaluatePinned(r.Context(), member, item.Pinned, item.Application, item.Engine)
		if err != nil && !errors.Is(err, guardrails.ErrBlocked) {
			result.Err = err
		}
		results[i] = result
	}
	return results, nil
}

func (e Evaluator) EvaluateToolGuardrails(ctx context.Context, caller authority.Authority, rel *release.Release, engine *guardrails.Engine, requestID string, phase guardrail.Phase, segments []guardrails.Segment, masks *guardrails.Masking) (guardrails.Result, error) {
	if e.BindTool == nil || rel == nil || rel.Snapshot() == nil {
		return guardrails.Result{Segments: segments}, guardrails.ErrSurface
	}
	evaluation := guardrails.Evaluation{RequestID: requestID, Phase: phase, Segments: segments}
	return e.BindTool(caller, rel, engine, requestID).Evaluate(ctx, evaluation, masks)
}

func (e Evaluator) admit(ctx context.Context) error {
	if e.Ready == nil || !e.Ready() {
		return fault.ServerError(http.StatusServiceUnavailable, "guardrails_unavailable", "The evaluator is unavailable.")
	}
	if !e.Gate.Admit(ctx) {
		return fault.Overloaded
	}
	return nil
}

func (e Evaluator) evaluatePinned(ctx context.Context, member Member, pinned guardrails.Pinned, in guardrails.Application, compiled *guardrails.Engine) (guardrails.Result, error) {
	session, finish := e.OpenPinned(ctx, member)
	compile := pinned.Compile
	if compiled != nil {
		compile = func() (guardrails.PolicyRevision, *guardrails.Engine, error) {
			return pinned.Policy, compiled, nil
		}
	}
	result, err := Apply(ctx, session, in, compile)
	if err == nil || errors.Is(err, guardrails.ErrBlocked) {
		finish(nil)
		return result, err
	}
	failure := fault.Guardrail(err)
	finish(failure)
	return result, failure
}

const Timeout = 30 * time.Second

func Apply(ctx context.Context, session Session, in guardrails.Application, compile func() (guardrails.PolicyRevision, *guardrails.Engine, error)) (guardrails.Result, error) {
	if !session.Available {
		return guardrails.Result{}, guardrails.ErrSurface
	}
	policy, compiled, err := compile()
	if err != nil {
		return guardrails.Result{}, err
	}
	if session.APIKey && (session.ProjectID == nil || *session.ProjectID != policy.ProjectID) {
		return guardrails.Result{}, guardrails.ErrSurface
	}
	engine := session.Bind(compiled)
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	if session.APIKey {
		var size int64
		for _, segment := range in.Segments {
			size += int64(len(segment.Text))
		}
		if failure := session.Reserve(ctx, max(1, (size+3)/4)); failure != nil {
			return guardrails.Result{}, failure
		}
	}
	session.Dispatched()
	result, err := engine.Evaluate(ctx, guardrails.Evaluation{RequestID: session.RequestID(), Phase: in.Phase, Segments: in.Segments}, &guardrails.Masking{})
	session.Record(result.Decisions)
	return result, err
}

func Observe(ctx context.Context) func(guardrail.Evidence, int64) {
	return telemetry.Guardrail.Start(ctx).EndGuardrail
}
