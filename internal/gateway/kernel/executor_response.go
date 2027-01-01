package kernel

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/export/capture"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/guardeval"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/reasoning"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/gateway/respcache"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/platform/egress"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
)

type modelStepAccounting struct {
	factEnd  int
	estimate int64
}

type Accounting struct {
	stepDispatched   bool
	firstByte        *time.Duration
	responseMetadata bool
	attemptCount     int
	attemptVendor    string
	attemptModel     string
	attemptRetry     int
	attemptStartedAt time.Time
	sensitive        egress.Sensitive

	recordOnce        sync.Once
	admissionOnce     sync.Once
	facts             []events.AttemptFact
	Failure           *fault.Error
	dispatched        bool
	holds             quota.Holds
	lease             *admission.Lease
	costGrowMu        sync.Mutex
	modelCosts        modelCostHolds
	sessionDebit      *workflow.Debit
	firstStep         *modelStepAccounting
	deferred          *events.Deferred
	capture           *capture.Collector
	captureResolution capture.Resolution
	reasoning         *reasoning.Session
	cache             *respcache.State
	guard             guardeval.State
}

type Settlement struct {
	Log      *slog.Logger
	Now      func() time.Time
	Refs     *refs.Service
	Runtime  Runtime
	business *telemetry.BusinessMetrics
	cache    *respcache.Service
	recorder *events.Recorder
	health   *health.Coordinator
}

// Finish emits the terminal envelope exactly once.
func (s *Settlement) Finish(x *Run, out *Outcome, status int) {
	s.finishContext(context.Background(), x, out, status)
}

func (s *Settlement) finishContext(ctx context.Context, x *Run, out *Outcome, status int) {
	x.Accounting.recordOnce.Do(func() {
		completedAt := s.Now()
		if x.Accounting.reasoning.Private() {
			x.Accounting.cache.Discard()
		}
		if out != nil {
			s.cache.Store(x.Accounting.cache, x.OperationName(), x.Accounting.facts, out.Completion, out.Err, status)
		}
		x.Bindings.finalizePinned()
		env := x.envelope(out, status, completedAt)
		s.recorder.Record(ctx, env, x.terminal(out))
	})
}

func (x *Run) envelope(out *Outcome, status int, completedAt time.Time) events.Envelope {
	env := x.attemptEnvelope(status, completedAt)
	env.Outcome = "failure"
	env.FirstByte = x.Accounting.firstByte
	env.Origin, env.ParentRequestID = x.lineage.origin, x.lineage.parent
	env.EvaluatorGuardrailID, env.GuardrailDecisions = x.lineage.evaluatorGuardrailID, x.Accounting.guard.Evidence()
	env.PayloadOptedOut = x.Accounting.captureResolution.OptedOut()
	x.Accounting.resolveEnvelope(&env, out)
	return env
}

func (x *Run) attemptEnvelope(status int, completedAt time.Time) events.Envelope {
	env := events.Envelope{
		SpanContext:          x.Identity.trace.SpanContext(),
		RequestID:            x.Identity.id,
		AccountingID:         x.Identity.accountingID(),
		ClientIP:             x.Identity.clientIP,
		Actor:                x.Caller.actor,
		KeyID:                x.Caller.keyID,
		AgentPrincipalID:     x.Caller.authority.DelegationAgentID,
		MemberPrincipalID:    x.Caller.authority.DelegationMemberID,
		DelegationPairDigest: x.Caller.authority.DelegationPairDigest,
		EndUserDigest:        x.Caller.endUserDigest,
		BudgetGroupID:        x.Caller.budgetGroupID,
		Attribution:          x.Caller.attribution,
		UserID:               x.Caller.userID,
		Family:               string(x.Identity.family),
		Mode:                 x.Input.mode,
		Operation:            x.OperationName(),
		Surface:              x.Identity.surfaceName(),
		Status:               status,
		StartedAt:            x.Identity.startedAt,
		CompletedAt:          completedAt,
		Duration:             completedAt.Sub(x.Identity.startedAt),
		Attempts:             x.Accounting.facts,
	}
	if x.Identity.release != nil {
		env.ReleaseSequence = x.Identity.release.Sequence
		if x.Identity.release.Snapshot() != nil {
			env.RuntimeGenerationID = x.Identity.release.Snapshot().Generation().ID
		}
	}
	if x.Plan.Leg.Route != nil {
		env.Route = x.Plan.named().Slug
		env.RouteRevisionID = x.Plan.named().RevisionID
	}
	return env
}

func (x *Accounting) resolveEnvelope(env *events.Envelope, out *Outcome) {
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

func (x *Run) terminal(out *Outcome) events.Terminal {
	t := events.Terminal{
		Snapshot: x.Snapshot(), Project: x.captureProject(), Trace: x.Identity.trace, QueueWait: x.Identity.permit.QueueWait(),
		Dispatched: x.Accounting.dispatched, Streaming: x.model.generation.parsed != nil && x.model.generation.parsed.Stream,
		Capture: x.Accounting.capture, Deferred: x.Accounting.deferred,
	}
	if x.Accounting.cache != nil {
		t.Cache = new(x.Accounting.cache.Observe())
	}
	if x.Accounting.capture != nil {
		t.Input = x.captureInput()
		t.Response = completionBody(out)
	}
	return t
}

func (x *Run) captureInput() oif.Document {
	if fact := x.Accounting.LastAttemptFact(); fact != nil {
		if document := x.preparation().factEvidence(fact).document; document.Valid() {
			return document
		}
	}
	if x.model.generation.parsed != nil {
		return x.model.generation.parsed.OIF().Document()
	}
	return oif.Document{}
}

func (x *Run) captureProject() string {
	if x.Caller.authority.ProjectID != nil {
		return *x.Caller.authority.ProjectID
	}
	if x.Plan.Leg.Route != nil && x.Plan.Leg.Route.ProjectID != nil {
		return *x.Plan.Leg.Route.ProjectID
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
