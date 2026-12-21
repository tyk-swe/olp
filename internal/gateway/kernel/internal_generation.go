package kernel

import (
	"cmp"
	"context"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/identity/consumer"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"net/http"
	"time"
)

type Member struct {
	UserID      string
	Preferences *routing.Preferences
	Document    []byte
	Admit       func(*routing.Route) *fault.Error
}

type MemberGeneration struct {
	server *Inference
	source incoming
	member Member
}

type MemberTrail struct {
	ID        string
	Route     string
	Elapsed   time.Duration
	Facts     []events.AttemptFact
	Decisions []routing.Decision
	Attempts  []routing.Attempt
}

func (s *Inference) MemberGeneration(r *http.Request, member Member) *MemberGeneration {
	var body *ingress.MeasuredBody
	if member.Document != nil {
		body = &ingress.MeasuredBody{Decoded: int64(len(member.Document))}
	}
	return &MemberGeneration{server: s, member: member, source: incoming{
		base: Identity{id: telemetry.RequestID(r.Context()), clientIP: consumer.ClientIP(r, s.Config.TrustedProxies), startedAt: s.Now(), release: s.Runtime.Release(), trace: telemetry.RequestFromContext(r.Context())},
		body: body,
	}}
}

func (g *MemberGeneration) ExpandPrompt(family wire.Format, doc oif.Document, model string, bindings []oif.Change) (ParsedRequest, *fault.Error) {
	return g.server.parsePromptDocument(g.source.base.release, g.source.body, family, doc, model, g.member.Admit, bindings)
}

func (g *MemberGeneration) Run(ctx context.Context, parsed ParsedRequest, emit func([]byte) error) (*Outcome, MemberTrail) {
	x := newRun(g.source, parsed.Request.Family, Principal{actor: "playground", userID: g.member.UserID}, lineage{origin: usage.OriginPlayground},
		initialPlan{
			plan:  RoutePlan{preferences: g.member.Preferences, Leg: RouteLeg{affinity: []byte(g.member.UserID)}},
			model: modelInput{prompt: parsed.Reference, generation: generationCall{parsed: parsed.Request, emit: emit}},
		})
	if x.Input.body != nil {
		x.Input.body.Decoded = max(x.Input.body.Decoded, parsed.Decoded)
	}
	out := g.execute(ctx, x)
	if x.Plan.named() == nil {
		return out, MemberTrail{ID: x.Identity.id}
	}
	return out, MemberTrail{
		ID: x.Identity.id, Route: x.Plan.named().Slug, Elapsed: g.server.Now().Sub(x.Identity.startedAt),
		Facts: x.Accounting.facts, Decisions: x.Plan.Leg.decisions, Attempts: x.Plan.Leg.attempts,
	}
}

func (g *MemberGeneration) execute(ctx context.Context, x *Run) *Outcome {
	s := g.server
	refuse := func(e *fault.Error) *Outcome {
		x.Accounting.Failure = e
		s.core.settle.Finish(x, nil, e.Status)
		return &Outcome{Err: e}
	}
	if e := s.core.plan.prepareInference(ctx, x, g.member.Admit); e != nil {
		return refuse(e)
	}
	x.Input.estimate = requestEstimate(x)
	if !s.Gate.Admit(ctx) {
		return refuse(fault.Overloaded)
	}
	defer s.Gate.Release(ctx)
	defer s.core.settle.SettleAdmission(ctx, x)
	if e := s.core.entry.reserveSystemBudgets(ctx, x); e != nil {
		return refuse(e)
	}
	out := s.execute(ctx, x)
	status := http.StatusOK
	if out.Err != nil && (x.model.generation.emit == nil || out.Err.Status > 0) {
		status = out.Err.Status
	}
	s.core.settle.Finish(x, out, status)
	return out
}

type ProbeAttempt struct {
	Unplanned *fault.Error
	Reached   bool
	Failed    bool
	Class     string
	Latency   time.Duration
}

func (s *Inference) ProbeGeneration(ctx context.Context, release *release.Release, route routing.Route, parsed *wire.Request) ProbeAttempt {
	x := newRun(s.core.entry.mintedRequest("", release), parsed.Family, Principal{actor: "system"},
		lineage{origin: usage.OriginProbe, priority: routing.PriorityLow},
		initialPlan{
			mode:  "unary",
			plan:  RoutePlan{historicalSnapshot: release.Snapshot().WithRoute(route), Leg: RouteLeg{Route: &route}},
			model: modelInput{generation: generationCall{parsed: parsed}},
		})
	x.bindPrimaryRoute(s.core.plan.planInference, nil, true)
	defer s.core.settle.SettleAdmission(ctx, x)
	if e := s.core.plan.planInference(ctx, x); e != nil {
		return ProbeAttempt{Unplanned: e}
	}
	x.Plan.Leg.budget, x.Plan.Budget.allowance = 1, 1
	if e := s.core.entry.reserveSystemBudgets(ctx, x); e != nil {
		s.core.settle.Finish(x, &Outcome{Err: e}, e.Status)
		return ProbeAttempt{}
	}
	out := s.execute(ctx, x)
	s.core.settle.Finish(x, out, cmp.Or(errorStatus(out.Err), 200))
	if !x.Accounting.dispatched || len(x.Accounting.facts) == 0 {
		return ProbeAttempt{}
	}
	fact := x.Accounting.facts[len(x.Accounting.facts)-1]
	return ProbeAttempt{Reached: true, Failed: out.Err != nil, Class: fact.Class, Latency: fact.Duration}
}

func errorStatus(e *fault.Error) int {
	if e == nil {
		return 0
	}
	return e.Status
}
