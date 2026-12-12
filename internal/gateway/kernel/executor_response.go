package kernel

import (
	"context"
	"net/http"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/quota"
)

// Finish emits the terminal envelope exactly once.
func (s *Settlement) Finish(x *Call, out *Outcome, status int) {
	s.finishContext(context.Background(), x, out, status)
}

func (s *Settlement) finishContext(ctx context.Context, x *Call, out *Outcome, status int) {
	x.recordOnce.Do(func() {
		completedAt := s.Now()
		if out != nil {
			s.cache.Store(x.cache, x.OperationName(), x.facts, out.Completion, out.Err, status)
		}
		x.finalizePinned()
		env := x.envelope(out, status, completedAt)
		s.recorder.Record(ctx, env, x.terminal(out))
	})
}

func (x *Call) envelope(out *Outcome, status int, completedAt time.Time) events.Envelope {
	env := x.attemptEnvelope(status, completedAt)
	env.Outcome = "failure"
	env.FirstByte = x.firstByte
	env.Origin, env.ParentRequestID = x.origin, x.parent
	env.EvaluatorGuardrailID, env.GuardrailDecisions = x.evaluatorGuardrailID, x.guard.Evidence()
	x.resolveEnvelope(&env, out)
	return env
}

func (x *Call) attemptEnvelope(status int, completedAt time.Time) events.Envelope {
	env := events.Envelope{
		SpanContext:          x.request.trace.SpanContext(),
		RequestID:            x.request.id,
		AccountingID:         x.request.accountingID(),
		ClientIP:             x.request.clientIP,
		Actor:                x.actor,
		KeyID:                x.keyID,
		AgentPrincipalID:     x.authority.DelegationAgentID,
		MemberPrincipalID:    x.authority.DelegationMemberID,
		DelegationPairDigest: x.authority.DelegationPairDigest,
		EndUserDigest:        x.endUserDigest,
		BudgetGroupID:        x.budgetGroupID,
		Attribution:          x.attribution,
		UserID:               x.userID,
		Family:               string(x.request.family),
		Mode:                 x.mode,
		Operation:            x.OperationName(),
		Surface:              x.surfaceName(),
		Status:               status,
		StartedAt:            x.request.startedAt,
		CompletedAt:          completedAt,
		Duration:             completedAt.Sub(x.request.startedAt),
		Attempts:             x.facts,
	}
	if x.request.release != nil {
		env.ReleaseSequence = x.request.release.Sequence
		if x.request.release.Snapshot() != nil {
			env.RuntimeGenerationID = x.request.release.Snapshot().Generation().ID
		}
	}
	if x.Route != nil {
		env.Route = x.named().Slug
		env.RouteRevisionID = x.named().RevisionID
	}
	return env
}

func (x *Call) resolveEnvelope(env *events.Envelope, out *Outcome) {
	env.Usage = x.usage()
	switch {
	case out != nil && out.Err != nil:
		env.ErrorClass = out.Err.Code
		env.BudgetBoundary = quota.BudgetBoundary(out.Err)
	case out == nil && x.Failure != nil:
		env.ErrorClass = x.Failure.Code
		env.BudgetBoundary = quota.BudgetBoundary(x.Failure)
	}
	if out != nil {
		env.Committed = out.Committed
		switch {
		case out.Cancelled:
			env.Outcome = "cancelled"
			env.Status = 0
		case out.Err == nil:
			env.Outcome = "success"
		}
	}
}

func (x *Call) terminal(out *Outcome) events.Terminal {
	t := events.Terminal{
		Snapshot: x.Snapshot(), Project: x.captureProject(), Trace: x.request.trace, QueueWait: x.request.permit.QueueWait(),
		Dispatched: x.dispatched, Streaming: x.generation.parsed != nil && x.generation.parsed.Stream,
		Capture: x.capture, Deferred: x.deferred,
	}
	if x.cache != nil {
		t.Cache = new(x.cache.Observe())
	}
	if x.capture != nil {
		t.Input = x.captureInput()
		t.Response = completionBody(out)
	}
	return t
}

func (x *Call) captureInput() oif.Document {
	if fact := x.LastAttemptFact(); fact != nil {
		if document := x.preparation().factEvidence(fact).document; document.Valid() {
			return document
		}
	}
	if x.generation.parsed != nil {
		return x.generation.parsed.OIF().Document()
	}
	return oif.Document{}
}

func (x *Call) captureProject() string {
	if x.authority.ProjectID != nil {
		return *x.authority.ProjectID
	}
	if x.Route != nil && x.Route.ProjectID != nil {
		return *x.Route.ProjectID
	}
	return ""
}

func completionBody(out *Outcome) []byte {
	if out == nil || out.Completion == nil || len(out.Completion.Body) == 0 {
		return nil
	}
	return out.Completion.Body
}

// inBandStatus is the status an in-band stream failure presents to the
// client, as if the upstream had answered with it.
func inBandStatus(class string) int {
	switch class {
	case classContextWindow, ClassUpstreamClient, classContentFilter:
		return http.StatusBadRequest
	case ClassCredential:
		return http.StatusUnauthorized
	case classRateLimit:
		return http.StatusTooManyRequests
	case ClassTimeout:
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}
