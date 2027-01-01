package events

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/export/capture"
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

func TestCaptureSurvivesCallerDisconnect(t *testing.T) {
	t.Parallel()
	manager := capture.NewManager(nil, nil, "", nil, nil)
	manager.SeedPoliciesForTest(capture.Policy{ID: "policy", Settings: capture.Settings{SampleRatio: "1", Include: []capture.Include{capture.Input}, MaxBytes: 65536, Enabled: true}})
	collector, _ := manager.Resolve("project", "route", "key", "", "request", false)
	input, err := oif.ParseJSON([]byte(`{"messages":[{"role":"user","content":"hi"}]}`), oif.Limits{MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	sink := &terminalSink{}
	NewRecorder(sink, nil, nil, nil).Record(ctx, Envelope{Route: "route"}, Terminal{Capture: collector, Input: input})
	if len(sink.received) != 1 || !sink.received[0].PayloadCaptured {
		t.Fatalf("payload not captured after the request context ended: %+v", sink.received)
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
