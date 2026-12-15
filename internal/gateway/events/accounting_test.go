package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/resources"
	"github.com/tyk-swe/olp/internal/usage"
)

func TestWorkflowRetryAccounting(t *testing.T) {
	t.Parallel()
	dispatch := uuid.NewString()
	env := Envelope{AccountingID: uuid.NewString(), KeyID: "key", Route: "route", RuntimeGenerationID: "generation", Attempts: []AttemptFact{
		{ProviderID: "failed", Status: 503, Class: "timeout", Duration: -time.Second, UsageObserved: true, Usage: &wire.Usage{InputTokens: 99}},
		{
			ProviderID:    "served",
			Status:        200,
			Class:         ClassSuccess,
			Retry:         1,
			Committed:     true,
			UsageObserved: true,
			UsageComplete: true,
			Usage:         &wire.Usage{InputTokens: 8, OutputTokens: 5, ReasoningTokens: new(int64(3))},
			Execution:     &usage.ExecutionReference{RunID: uuid.NewString(), DispatchID: dispatch},
		},
	}}
	render := func() *usage.Event {
		t.Helper()
		event, err := UsageEvent(env)
		if err != nil || event == nil || len(event.Attempts) != 2 {
			t.Fatalf("event %+v, error %v", event, err)
		}
		return event
	}
	event, replay := render(), render()
	first, last := event.Attempts[0], event.Attempts[1]
	if event.EventID != replay.EventID ||
		first.ID != replay.Attempts[0].ID ||
		first.ID == dispatch ||
		last.ID != dispatch ||
		first.Ordinal != 1 ||
		last.Ordinal != 2 {
		t.Fatalf("unstable replay identities %+v %+v", event, replay)
	}
	if first.ErrorClass == nil ||
		*first.ErrorClass != "timeout" ||
		first.CompletedAt.Before(first.StartedAt) ||
		first.LatencyMS != 0 ||
		last.ErrorClass != nil ||
		*last.Routing.Retry != 1 {
		t.Fatalf("retry history %+v", event.Attempts)
	}
	if *event.ProviderID != "served" ||
		!event.Committed ||
		!event.UsageComplete ||
		*event.InputTokens != 8 ||
		*event.OutputTokens != 5 ||
		*last.Routing.StreamedOutputTokens != 2 {
		t.Fatalf("serving usage %+v", event)
	}
}

type terminalSink struct{ received []Envelope }

func (s *terminalSink) Terminal(e Envelope) { s.received = append(s.received, e) }

func TestKeylessTerminalAttribution(t *testing.T) {
	t.Parallel()
	sink := &terminalSink{}
	recorder := NewRecorder(&AccountingSink{Next: sink}, nil, nil, nil)
	env := Envelope{
		Origin:               usage.OriginProbe,
		KeyID:                "key",
		AgentPrincipalID:     "agent",
		MemberPrincipalID:    "member",
		EndUserDigest:        "user",
		DelegationPairDigest: "pair",
		Route:                "route",
		RuntimeGenerationID:  "generation",
		FirstByte:            new(time.Second),
	}
	recorder.Record(t.Context(), env, Terminal{Cache: &CacheObservation{Result: "bypass"}})
	if len(sink.received) != 1 {
		t.Fatal(sink.received)
	}
	got := sink.received[0]
	if got.KeyID+got.AgentPrincipalID+got.MemberPrincipalID+got.EndUserDigest+got.DelegationPairDigest != "" || got.CacheResult != "bypass" {
		t.Fatalf("probe attribution %+v", got)
	}
	event, err := UsageEvent(got)
	if err != nil || event == nil || event.ProviderID != nil || event.FirstByteMS != nil || event.UsageComplete {
		t.Fatalf("unattempted probe %+v %v", event, err)
	}
}

func TestAccountingExcludesUnownedAndDeferredRequests(t *testing.T) {
	t.Parallel()
	for _, env := range []Envelope{
		{Route: "r", RuntimeGenerationID: "g"},
		{KeyID: "k", RuntimeGenerationID: "g"},
		{KeyID: "k", Route: "r"},
		{
			KeyID:               "k",
			Route:               "r",
			RuntimeGenerationID: "g",
			Attempts:            []AttemptFact{{}, {GenerationUsageDeferred: true}},
		},
	} {
		if event, err := UsageEvent(env); event != nil || err != nil {
			t.Fatalf("unexpected billing for %+v, got %+v %v", env, event, err)
		}
	}
}

