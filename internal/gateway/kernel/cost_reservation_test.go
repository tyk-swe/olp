package kernel

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage/rates"
)

func costPrice() *rates.RoutingPrice {
	return rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("10")},
	}})
}

func costExecution(t *testing.T, body string, family wire.Format, budget int, attempts ...routing.Attempt) *Run {
	t.Helper()
	parsed, err := protocols.Parse(family, []byte(body), "team-chat")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := &routing.Snapshot{Providers: map[string]routing.Provider{}}
	for index := range attempts {
		id := uuid.NewString()
		attempts[index].ProviderID, attempts[index].TargetID = id, uuid.NewString()
		if attempts[index].UpstreamModel == "" {
			attempts[index].UpstreamModel = "model-a"
		}
		snapshot.Providers[id] = routing.Provider{
			ID:       id,
			Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1", AuthMode: "none"},
			Slots:    []routing.Slot{{ID: uuid.NewString(), Enabled: true}},
		}
	}
	return &Run{
		Identity: Identity{}.identify(family, "", "", ""),
		Plan: RoutePlan{historicalSnapshot: snapshot.ReadOnly(), Leg: RouteLeg{Route: &routing.Route{Slug: "team-chat", Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}},
			attempts: attempts, budget: budget}}, model: modelInput{generation: generationCall{parsed: parsed}},
	}
}

func budgeted() authority.Authority {
	return admissionAuthority(authority.KeyPolicy{DailyCostLimit: new("5.00")})
}

func TestPreparationFollowsSourceChanges(t *testing.T) {
	for _, transformed := range []bool{false, true} {
		name := "direct"
		if transformed {
			name = "transformed"
		}
		t.Run(name, func(t *testing.T) {
			x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"first"}],"max_tokens":8}`, wire.Chat, 1, routing.Attempt{})
			attempt := x.Plan.Leg.attempts[0]
			provider := x.Snapshot().Provider(attempt.ProviderID)
			provider.Kind, provider.ProfileID = "openai_compatible", "compatible-chat"
			if transformed {
				engine, err := guardrails.Compile(
					[]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: guardrail.Input, Action: guardrail.Redact}},
					map[string]guardrails.Revision{"revision": {ID: "revision", GuardrailID: "guard", Type: "builtin.regex", Configuration: json.RawMessage(`{"rules":[{"id":"redact","pattern":"first|second","replacement":"filtered"}]}`), TimeoutMS: 1000, OnError: guardrail.FailClosed}},
				)
				if err != nil {
					t.Fatal(err)
				}
				x.Accounting.guard.Engine, x.Accounting.guard.Context = engine, t.Context()
			}
			assertRequest := func(want string, reply int64) {
				t.Helper()
				if _, err := x.preparation().prepareCandidate(&provider, attempt.TargetID, attempt.UpstreamModel); err != nil {
					t.Fatal(err)
				}
				prepared, err := x.preparation().generationRequest(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil {
					t.Fatal(err)
				}
				value, _ := prepared.document.Lookup("/messages/0/content")
				text, _ := value.Text()
				if text != want {
					t.Fatalf("prepared input = %q, want %q", text, want)
				}
				admitted, err := x.preparation().attemptEstimate(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil || admitted.Reply != reply {
					t.Fatalf("admitted reply = %d, error = %v, want %d", admitted.Reply, err, reply)
				}
			}
			first, second := "first", "second"
			if transformed {
				first, second = "filtered", "filtered"
			}
			assertRequest(first, 8)
			next, err := protocols.Parse(wire.Chat, []byte(`{"model":"team-chat","messages":[{"role":"user","content":"second"}],"max_tokens":16}`), "team-chat")
			if err != nil {
				t.Fatal(err)
			}
			x.model.generation.parsed = next
			assertRequest(second, 16)
		})
	}
}

func TestCommittedRespectsRequestStartTime(t *testing.T) {
	t.Parallel()
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1, routing.Attempt{Price: costPrice()})
	attempt := x.Plan.Leg.attempts[0]
	snapshot := x.Snapshot().Clone()
	provider := snapshot.Providers[attempt.ProviderID]
	provider.Commitment = &routing.Commitment{ID: "commit-1", EffectiveAt: &start, EndsAt: &end}
	snapshot.Providers[provider.ID] = provider
	x.Plan.historicalSnapshot = snapshot.ReadOnly()

	x.Identity.startedAt = start.Add(time.Hour)
	if bound := x.attemptBounds(attempt).Cost; !bound.IsZero() {
		t.Fatalf("attemptCostBound during historical commitment = %s, want 0", bound)
	}
	x.Identity.startedAt = end.Add(time.Hour)
	if bound := x.attemptBounds(attempt).Cost; bound.IsZero() {
		t.Fatal("attemptCostBound after commitment window = 0, want positive cost bound")
	}

	x.Identity.startedAt = start.Add(time.Hour)
	now := end.Add(time.Hour)
	s := &Planner{Now: func() time.Time { return now }}
	if hold := s.costReservation(x, x.admissionLimits(budgeted())); hold.Amount == "" {
		t.Fatal("costReservation after commitment window expired = empty, want positive reservation")
	}
	now = start.Add(2 * time.Hour)
	if hold := s.costReservation(x, x.admissionLimits(budgeted())); hold.Amount != "" {
		t.Fatalf("costReservation during active commitment = %+v, want empty", hold)
	}
}
