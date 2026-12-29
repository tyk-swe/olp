package kernel

import (
	"context"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/guardrails"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"net/http"
	"slices"
	"strings"
)

func (s *Inference) boundGuardrails(x *Run, engine *guardrails.Engine) *guardrails.Engine {
	if engine == nil {
		return nil
	}
	return s.guards.Bind(&x.Accounting.guard, engine, x.Identity.release,
		func(ctx context.Context, d guardrails.Revision, spec guardrails.ModelSpec, e guardrails.Evaluation) (guardrails.Verdict, error) {
			return s.modelGuardrail(ctx, x, d, spec, e)
		})
}

func (s *Inference) bindGuardrails(ctx context.Context, x *Run) *fault.Error {
	engine := s.boundGuardrails(x, x.Snapshot().GuardrailEngine(x.Plan.Leg.Route.Slug, x.Caller.keyID))
	if engine == nil {
		x.Accounting.guard.Engine = nil
		return nil
	}
	// Retained content is read directly from the provider, outside this
	// request's output inspection and masking lifetime.
	retainsOutput := x.Bindings.providerState && (refs.StoreRequested(x.model.generation.parsed) || refs.BackgroundRequested(x.model.generation.parsed))
	opaqueInput := x.model.generation.parsed != nil && protocols.HasReplayEnvelope(x.model.requestDocument(), x.Identity.family)
	if x.model.generation.resources != nil {
		retainsOutput = retainsOutput || x.model.generation.resources.Conversation
		opaqueInput = opaqueInput || x.model.generation.resources.OpaqueInput
	}
	return x.inspection().Begin(ctx, engine, guardeval.Surface{
		Unary: x.model.unary != nil, RetainsOutput: retainsOutput, OpaqueInput: opaqueInput,
		Request: x.model.generation.parsed, Window: x.Snapshot().GuardrailWindow(),
	})
}

func (x *Run) inspection() guardeval.Inspection {
	var slug string
	if x.Plan.Leg.Route != nil {
		slug = x.Plan.Leg.Route.Slug
	}
	return guardeval.Inspection{
		State: &x.Accounting.guard, RequestID: x.Identity.accountingID(), Route: slug,
		Family: x.Identity.family, InternalModel: x.lineage.internalModel, Streaming: x.model.generation.parsed != nil && x.model.generation.parsed.Stream,
	}
}

// ErrBlocked can also mean unavailable enforcement or an input refusal.
// Only a positive output decision on a replayable request can be retried.
func (x *Run) canRecoverOutputBlock() bool {
	if x == nil || x.Plan.Budget.fixed || x.Plan.Leg.Route == nil || x.model.workflow != nil || x.model.unary != nil || x.OperationName() != operationGeneration {
		return false
	}
	route := x.Plan.Leg.Route
	if _, retry := route.Retry.Retries(classGuardrailBlocked); !retry && !slices.ContainsFunc(route.Fallbacks, func(f routing.Fallback) bool { return slices.Contains(f.On, classGuardrailBlocked) }) {
		return false
	}
	decisions, active := x.Accounting.guard.DuringAttempt()
	if !active {
		return false
	}
	blocked := false
	for _, decision := range decisions {
		if decision.Outcome == guardrail.FailedClosed {
			return false
		}
		if decision.Outcome == guardrail.Blocked {
			if decision.Phase != guardrail.Output && decision.Phase != guardrail.OutputStream {
				return false
			}
			blocked = true
		}
	}
	return blocked
}

func (x *Run) guardrailHeaders(h http.Header, streamed, trailers bool) {
	if !x.Identity.guardrailMetadata && !x.Accounting.responseMetadata {
		return
	}
	decisions := x.Accounting.guard.Evidence()
	if x.Accounting.guard.Engine == nil && len(decisions) == 0 {
		return
	}
	if streamed && !trailers && x.Accounting.guard.Engine != nil {
		h.Add("Trailer", "X-OLP-Guardrails")
	}
	values := []string{}
	for _, d := range decisions {
		if d.Outcome != guardrail.Passed && d.Outcome != guardrail.Skipped {
			values = append(values, d.GuardrailID+"@"+d.Revision+":"+string(d.Outcome))
		}
	}
	if len(values) > 0 {
		value := strings.Join(values, ",")
		if len(value) > 8192 {
			for len(values) > 0 && len(strings.Join(values, ",")) > 8192 {
				values = values[:len(values)-1]
			}
			value = strings.Join(values, ",")
		}
		h.Set("X-OLP-Guardrails", value)
	}
}

func (x *Run) GuardrailSurfaceGate(route *routing.Route) *fault.Error {
	if engine := x.Snapshot().GuardrailEngine(route.Slug, x.Caller.keyID); engine != nil {
		x.Accounting.guard.Engine = engine
		result, err := engine.Unavailable()
		x.Accounting.guard.Record(result.Decisions)
		if err != nil {
			return fault.Guardrail(err)
		}
	}
	return nil
}

func guardrailAuthorizer(s *Planner, x *Run) func(*routing.Route) *fault.Error {
	if x.Plan.authorize != nil {
		return x.Plan.authorize
	}
	return s.keyAuthorizer(x.Caller.authority)
}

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
