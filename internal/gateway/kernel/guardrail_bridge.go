package kernel

import (
	"context"
	"net/http"

	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Inference) NewGuardrailCall(w http.ResponseWriter, r *http.Request) *Run {
	return newRun(s.entry.begin(w, r), wire.Chat, Principal{actor: "api_key"}, lineage{}, initialPlan{mode: "unary", operation: "guardrail"})
}

func (x *Run) BindGuardrailCaller(authority keyauthority.Authority, labels map[string]string) {
	x.Caller = Principal{actor: "api_key", keyID: authority.ID, authority: authority.WithRequestContext(labels, authority.EndUserDigest), budgetGroupID: authority.BudgetGroup.ID, attribution: labels, endUserDigest: authority.EndUserDigest}
}

func (s *Settlement) RecordRequestRejection(x *Run, failure *fault.Error) {
	s.business.Request(telemetry.BusinessLabels{Project: x.captureProject(), Key: x.Caller.keyID, EndUser: x.Caller.endUserDigest}, x.OperationName(), failure.Status, problem.Kind(failure.Code), s.Now().Sub(x.Identity.startedAt), x.Identity.trace.SpanContext())
}

func (x *Run) WriteGuardrailHeaders(h http.Header) {
	x.guardrailHeaders(h, false, false)
}

func (s *Inference) StartGuardrailSession(x *Run) guardeval.Session {
	route := &routing.Route{Slug: "guardrails", OverallTimeout: guardeval.Timeout.Milliseconds(), MaxAttempts: 1}
	x.Plan.Leg.Route, x.Plan.primary, x.Input.mode = route, route, "unary"
	return guardeval.Session{
		Available: x.Identity.release != nil,
		APIKey:    x.Caller.keyID != "",
		ProjectID: x.Caller.authority.ProjectID,
		RequestID: x.Identity.accountingID,
		Bind: func(compiled *guardrails.Engine) *guardrails.Engine {
			engine := s.boundGuardrails(x, compiled)
			x.Accounting.guard.Engine = engine
			return engine
		},
		Reserve: func(ctx context.Context, estimate int64) *fault.Error {
			x.Input.estimate = estimate
			authority := x.Caller.authority
			lease, failure := s.Admission.ReserveKey(ctx, authority.LimitsFor("guardrails"), quota.KeyRequest{Surface: "openai", Tokens: estimate, TTL: guardeval.Timeout})
			if failure != nil {
				return failure
			}
			x.Accounting.lease = lease
			return nil
		},
		Dispatched: func() { x.Accounting.dispatched = true },
		Record:     x.Accounting.guard.Record,
	}
}

func (s *Inference) GuardrailEvaluator() guardeval.Evaluator {
	if s == nil {
		return guardeval.Evaluator{}
	}
	return guardeval.Evaluator{
		Gate:       s.Gate,
		Ready:      func() bool { return s.Runtime != nil },
		OpenPinned: s.openPinnedGuardrail,
		BindTool:   s.bindToolGuardrail,
	}
}

func (s *Inference) openPinnedGuardrail(ctx context.Context, member guardeval.Member) (guardeval.Session, func(*fault.Error)) {
	x := newRun(s.guardrailRequest(ctx, "", s.Runtime.Release()), wire.Chat, Principal{actor: "playground", userID: member.UserID},
		lineage{origin: usage.OriginPlayground}, initialPlan{operation: "guardrail", plan: RoutePlan{authorize: member.Admit}})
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
	parent := newRun(incoming{base: Identity{id: requestID, startedAt: s.Now(), release: rel}}, wire.Chat, Principal{
		actor: "api_key", keyID: authority.ID, budgetGroupID: authority.BudgetGroup.ID,
		authority: authority, attribution: authority.Attribution, endUserDigest: authority.EndUserDigest,
	}, lineage{}, initialPlan{})
	return s.boundGuardrails(parent, engine)
}
