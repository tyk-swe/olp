package events

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tyk-swe/olp/internal/domain/ptr"
	"github.com/tyk-swe/olp/internal/platform/upstream"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

func PendingHTTP(env Envelope, fact AttemptFact) (*Deferred, json.RawMessage, error) {
	copyFact := fact
	copyFact.GenerationUsageDeferred = false
	copyFact.RecordEvidence(true)
	copyFact.Class = ""
	copyFact.Committed = false
	if fact.Interaction != nil {
		interaction := *fact.Interaction
		interaction.ClientState = usage.ClientUnobserved
		if interaction.UpstreamState == upstream.NotSent {
			interaction.UpstreamState = upstream.Accepted
		}
		copyFact.Interaction = &interaction
	}
	copyFact.UsageComplete, copyFact.BillingUncertain = false, true
	facts := append([]AttemptFact{}, env.Attempts...)
	if len(facts) > 0 && facts[len(facts)-1].Ordinal == fact.Ordinal {
		facts[len(facts)-1] = copyFact
	} else {
		facts = append(facts, copyFact)
	}
	pending := env
	pending.Attempts = facts
	event, err := UsageEvent(pending)
	if err != nil {
		return nil, nil, err
	}
	if event == nil {
		return nil, nil, errors.New("no event for deferred generation")
	}
	event.HTTPOutcomePending = true
	encoded, err := usage.Encode(event)
	if err != nil {
		return nil, nil, err
	}
	return &Deferred{event: event}, encoded, nil
}

type Deferred struct {
	event   *usage.Event
	localID string
}

func (owner *Deferred) Attach(resource *resources.Resource) error {
	if owner == nil || resource == nil {
		return errors.New("deferred generation HTTP owner is unavailable")
	}
	var metadata map[string]json.RawMessage
	if err := json.Unmarshal(resource.Metadata, &metadata); err != nil {
		return err
	}
	retained, err := usage.Decode(metadata["pending_usage"])
	if err != nil {
		return err
	}
	if retained.EventID != owner.event.EventID || retained.RequestID != owner.event.RequestID || retained.APIKeyID != owner.event.APIKeyID ||
		resource.APIKeyID != owner.event.APIKeyID || owner.event.ProviderID == nil || resource.ProviderID != *owner.event.ProviderID || len(retained.Attempts) != len(owner.event.Attempts) {
		return errors.New("deferred generation HTTP identity does not own the retained resource")
	}
	for index := range retained.Attempts {
		if retained.Attempts[index].ID != owner.event.Attempts[index].ID {
			return errors.New("deferred generation HTTP attempt identity does not own the retained resource")
		}
	}
	owner.localID = resource.ID
	return nil
}

func (r *Recorder) completeHTTP(owner *Deferred, env Envelope) {
	if owner == nil || owner.localID == "" || r.store == nil || len(env.Attempts) == 0 {
		return
	}
	last := &owner.event.Attempts[len(owner.event.Attempts)-1]
	fact := &env.Attempts[len(env.Attempts)-1]
	if fact.Ordinal != last.Ordinal || fact.ProviderID != last.ProviderID || fact.UpstreamModel != last.UpstreamModel || !fact.StartedAt.Equal(last.StartedAt) {
		r.log.Warn("deferred generation HTTP outcome has a different final attempt", "request_id", env.RequestID)
		return
	}
	completion := usage.HTTPCompletion{
		EventID: owner.event.EventID, RequestID: owner.event.RequestID, APIKeyID: owner.event.APIKeyID,
		RequestStartedAt: owner.event.RequestStartedAt, CompletedAt: env.CompletedAt,
		StatusCode: OptionalStatus(env.Status), ErrorClass: ptr.NonZero(env.ErrorClass),
		LatencyMS: Milliseconds(env.Duration), FirstByteMS: OptionalMilliseconds(env.FirstByte),
		BudgetBoundary: env.BudgetBoundary, PayloadCaptured: env.PayloadCaptured, PayloadOptedOut: env.PayloadOptedOut,
		Attempt: usage.HTTPAttemptCompletion{ID: last.ID, Ordinal: last.Ordinal, ProviderID: last.ProviderID, UpstreamModel: last.UpstreamModel,
			StartedAt: last.StartedAt, CompletedAt: fact.StartedAt.Add(max(fact.Duration, 0)), StatusCode: OptionalStatus(fact.Status),
			Committed: fact.Committed, LatencyMS: Milliseconds(fact.Duration), FirstByteMS: OptionalMilliseconds(fact.FirstByte)},
	}
	if fact.Class != ClassSuccess {
		completion.Attempt.ErrorClass = ptr.NonZero(fact.Class)
	}
	if fact.Interaction != nil {
		completion.Attempt.ClientState = fact.Interaction.ClientState
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := r.store.CompleteGenerationHTTP(ctx, owner.localID, completion); err != nil {
		r.log.Warn("deferred generation HTTP outcome not recorded", "request_id", env.RequestID, "error", err)
	}
}
