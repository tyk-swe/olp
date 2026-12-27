package kernel

import (
	"context"
	"errors"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

// attemptState tracks why an attempt context ended and what the attempt
// established about its upstream exchange.
type attemptState struct {
	parent            context.Context
	classifier        upstream.Classifier
	reason            atomic.Int32 // 1 first-byte deadline, 2 idle deadline, 3 stream cap
	dispatched        atomic.Bool  // request bytes may have reached the upstream
	connected         atomic.Bool
	notSent           atomic.Bool
	status            int  // the unsuccessful status the upstream answered with
	accepted          bool // the upstream answered with success
	settled           bool // the upstream's complete result arrived
	credentialRefused bool // classification before unresolved work becomes ambiguous
}

// trace supplies the dispatch evidence of a net/http request.
func (st *attemptState) trace() *httptrace.ClientTrace {
	trace := upstream.Trace(&st.dispatched)
	trace.GotConn = func(httptrace.GotConnInfo) { st.connected.Store(true) }
	return trace
}

// evidence is what the attempt has established about its upstream exchange.
func (st *attemptState) evidence() upstream.Evidence {
	return upstream.Evidence{Reached: st.dispatched.Load(), Status: st.status, Accepted: st.accepted, Settled: st.settled}
}

// rejected records the unsuccessful status the upstream answered with and
// classifies it together with the error its body stated.
func (st *attemptState) rejected(status int, stated *wire.UpstreamError) string {
	st.status = status
	e := st.evidence()
	e.Error = stated
	outcome := st.classifier.Classify(e)
	st.credentialRefused = outcome.CredentialRefused
	return string(outcome.Class)
}

// classify classifies an exchange that err ended: an in-band error the
// upstream stated, an interruption, or a broken or malformed transport.
func (st *attemptState) classify(err error, committed bool) string {
	e := st.evidence()
	e.Committed = committed
	if stated, ok := errors.AsType[*wire.UpstreamError](err); ok {
		e.Error = stated
	} else {
		e.Interrupted, e.Err = st.interrupted(err), err
	}
	outcome := st.classifier.Classify(e)
	st.credentialRefused = outcome.CredentialRefused
	return string(outcome.Class)
}

// interrupted reports why the gateway ended the exchange: the caller's
// cancellation or deadline, one of the attempt's own timers, or a failed
// write to the client.
func (st *attemptState) interrupted(err error) error {
	switch {
	case st.parent.Err() != nil:
		return st.parent.Err()
	case st.reason.Load() != 0:
		return context.DeadlineExceeded
	case errors.Is(err, fault.ErrClientWrite):
		return context.Canceled
	}
	return nil
}

// newFact opens the record of one attempt against one credential slot.
func (s *Settlement) newFact(x *Run, a routing.Attempt, slot routing.Slot, ordinal int, pinned ...*routing.Provider) events.AttemptFact {
	return s.newFactForRoute(x, a, slot, x.Plan.Leg.Route, ordinal, pinned...)
}

func (s *Settlement) newFactForRoute(x *Run, a routing.Attempt, slot routing.Slot, route *routing.Route, ordinal int, pinned ...*routing.Provider) events.AttemptFact {
	inputs := x.Pricing.routingInputs
	if !x.Pricing.cardPinned && s.Runtime != nil {
		// A retry can outlive the inputs used to plan the request. Resolve
		// its consumer's card from current inputs and retain it on the fact.
		inputs = s.Runtime.RoutingInputs()
		x.Pricing.routingInputs = inputs
	}
	startedAt := s.Now()
	fact := s.buildFactForRoute(x, a, slot, route, ordinal, startedAt, inputs, pinned...)
	x.Pricing.commitmentsAt = startedAt
	if ordinal > 0 {
		x.Accounting.attemptCount = ordinal
		x.Accounting.attemptVendor = a.VendorID
		x.Accounting.attemptModel = a.UpstreamModel
		x.Accounting.attemptStartedAt = startedAt
		x.Accounting.attemptRetry = 0
	}
	return fact
}

func (s *Settlement) buildFact(x *Run, a routing.Attempt, slot routing.Slot, ordinal int, startedAt time.Time, inputs *signals.Inputs, pinned ...*routing.Provider) events.AttemptFact {
	return s.buildFactForRoute(x, a, slot, x.Plan.Leg.Route, ordinal, startedAt, inputs, pinned...)
}

func (s *Settlement) buildFactForRoute(x *Run, a routing.Attempt, slot routing.Slot, route *routing.Route, ordinal int, startedAt time.Time, inputs *signals.Inputs, pinned ...*routing.Provider) events.AttemptFact {
	fact := events.AttemptFact{
		Prompt:   x.model.prompt,
		Strategy: a.Strategy, PolicyDigest: a.PolicyDigest, VendorID: a.VendorID, Price: a.Price,
		Discount:           a.Discount,
		Ordinal:            ordinal,
		TargetID:           a.TargetID,
		ProviderID:         a.ProviderID,
		ProviderRevisionID: a.ProviderRevisionID,
		UpstreamModel:      a.UpstreamModel,
		SlotID:             slot.ID,
		Mode:               x.Input.mode,
		StartedAt:          startedAt,
		Leg:                x.Plan.Leg.leg,
		Selector:           x.Plan.Leg.selector,
		Baseline:           x.Plan.Leg.baseline,
	}
	fact.Execution = x.Accounting.sessionDebit.Reference()
	pricing := Pricing{cardPinned: x.Pricing.cardPinned, cardRev: x.Pricing.cardRev, routingInputs: inputs}
	fact.CardRev, fact.CardPinned = pricing.resolveCardRevision(x.Caller.authority.ProjectID, x.Snapshot(), a.ProviderID, route, startedAt)
	provider, known := x.Snapshot().LookupProvider(a.ProviderID)
	source := provider.CredentialSource()
	if len(pinned) != 0 && pinned[0] != nil {
		source, known = pinned[0].CredentialSource, true
	}
	fact.CommitmentPinned = known
	if known {
		timeline := x.Snapshot()
		if s.Runtime != nil {
			if release := s.Runtime.Release(); release != nil {
				timeline = release.Snapshot()
			}
		}
		fact.Commitment = timeline.CommitmentAt(a.ProviderID, startedAt)
		if fact.Commitment != nil && fact.Commitment.ID == "" {
			fact.CommitmentPinned = false
		}
	}
	if known && source == "caller" && x.lineage.origin != "probe" {
		fact.CredentialSource = "caller"
		fact.BudgetExempt = x.CallerCostExempt()
	}
	x.recordEstimate(&fact, a)
	if slot.CredentialID != nil && fact.CredentialSource != "caller" {
		fact.CredentialID = *slot.CredentialID
	}
	if slot.CredentialVersion != nil && fact.CredentialSource != "caller" {
		fact.CredentialVersion = *slot.CredentialVersion
	}
	evidence := x.preparation().attemptEvidence(a)
	fact.GuardrailDecisions = evidence.guardrails
	if x.Plan.Strict() {
		fact.Interaction = strictInteractionEvidenceForRoute(x, route, a, evidence.planClass)
	}
	return fact
}

func strictInteractionEvidenceForRoute(x *Run, route *routing.Route, a routing.Attempt, planClass string) *usage.InteractionEvidence {
	native := func() *usage.InteractionEvidence {
		return &usage.InteractionEvidence{Fidelity: routing.FidelityStrict, PlanClass: "native_identity", UpstreamState: upstream.NotSent, ClientState: usage.ClientUnobserved}
	}
	switch x.Identity.family {
	case wire.GeminiInteractions, wire.GeminiLive:
		return native()
	case wire.Realtime, wire.NativeDuplex:
		if route == nil {
			return nil
		}
		var ok bool
		switch {
		case x.Identity.family == wire.NativeDuplex:
			_, ok = x.Snapshot().DuplexTemplate(route, a.TargetID)
		case x.Input.Mode() == "webrtc":
			_, ok = x.Snapshot().WebRTCTemplate(route, a.TargetID)
		default:
			_, ok = x.Snapshot().RealtimeTemplate(route, a.TargetID)
		}
		if ok {
			return native()
		}
		return nil
	case wire.Batch, wire.File, wire.AnthropicFile, wire.AnthropicBatch, wire.GeminiFile, wire.GeminiBatch, wire.CloudBatch:
		if route != nil {
			if _, ok := x.Snapshot().DurableTemplate(route, a.TargetID); ok {
				return native()
			}
		}
		return nil
	}
	if x.Input.strictServing != nil {
		if _, ok := x.Input.strictServing(a.TargetID); ok {
			return native()
		}
		return nil
	}
	if planClass != "" {
		return &usage.InteractionEvidence{Fidelity: routing.FidelityStrict, PlanClass: planClass, UpstreamState: upstream.NotSent, ClientState: usage.ClientUnobserved}
	}
	return nil
}

// rejectedFact records an attempt a quota refused. Nothing was sent, so the
// attempt carries no status and cannot have been billed by anyone.
func (s *Settlement) rejectedFact(x *Run, a routing.Attempt, slot routing.Slot, ordinal int, rejection *AttemptFailure) events.AttemptFact {
	fact := s.newFact(x, a, slot, ordinal)
	fact.AdmissionRefused = true
	fact.Class = rejection.class
	fact.Duration = s.Now().Sub(fact.StartedAt)
	if rejection.retryAfter > 0 {
		retry := rejection.retryAfter
		fact.RetryAfter = &retry
	}
	fact.RecordEvidence(false)
	return fact
}
