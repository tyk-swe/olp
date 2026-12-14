package kernel

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/ingress"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
)

func (s *Inference) admitCacheAware(ctx context.Context, x *Run, authority *keyauthority.Authority, estimate int64, ttl time.Duration, hold quota.CostReservation) *fault.Error {
	var dialect oif.Identity
	if x.model.unary != nil {
		dialect = x.model.unary.dialect.Identity
	}
	request := respcache.Request{
		Route: x.Plan.Leg.Route, Named: x.Plan.named(), Snapshot: x.Snapshot(), Attempts: x.Plan.Leg.attempts,
		Authority: x.Caller.authority, Guards: x.Accounting.guard.Engine, Document: x.model.requestDocument(),
		Parsed: x.model.generation.parsed, Family: x.Identity.family, Dialect: dialect, Headers: x.Input.semantics.semanticHeaders, Query: x.Input.semantics.semanticQuery,
		Origin: x.lineage.origin, Project: x.captureProject(), KeyID: x.Caller.keyID, AccountingID: x.Identity.accountingID,
		Operation: x.OperationName(), Surface: x.Identity.surfaceName(), ClientSurface: x.Identity.clientSurface(), Mode: x.Input.mode,
		LimitRoute: x.limitRoute(), Directives: x.Identity.cacheDirectives, Skip: x.model.workflow != nil || x.model.prompt != nil,
		Stateful: x.callerCredential != nil || x.Bindings.providerState || x.model.generation.resources != nil || x.model.generation.continuation != nil,
		Unary:    x.model.unary != nil, Now: s.Now, Prepare: x.prepareCacheDocument,
		CheckParallel: func(ctx context.Context) (*respcache.ParallelInput, error) {
			parallel := s.executor.startParallel(ctx, x, func() {})
			if parallel == nil {
				return nil, nil
			}
			defer parallel.Cancel()
			if err := parallel.Join(true); err != nil {
				return nil, err
			}
			return &respcache.ParallelInput{Engine: x.Accounting.guard.Engine, Input: x.Accounting.guard.Input}, nil
		},
		Embed: func(ctx context.Context, route *routing.Route, authority keyauthority.Authority, body []byte) ([]byte, events.AttemptFact, error) {
			return s.runCacheEmbedding(ctx, x, route, authority, body)
		},
		RateCard: x.attemptCardRevision, Committed: x.committed,
	}
	state, failure := s.settle.cache.Initialize(request)
	if failure != nil {
		return failure
	}
	x.Accounting.cache = state
	lease, failure := s.settle.cache.Admit(ctx, state, request, authority, estimate, ttl, hold, s.Admission)
	x.Accounting.lease = lease
	return failure
}

func (x *Run) prepareCacheDocument(provider *routing.Provider, attempt routing.Attempt) (oif.Document, *fault.Error) {
	if x.model.unary != nil {
		plan, err := x.preparation().unaryPlan(provider, attempt.TargetID, attempt.UpstreamModel)
		if err != nil {
			return oif.Document{}, fault.Request(err)
		}
		document, err := ingress.ParseJSON(plan.Body(), x.model.unary.source.Document().Limits())
		if err != nil {
			return oif.Document{}, fault.Request(err)
		}
		return document, nil
	}
	prepared, err := x.preparation().generationRequest(provider, attempt.TargetID, attempt.UpstreamModel)
	if err != nil {
		return oif.Document{}, fault.Request(err)
	}
	x.Accounting.guard.Input = prepared.guardrailSegments
	return prepared.document, nil
}

func (s *Inference) runCacheEmbedding(ctx context.Context, parent *Run, route *routing.Route, authority keyauthority.Authority, body []byte) ([]byte, events.AttemptFact, error) {
	caller := Principal{actor: parent.Caller.actor, keyID: parent.Caller.keyID, authority: authority, attribution: parent.Caller.attribution, endUserDigest: parent.Caller.endUserDigest, budgetGroupID: parent.Caller.budgetGroupID}
	x := newRun(s.entry.mintedRequest("", parent.Identity.release), wire.Embeddings, caller,
		lineage{origin: usage.OriginCacheEmbedding, parent: parent.Identity.accountingID(), priority: parent.lineage.priority},
		initialPlan{mode: "unary", plan: RoutePlan{Leg: RouteLeg{Route: route}}})
	var out *Outcome
	defer func() {
		parent.Accounting.cache.NoteEmbeddingDispatch(x.Accounting.dispatched)
		status := http.StatusOK
		if out == nil {
			status = 500
		} else if out.Err != nil {
			status = out.Err.Status
		}
		s.settle.Finish(x, out, status)
		s.settle.SettleAdmission(context.WithoutCancel(ctx), x)
	}()
	x.Input.body = &ingress.MeasuredBody{Decoded: int64(len(body))}
	raw, executed, err := s.executeEmbeddingCall(ctx, x, route, body, s.plan.keyAuthorizer(x.Caller.authority))
	if err != nil {
		return nil, events.AttemptFact{}, err
	}
	out = executed
	if out.Err != nil {
		return nil, events.AttemptFact{}, out.Err
	}
	if len(x.Accounting.facts) == 0 {
		return nil, events.AttemptFact{}, errors.New("missing embedding provenance")
	}
	return raw, x.Accounting.facts[len(x.Accounting.facts)-1], nil
}

func (s *Inference) recordCacheHit(x *Run) {
	x.Accounting.facts = append(x.Accounting.facts, x.Accounting.cache.HitFact(x.Plan.Leg.attempts[0], x.Input.mode, s.Now()))
	x.Plan.Budget.mirrors = false
}

func (s *Inference) replayCache(ctx context.Context, x *Run) *Outcome {
	s.recordCacheHit(x)
	fact := &x.Accounting.facts[len(x.Accounting.facts)-1]
	defer func() { fact.Duration = s.Now().Sub(fact.StartedAt) }()
	if !x.model.generation.parsed.Stream {
		return &Outcome{Completion: x.Accounting.cache.Completion()}
	}
	committed, err := x.Accounting.cache.Replay(ctx, func(frame []byte) error {
		fact.Committed = true
		if err := x.model.generation.emit(frame); err != nil {
			return err
		}
		if x.Accounting.capture != nil {
			x.Accounting.capture.CaptureStreamFrame(x.Identity.family, frame)
		}
		return nil
	})
	if err != nil {
		return &Outcome{Err: (&AttemptFailure{class: ClassCancelled}).Fault(), Committed: committed, Cancelled: true}
	}
	return &Outcome{Committed: true}
}
