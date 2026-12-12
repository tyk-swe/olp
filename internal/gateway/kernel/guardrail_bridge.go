package kernel

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Inference) NewGuardrailCall(w http.ResponseWriter, r *http.Request) *Call {
	return newCall(s.entry.begin(w, r), wire.Chat, callIdentity{actor: "api_key"}, callLineage{}, callWork{mode: "unary", operation: "guardrail"})
}

func (x *Call) BindGuardrailCaller(authority keyauthority.Authority, labels map[string]string) {
	x.callIdentity = callIdentity{actor: "api_key", keyID: authority.ID, authority: authority.WithRequestContext(labels, authority.EndUserDigest), budgetGroupID: authority.BudgetGroup.ID, attribution: labels, endUserDigest: authority.EndUserDigest}
}

func (s *Settlement) RecordRequestRejection(x *Call, failure *fault.Error) {
	s.business.Request(telemetry.BusinessLabels{Project: x.captureProject(), Key: x.keyID, EndUser: x.endUserDigest}, x.OperationName(), failure.Status, problem.Kind(failure.Code), s.Now().Sub(x.request.startedAt), x.request.trace.SpanContext())
}

func (x *Call) WriteGuardrailHeaders(h http.Header) {
	x.guardrailHeaders(h, false, false)
}

func (s *Inference) StartGuardrailSession(x *Call) guardeval.Session {
	route := &routing.Route{Slug: "guardrails", OverallTimeout: guardeval.Timeout.Milliseconds(), MaxAttempts: 1}
	x.Route, x.primary, x.mode = route, route, "unary"
	return guardeval.Session{
		Available: x.request.release != nil,
		APIKey:    x.keyID != "",
		ProjectID: x.authority.ProjectID,
		RequestID: x.request.accountingID,
		Bind: func(compiled *guardrails.Engine) *guardrails.Engine {
			engine := s.boundGuardrails(x, compiled)
			x.guard.Engine = engine
			return engine
		},
		Reserve: func(ctx context.Context, estimate int64) *fault.Error {
			x.estimate = estimate
			lease, failure := s.Admission.ReserveKey(ctx, x.authority, "openai", estimate, guardeval.Timeout, "guardrails")
			if failure != nil {
				return failure
			}
			x.lease = lease
			return nil
		},
		Dispatched: func() { x.dispatched = true },
		Record:     x.guard.Record,
	}
}

func (c *Core) GuardrailEvaluator() guardeval.Evaluator {
	if c == nil {
		return guardeval.Evaluator{}
	}
	s := c.Server(workflow.Services{}).Inference
	return guardeval.Evaluator{
		Gate:       s.Gate,
		Ready:      func() bool { return s.Runtime != nil },
		OpenPinned: s.openPinnedGuardrail,
		BindTool:   s.bindToolGuardrail,
	}
}

func (s *Inference) openPinnedGuardrail(ctx context.Context, member guardeval.Member) (guardeval.Session, func(*fault.Error)) {
	x := newCall(s.guardrailRequest(ctx, "", s.Runtime.Release()), wire.Chat, callIdentity{actor: "playground", userID: member.UserID},
		callLineage{origin: usage.OriginPlayground}, callWork{operation: "guardrail", authorize: member.Admit})
	return s.StartGuardrailSession(x), func(failure *fault.Error) {
		s.settle.SettleAdmission(context.WithoutCancel(ctx), x)
		if failure != nil {
			s.settle.Finish(x, &Outcome{Err: failure}, failure.Status)
			return
		}
		s.settle.Finish(x, &Outcome{}, http.StatusOK)
	}
}

func (s *Inference) bindToolGuardrail(authority keyauthority.Authority, rel *release.Release, engine *guardrails.Engine, requestID string) *guardrails.Engine {
	parent := newCall(incoming{request: request{id: requestID, startedAt: s.Now(), release: rel}}, wire.Chat, callIdentity{
		actor: "api_key", keyID: authority.ID, budgetGroupID: authority.BudgetGroup.ID,
		authority: authority, attribution: authority.Attribution, endUserDigest: authority.EndUserDigest,
	}, callLineage{}, callWork{})
	return s.boundGuardrails(parent, engine)
}
