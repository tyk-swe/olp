package kernel

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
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

type blockingCostStore struct {
	block       atomic.Bool
	enteredOnce sync.Once
	entered     chan struct{}
	release     chan struct{}
	inFlight    atomic.Int64
	maxInFlight atomic.Int64
}

func (s *blockingCostStore) Pipeline(ctx context.Context, cmds ...[]string) ([]any, error) {
	replies := make([]any, len(cmds))
	for i, cmd := range cmds {
		reply, err := s.Do(ctx, cmd...)
		if err != nil {
			return nil, err
		}
		replies[i] = reply
	}
	return replies, nil
}

func (s *blockingCostStore) Do(ctx context.Context, a ...string) (any, error) {
	key := a[3]
	if !strings.HasSuffix(key, ":rate") && s.block.Load() {
		cur := s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		for {
			prev := s.maxInFlight.Load()
			if cur <= prev || s.maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		s.enteredOnce.Do(func() { close(s.entered) })
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if !strings.HasSuffix(key, ":rate") {
		return []any{int64(1), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
	}
	return []any{int64(2), int64(1), "ok", int64(0), int64(1), int64(0)}, nil
}

func TestReserveRetainedCostForEntryReleasesRunMutex(t *testing.T) {
	t.Parallel()
	store := &blockingCostStore{
		entered: make(chan struct{}),
		release: make(chan struct{}),
	}
	runner, err := scripts.NewRunner(store, "quota")
	if err != nil {
		t.Fatal(err)
	}
	adm := quota.NewAdmission(admission.NewDurable(runner, nil), nil, func() admission.OutagePolicy { return admission.FailClosed }, slog.New(slog.DiscardHandler))

	auth := authority.Authority{
		ID:       uuid.NewString(),
		LookupID: "keylookup",
		Policy:   authority.KeyPolicy{DailyCostLimit: new("50.00")},
	}
	lease, reserveErr := adm.ReserveKey(t.Context(), auth.LimitsFor(""), quota.KeyRequest{
		Tokens: quota.ResourceEstimate,
		TTL:    time.Minute,
	})
	if reserveErr != nil || lease == nil {
		t.Fatalf("ReserveKey failed: lease=%v err=%v", lease, reserveErr)
	}

	x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1, routing.Attempt{Price: costPrice()})
	x.Identity.id = uuid.NewString()
	x.Caller.authority = auth
	x.Accounting.lease = lease
	route := &routing.Route{Slug: "team-chat", OverallTimeout: 5000}
	plan := pinned.AdmissionPlan{Attempt: x.Plan.Leg.attempts[0], Free: false}
	ret := &Retained{
		Admission: adm,
		plan:      &Planner{},
	}

	store.block.Store(true)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			p := &Pin{Binding: pinned.Binding{Attempt: plan.Attempt}}
			if _, growErr := ret.reserveRetainedCostForEntry(t.Context(), x, p, route, plan); growErr != nil {
				t.Errorf("reserveRetainedCostForEntry failed: %v", growErr)
			}
		})
	}

	// Wait until GrowCost is actively blocked in I/O.
	select {
	case <-store.entered:
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("timed out waiting for GrowCost to enter store")
	}

	// Acquiring x.mu must succeed immediately without blocking on GrowCost I/O.
	locked := make(chan *admission.Lease, 1)
	go func() {
		x.mu.Lock()
		gotLease := x.Accounting.lease
		x.mu.Unlock()
		locked <- gotLease
	}()
	select {
	case gotLease := <-locked:
		if gotLease != lease {
			close(store.release)
			t.Fatalf("x.Accounting.lease = %v, want %v", gotLease, lease)
		}
	case <-time.After(time.Second):
		close(store.release)
		t.Fatal("x.mu remained blocked while reserveRetainedCostForEntry was in GrowCost I/O")
	}

	close(store.release)
	wg.Wait()

	if got := store.maxInFlight.Load(); got != 1 {
		t.Fatalf("concurrent GrowCost calls on same x.Accounting.lease = %d, want 1 (serialized)", got)
	}
}

func TestDeferredAccountingKeepsDelegatedAgentSpend(t *testing.T) {
	t.Parallel()
	installed, err := release.NewRelease(uuid.NewString(), 1, &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString(), Ordinal: 1, ActivatedAt: time.Now()}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1, routing.Attempt{ProviderRevisionID: uuid.NewString()})
	x.Plan.Leg.Route.RevisionID = uuid.NewString()
	x.Identity.id, x.Identity.release, x.Identity.startedAt = uuid.NewString(), installed, time.Now()
	x.Caller.keyID = uuid.NewString()
	agent, member, pair := uuid.NewString(), uuid.NewString(), strings.Repeat("ab", 32)
	x.Caller.authority.DelegationAgentID, x.Caller.authority.DelegationMemberID, x.Caller.authority.DelegationPairDigest = agent, member, pair
	attempt := x.Plan.Leg.attempts[0]
	provider := x.Snapshot().Provider(attempt.ProviderID)
	settle := &Settlement{Now: time.Now}

	deferred, encoded, err := settle.pendingGeneration(x, new(settle.buildFact(x, attempt, provider.Slots[0], 1, time.Now(), nil)))
	if err != nil || deferred == nil {
		t.Fatal(err)
	}
	background, err := usage.Decode(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if background.AgentPrincipalID != agent || background.MemberPrincipalID != member || background.DelegationPairDigest != pair {
		t.Errorf("background generation accounts agent %q member %q pair %q", background.AgentPrincipalID, background.MemberPrincipalID, background.DelegationPairDigest)
	}
	retained := &Retained{Now: time.Now, Runtime: rejectionTestRuntime{}, settle: settle}
	batch := retained.BatchAccount(x, &Pin{Binding: pinned.Binding{Attempt: attempt, Slot: provider.Slots[0], Provider: provider}}).Envelope
	if batch.AgentPrincipalID != agent || batch.MemberPrincipalID != member || batch.DelegationPairDigest != pair {
		t.Errorf("batch settlement accounts agent %q member %q pair %q", batch.AgentPrincipalID, batch.MemberPrincipalID, batch.DelegationPairDigest)
	}
}
