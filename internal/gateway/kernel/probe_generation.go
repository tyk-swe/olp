package kernel

import (
	"cmp"
	"context"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

type ProbeAttempt struct {
	Unplanned *fault.Error
	Reached   bool
	Failed    bool
	Class     string
	Latency   time.Duration
}

func (s *Inference) ProbeGeneration(ctx context.Context, release *release.Release, route routing.Route, parsed *wire.Request) ProbeAttempt {
	x := newRun(s.entry.mintedRequest("", release), parsed.Family, Principal{actor: "system"},
		lineage{origin: usage.OriginProbe, priority: routing.PriorityLow},
		initialPlan{
			mode:  "unary",
			plan:  RoutePlan{historicalSnapshot: release.Snapshot().WithRoute(route), Leg: RouteLeg{Route: &route}},
			model: modelInput{generation: generationCall{parsed: parsed}},
		})
	x.bindPrimaryRoute(s.plan.planInference, nil, true)
	defer s.settle.SettleAdmission(ctx, x)
	if e := s.plan.planInference(ctx, x); e != nil {
		return ProbeAttempt{Unplanned: e}
	}
	x.Plan.Leg.budget, x.Plan.Budget.allowance = 1, 1
	if e := s.entry.reserveSystemBudgets(ctx, x); e != nil {
		s.settle.Finish(x, &Outcome{Err: e}, e.Status)
		return ProbeAttempt{}
	}
	out := s.execute(ctx, x)
	s.settle.Finish(x, out, cmp.Or(errorStatus(out.Err), 200))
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