func TestAttemptBillingEvidence(t *testing.T) {
	t.Parallel()
	tokens := &wire.Usage{InputTokens: 4, OutputTokens: 2, ReasoningTokens: new(int64(9))}
	for _, fact := range []AttemptFact{
		{Usage: tokens, UsageComplete: true},
		{Usage: tokens, UsageObserved: true, UsageComplete: true, TokenlessUsage: true},
	} {
		got := AttemptUsage(&fact, "generation")
		if got.InputTokens != nil || got.OutputTokens != nil || got.Evidence.Observed() != fact.UsageObserved || !got.Evidence.Complete() {
			t.Fatalf("unexpected evidence %+v", got)
		}
	}
	for _, operation := range []string{"generation", "embeddings"} {
		a, err := UsageAttempt(Envelope{
			Operation: operation,
			Attempts:  []AttemptFact{{Usage: tokens, UsageObserved: true, Class: ClassCacheHit, Status: 304}},
		}, 0)
		if err != nil {
			t.Fatal(err)
		}
		streamed := a.Routing.StreamedOutputTokens
		if a.ErrorClass != nil || operation == "embeddings" && streamed != nil || operation == "generation" && (streamed == nil || *streamed != 0) {
			t.Fatalf("%s routing %+v", operation, a.Routing)
		}
	}
}

type completions struct {
	ids      []string
	outcomes []usage.HTTPCompletion
}

func (c *completions) CompleteGenerationHTTP(_ context.Context, id string, out usage.HTTPCompletion) error {
	c.ids = append(c.ids, id)
	c.outcomes = append(c.outcomes, out)
	return nil
}

func TestDeferredHTTPCompletesOnlyItsOwnGeneration(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0).UTC()
	fact := AttemptFact{
		Ordinal:                 1,
		ProviderID:              uuid.NewString(),
		ProviderRevisionID:      uuid.NewString(),
		UpstreamModel:           "model",
		StartedAt:               now,
		GenerationUsageDeferred: true,
		Status:                  200,
		Class:                   ClassSuccess,
		Committed:               true,
	}
	env := Envelope{
		AccountingID:        uuid.NewString(),
		KeyID:               uuid.NewString(),
		RuntimeGenerationID: uuid.NewString(),
		StartedAt:           now,
		CompletedAt:         now.Add(time.Second),
		Duration:            time.Second,
		Route:               "route",
		Operation:           "generation",
		Surface:             "openai",
		Status:              200,
		Attempts:            []AttemptFact{fact},
	}
	owner, encoded, err := PendingHTTP(env, fact)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := usage.Decode(encoded)
	if err != nil ||
		!pending.HTTPOutcomePending ||
		len(pending.Attempts) != 1 ||
		pending.Attempts[0].Committed ||
		!pending.Attempts[0].Usage.Evidence.Uncertain() {
		t.Fatal(pending, err)
	}
	metadata, err := json.Marshal(map[string]json.RawMessage{"pending_usage": encoded})
	if err != nil {
		t.Fatal(err)
	}
	resource := resources.Resource{ID: "local", APIKeyID: env.KeyID, ProviderID: fact.ProviderID, Metadata: metadata}
	foreign := resource
	foreign.APIKeyID = uuid.NewString()
	if err := owner.Attach(&foreign); err == nil {
		t.Fatal("attached another owner's resource")
	}
	store := new(completions)
	recorder := NewRecorder(new(terminalSink), nil, store, slog.New(slog.DiscardHandler))
	terminal := Terminal{Deferred: owner}
	recorder.Record(t.Context(), env, terminal)
	if err := owner.Attach(&resource); err != nil {
		t.Fatal(err)
	}
	mismatch := env
	mismatch.Attempts = []AttemptFact{fact}
	mismatch.Attempts[0].StartedAt = now.Add(time.Millisecond)
	recorder.Record(t.Context(), mismatch, terminal)
	recorder.Record(t.Context(), env, terminal)
	if len(store.outcomes) != 1 || store.ids[0] != resource.ID {
		t.Fatal(store.ids)
	}
	got := store.outcomes[0]
	if got.EventID != pending.EventID || got.Attempt.ID != pending.Attempts[0].ID || !got.Attempt.Committed || *got.StatusCode != 200 || got.LatencyMS != 1000 {
		t.Fatal(got)
	}
}

func TestObservedCountersOverrideTransportUncertainty(t *testing.T) {
	t.Parallel()
	for _, complete := range []bool{false, true} {
		fact := AttemptFact{TokenlessUsage: true}
		fact.ObserveUsage(&wire.Usage{InputTokens: 7, OutputTokens: 2}, complete)
		fact.RecordEvidence(complete)
		observed := AttemptUsage(&fact, "generation")
		if !observed.Evidence.Observed() || observed.Evidence.Complete() != complete || observed.Evidence.Uncertain() == complete || observed.InputTokens == nil || *observed.InputTokens != 7 {
			t.Fatalf("complete %t usage %+v", complete, observed)
		}
	}
}
