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

func (s *Inference) admitCacheAware(ctx context.Context, x *Call, authority *keyauthority.Authority, estimate int64, ttl time.Duration, hold quota.CostReservation) *fault.Error {
	var dialect oif.Identity
	if x.unary != nil {
		dialect = x.unary.dialect.Identity
	}
	request := respcache.Request{
		Route: x.Route, Named: x.named(), Snapshot: x.Snapshot(), Attempts: x.attempts,
		Authority: x.authority, Guards: x.guard.Engine, Document: x.requestDocument(),
		Parsed: x.generation.parsed, Family: x.request.family, Dialect: dialect, Headers: x.semanticHeaders, Query: x.semanticQuery,
		Origin: x.origin, Project: x.captureProject(), KeyID: x.keyID, AccountingID: x.request.accountingID,
		Operation: x.OperationName(), Surface: x.surfaceName(), ClientSurface: x.clientSurface(), Mode: x.mode,
		LimitRoute: x.limitRoute(), Directives: x.request.cacheDirectives, Skip: x.workflow != nil || x.prompt != nil,
		Stateful: x.callerCredential != nil || x.providerState || x.generation.resources != nil || x.generation.continuation != nil,
		Unary:    x.unary != nil, Now: s.Now, Prepare: x.prepareCacheDocument,
		CheckParallel: func(ctx context.Context) (*respcache.ParallelInput, error) {
			parallel := s.executor.startParallel(ctx, x, func() {})
			if parallel == nil {
				return nil, nil
			}
			defer parallel.Cancel()
			if err := parallel.Join(true); err != nil {
				return nil, err
			}
			return &respcache.ParallelInput{Engine: x.guard.Engine, Input: x.guard.Input}, nil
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
	x.cache = state
	lease, failure := s.settle.cache.Admit(ctx, state, request, authority, estimate, ttl, hold, s.Admission)
	x.lease = lease
	return failure
}

func (x *Call) prepareCacheDocument(provider *routing.Provider, attempt routing.Attempt) (oif.Document, *fault.Error) {
	if x.unary != nil {
		plan, err := x.unaryPlan(provider, attempt.TargetID, attempt.UpstreamModel)
		if err != nil {
			return oif.Document{}, fault.Request(err)
		}
		document, err := oif.ParseJSON(plan.Body(), x.unary.source.Document().Limits())
		if err != nil {
			return oif.Document{}, fault.Request(err)
		}
		return document, nil
	}
	prepared, err := x.generationRequest(provider, attempt.TargetID, attempt.UpstreamModel)
	if err != nil {
		return oif.Document{}, fault.Request(err)
	}
	x.guard.Input = prepared.guardrailSegments
	return prepared.document, nil
}

func (s *Inference) runCacheEmbedding(ctx context.Context, parent *Call, route *routing.Route, authority keyauthority.Authority, body []byte) ([]byte, events.AttemptFact, error) {
	caller := callIdentity{actor: parent.actor, keyID: parent.keyID, authority: authority, attribution: parent.attribution, endUserDigest: parent.endUserDigest, budgetGroupID: parent.budgetGroupID}
	x := newCall(s.entry.mintedRequest("", parent.request.release), wire.Embeddings, caller,
		callLineage{origin: usage.OriginCacheEmbedding, parent: parent.request.accountingID(), priority: parent.priority},
		callWork{mode: "unary", routeLeg: routeLeg{Route: route}})
	var out *Outcome
	defer func() {
		parent.cache.NoteEmbeddingDispatch(x.dispatched)
		status := http.StatusOK
		if out == nil {
			status = 500
		} else if out.Err != nil {
			status = out.Err.Status
		}
		s.settle.Finish(x, out, status)
		s.settle.SettleAdmission(context.WithoutCancel(ctx), x)
	}()
	x.body = &ingress.MeasuredBody{Decoded: int64(len(body))}
	raw, executed, err := s.executeEmbeddingCall(ctx, x, route, body, s.plan.keyAuthorizer(x.authority))
	if err != nil {
		return nil, events.AttemptFact{}, err
	}
	out = executed
	if out.Err != nil {
		return nil, events.AttemptFact{}, out.Err
	}
	if len(x.facts) == 0 {
		return nil, events.AttemptFact{}, errors.New("missing embedding provenance")
	}
	return raw, x.facts[len(x.facts)-1], nil
}

func (s *Inference) recordCacheHit(x *Call) {
	x.facts = append(x.facts, x.cache.HitFact(x.attempts[0], x.mode, s.Now()))
	x.mirrors = false
}

func (s *Inference) replayCache(ctx context.Context, x *Call) *Outcome {
	s.recordCacheHit(x)
	fact := &x.facts[len(x.facts)-1]
	defer func() { fact.Duration = s.Now().Sub(fact.StartedAt) }()
	if !x.generation.parsed.Stream {
		return &Outcome{Completion: x.cache.Completion()}
	}
	committed, err := x.cache.Replay(ctx, func(frame []byte) error {
		fact.Committed = true
		if err := x.generation.emit(frame); err != nil {
			return err
		}
		if x.capture != nil {
			x.capture.CaptureStreamFrame(x.request.family, frame)
		}
		return nil
	})
	if err != nil {
		return &Outcome{Err: (&AttemptFailure{class: ClassCancelled}).Fault(), Committed: committed, Cancelled: true}
	}
	return &Outcome{Committed: true}
}
