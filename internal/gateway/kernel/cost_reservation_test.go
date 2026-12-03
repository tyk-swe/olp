package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/domain/guardrailpolicy"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/keyauthority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/routinginputs"
)

func costText(value string) *string { return &value }

func costCount(value int64) *int64 { return &value }

func loadedCardRevision(t *testing.T, loaded rates.RoutingCardRevision) *rates.RoutingCardRevision {
	t.Helper()
	revision, err := rates.NewRoutingCardRevision(loaded)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func costPrice() *rates.RoutingPrice {
	return rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		InputPerMillion: costText("1"), OutputPerMillion: costText("10"),
	}})
}

func TestWorkflowCostRejectsPartiallyDecodedModelFacts(t *testing.T) {
	for _, tc := range []struct {
		name, metadata, want string
	}{
		{"bounded", `{"context_length":100,"max_output_tokens":10}`, ""},
		{"malformed parameter declaration", `{"context_length":100,"max_output_tokens":10,"supported_parameters":42}`, "run_cost_unbounded"},
		{"missing", "", "run_cost_unbounded"},
		{"null", "null", "run_cost_unbounded"},
		{"over budget", `{"context_length":1000000,"max_output_tokens":1000000}`, "run_cost_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			snapshot := &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString()}, Providers: map[string]routing.Provider{
				id: {ID: id, Name: "provider", Kind: "openai", RevisionID: id, Models: map[string]json.RawMessage{"model": json.RawMessage(tc.metadata)}},
			}}
			for _, compile := range []bool{false, true} {
				if compile {
					if err := snapshot.Compile(); err != nil {
						t.Fatal(err)
					}
				}
				x := &Call{family: wire.Chat, callWork: callWork{historicalSnapshot: snapshot.ReadOnly(), workflow: &workflowCall{}, unary: &unaryCall{}, generation: generationCall{runLimits: limits.WorkflowBounds{MaxRunCost: new("1")}}}}
				err := x.workflowModelCost(routing.Attempt{ProviderID: id, UpstreamModel: "model", Price: costPrice()})
				if tc.want == "" {
					if err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err == nil || err.Code != tc.want {
					t.Fatalf("workflow error %v, want %s", err, tc.want)
				}
			}
		})
	}
}

func costExecution(t *testing.T, body string, family wire.Format, budget int, attempts ...routing.Attempt) *Call {
	t.Helper()
	request, err := protocols.Parse(family, []byte(body), "team-chat")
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
			ID: id, AuthMode: "none", Slots: []routing.Slot{{ID: uuid.NewString(), Enabled: true}},
		}
	}
	return &Call{
		family: family,
		callWork: callWork{
			historicalSnapshot: snapshot.ReadOnly(), routeLeg: routeLeg{Route: &routing.Route{Slug: "team-chat", Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed}},
				attempts: attempts, budget: budget}, generation: generationCall{parsed: request},
		},
	}
}

func budgeted() keyauthority.Authority {
	return admissionAuthority(keyauthority.KeyPolicy{DailyCostLimit: costText("5.00")})
}

func TestAutomaticReservationsPriceEffectiveGeminiOutputControls(t *testing.T) {
	const chat = `"model":"team-chat","messages":[{"role":"user","content":"hello"}]`
	const gemini = `"contents":[{"role":"user","parts":[{"text":"hello"}]}]`
	for _, tc := range []struct {
		name       string
		family     wire.Format
		body       string
		output     int64
		candidates int64
		reply      int64
		cost       string
	}{
		{"translated defaults", wire.Chat, `{` + chat + `}`, 32768, 4, 131072, "1.310722"},
		{"translated sampling", wire.Chat, `{` + chat + `,"temperature":0.2}`, 32768, 4, 131072, "1.310722"},
		{"native sampling", wire.Gemini, `{` + gemini + `,"generationConfig":{"temperature":0.2}}`, 32768, 4, 131072, "1.310722"},
		{"translated output override", wire.Chat, `{` + chat + `,"max_tokens":16}`, 16, 4, 64, "0.000642"},
		{"translated candidate override", wire.Chat, `{` + chat + `,"n":2}`, 32768, 2, 65536, "0.655362"},
		{"translated both overrides", wire.Chat, `{` + chat + `,"max_tokens":16,"n":2}`, 16, 2, 32, "0.000322"},
		{"native output override", wire.Gemini, `{` + gemini + `,"generationConfig":{"maxOutputTokens":16}}`, 16, 4, 64, "0.000642"},
		{"native candidate override", wire.Gemini, `{` + gemini + `,"generationConfig":{"candidateCount":2}}`, 32768, 2, 65536, "0.655362"},
		{"native null output", wire.Gemini, `{` + gemini + `,"generationConfig":{"maxOutputTokens":null}}`, 0, 4, 16384, "0.163842"},
		{"native null config", wire.Gemini, `{` + gemini + `,"generationConfig":null}`, 0, 0, 4096, "0.040962"},
	} {
		for _, preparation := range []string{"unplanned", "planned", "body not kept"} {
			t.Run(tc.name+"/"+preparation, func(t *testing.T) {
				x := costExecution(t, tc.body, tc.family, 1, routing.Attempt{UpstreamModel: "gemini-2.5-flash", Price: costPrice()})
				x.request.id, x.request.minted = uuid.NewString(), true
				attempt := x.attempts[0]
				snapshot := x.Snapshot().Clone()
				provider := snapshot.Providers[attempt.ProviderID]
				provider.Kind = "gemini"
				provider.ParameterDefaults = protocols.Object{"generationConfig": json.RawMessage(`{"maxOutputTokens":32768,"candidateCount":4}`)}
				snapshot.Providers[provider.ID] = provider
				x.historicalSnapshot = snapshot.ReadOnly()
				if preparation == "body not kept" {
					for range keptEncodings {
						other := provider
						other.ID = uuid.NewString()
						if _, err := x.prepareCandidate(&other, attempt.TargetID, attempt.UpstreamModel); err != nil {
							t.Fatal(err)
						}
					}
				}
				if preparation != "unplanned" {
					if _, err := x.prepareCandidate(&provider, attempt.TargetID, attempt.UpstreamModel); err != nil {
						t.Fatal(err)
					}
				}
				if hold := (&Server{}).costReservation(x, budgeted()); hold.Amount != tc.cost {
					t.Fatalf("cost reservation = %q, want %q", hold.Amount, tc.cost)
				}
				prepared, err := x.generationRequest(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil || prepared.wire != wire.Gemini {
					t.Fatalf("encoding wire = %s, error = %v", prepared.wire, err)
				}
				var encoded struct {
					Config struct {
						Output     int64 `json:"maxOutputTokens"`
						Candidates int64 `json:"candidateCount"`
					} `json:"generationConfig"`
				}
				if err := json.Unmarshal(prepared.document.Bytes(), &encoded); err != nil {
					t.Fatal(err)
				}
				if encoded.Config.Output != tc.output || encoded.Config.Candidates != tc.candidates {
					t.Fatalf("encoded controls = %+v, want output %d and candidates %d", encoded.Config, tc.output, tc.candidates)
				}
				// The bounds must remain usable after dispatch takes the kept bodies.
				admitted, err := x.attemptEstimate(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil {
					t.Fatal(err)
				}
				if admitted.reply != tc.reply || admitted.reserve != 2+tc.reply {
					t.Fatalf("admitted = %+v, want reply %d and reservation %d", admitted, tc.reply, 2+tc.reply)
				}
			})
		}
	}
}

func TestSettledCostPricesWhatEachAttemptReported(t *testing.T) {
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		InputPerMillion: costText("2"), OutputPerMillion: costText("8"), CachedInputPerMillion: costText("0.5"),
	}})
	observed := func(input, output int64) events.AttemptFact {
		return events.AttemptFact{
			Price: price, UsageObserved: true, UsageComplete: true,
			Usage: &wire.Usage{InputTokens: input, OutputTokens: output},
		}
	}
	cached := observed(1_000_000, 0)
	cached.Usage.CachedInputTokens = costCount(500_000)
	for _, tc := range []struct {
		name      string
		operation string
		facts     []events.AttemptFact
		want      string
	}{
		{"no attempt is no cost", "generation", nil, "0"},
		{"input and output", "generation", []events.AttemptFact{observed(1_000_000, 500_000)}, "6"},
		{"a failover bills every attempt that reported", "generation", []events.AttemptFact{observed(1_000_000, 0), observed(0, 1_000_000)}, "10"},
		{"cached input bills at its own rate", "generation", []events.AttemptFact{cached}, "1.25"},
		{"an embedding is priced on input alone", "embeddings", []events.AttemptFact{observed(1_000_000, 777)}, "2"},
		{"usage nobody observed is not billed here", "generation", []events.AttemptFact{
			{Price: price, UsageComplete: true},
			{Price: price, BillingUncertain: true},
			{Price: price, GenerationUsageDeferred: true, UsageComplete: true},
		}, "0"},
		{"an attempt without a price list is not priced here", "generation", []events.AttemptFact{
			{UsageObserved: true, UsageComplete: true, Usage: &wire.Usage{InputTokens: 5}},
		}, "0"},
		{"usage that is not complete is not priced", "generation", []events.AttemptFact{
			{Price: price, UsageObserved: true, Usage: &wire.Usage{InputTokens: 1_000_000}},
		}, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := &Call{callWork: callWork{facts: tc.facts}, family: wire.Chat}
			if tc.operation == "embeddings" {
				x.family = wire.Embeddings
			}
			if got := x.settledCost().String(); got != tc.want {
				t.Fatalf("settledCost = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReservationCoversTheTargetSelectedAfterACooldown(t *testing.T) {
	t.Parallel()
	expensive := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		InputPerMillion: costText("100"), OutputPerMillion: costText("100"),
	}})
	x := costExecution(t, `{"model":"team-chat","max_tokens":1000,"messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1,
		routing.Attempt{Price: costPrice()}, routing.Attempt{Price: expensive})
	x.Route.RoutingID = uuid.NewString()
	server := &Server{health: health.NewTracker(time.Now)}
	first, second := x.attempts[0], x.attempts[1]
	firstProvider := x.Snapshot().Provider(first.ProviderID)
	secondProvider := x.Snapshot().Provider(second.ProviderID)
	server.health.Cooldown(first.ProviderID, firstProvider.Slots[0].ID, time.Minute)
	if len(server.slots(x, first, &firstProvider)) != 0 || len(server.slots(x, second, &secondProvider)) != 1 {
		t.Fatal("expected only the second target to be available for dispatch")
	}
	hold := server.costReservation(x, budgeted())
	want := x.attemptCostReservation(budgeted(), second)
	if hold.Amount != want.Amount || hold.Charge != want.Charge || want.Amount == "" {
		t.Fatalf("reserved cost %q and charge %q, available target requires cost %q and charge %q", hold.Amount, hold.Charge, want.Amount, want.Charge)
	}
}

func TestRouteChargeBoundSortsDearestRetriesAndVideoCard(t *testing.T) {
	cheap := routing.Attempt{UpstreamModel: "cheap", Price: rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		Model: "cheap", Operation: "generation",
		InputPerMillion: costText("1"), OutputPerMillion: costText("1"),
	}})}
	dear := routing.Attempt{UpstreamModel: "dear", Price: rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		Model: "dear", Operation: "generation",
		InputPerMillion: costText("1"), OutputPerMillion: costText("1"),
	}})}
	x := costExecution(t, `{"model":"team-chat","max_tokens":1000,"messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 2, cheap, dear)
	x.Route.Retry = routing.Retry{classRateLimit: {MaxRetries: 1}}
	x.cardPinned = true
	x.cardRev = loadedCardRevision(t, rates.RoutingCardRevision{Markup: "1", Prices: []rates.RoutingPrice{*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		Model: "dear", Operation: "generation",
		InputPerMillion: costText("100"), OutputPerMillion: costText("100"),
	}})}})
	s := &Server{}
	got := s.routeChargeBound(x)
	want := x.attemptChargeBound(x.attempts[1], x.attemptCostBound(x.attempts[1]))
	want = want.Add(want)
	if got.String() != want.String() {
		t.Fatalf("routeChargeBound = %s, want %s (two dispatches of dearest explicit rate)", got, want)
	}

	seconds := "4"
	videoAttempt := routing.Attempt{ProviderID: x.attempts[0].ProviderID, UpstreamModel: "sora-2",
		Price: rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{Model: "sora-2", Operation: "video_create", UnitPrice: costText("0.25")}})}
	videoExec := &Call{
		family:  wire.Format("video_create"),
		request: request{id: "video-charge", minted: true},
		callWork: callWork{
			historicalSnapshot: x.historicalSnapshot,
			callPricing: callPricing{
				cardPinned: true,
				cardRev:    loadedCardRevision(t, rates.RoutingCardRevision{Markup: "1.5"}),
				fixedUsage: &FixedUsageBound{
					Bounded: true,
					Usage:   usage.AttemptUsage{Evidence: usage.EvidenceUnobservedComplete, UsageQuantities: usage.UsageQuantities{MediaUnits: &seconds}},
				},
			},
		},
	}
	if hold := videoExec.attemptCostReservation(budgeted(), videoAttempt); hold.Amount != "1" || hold.Charge != "1.5" {
		t.Fatalf("video attemptCostReservation = %+v, want amount=1 charge=1.5", hold)
	}
}

func TestSettledChargeRetainsEachAttemptCardRevision(t *testing.T) {
	for _, owner := range []string{"provider", "route", "installation", "authority"} {
		t.Run(owner, func(t *testing.T) {
			now := time.Now().UTC()
			x := costExecution(t, `{"model":"team-chat","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 3,
				routing.Attempt{Price: costPrice()})
			x.request.startedAt = now
			project := uuid.NewString()
			authority := keyauthority.Authority{}
			card := routinginputs.RoutingRateCard{ProjectID: &project, Revisions: []rates.RoutingCardRevision{*loadedCardRevision(t, rates.RoutingCardRevision{
				ID: uuid.NewString(), Markup: "2", EffectiveAt: now.Add(-time.Hour),
			})}}
			originalCardID := card.Revisions[0].ID
			snapshot := x.Snapshot().Clone()
			provider := snapshot.Providers[x.attempts[0].ProviderID]
			switch owner {
			case "provider":
				provider.ProjectID = &project
				snapshot.Providers[provider.ID] = provider
				x.historicalSnapshot = snapshot.ReadOnly()
			case "route":
				x.Route.ProjectID = &project
			case "installation":
				card.ProjectID = nil
			case "authority":
				authority.ProjectID = &project
			}
			rt := &fakeRuntime{inputs: &routinginputs.Inputs{RefreshedAt: now, RateCards: []routinginputs.RoutingRateCard{card}}}
			s := &Server{Now: func() time.Time { return now }, fleet: &health.Fleet{}, deps: Dependencies{Runtime: rt}}
			s.BindAuthority(x, authority)
			dispatch := func() {
				fact := s.newFact(x, x.attempts[0], provider.Slots[0], len(x.facts)+1)
				fact.Class, fact.UsageObserved, fact.UsageComplete = ClassSuccess, true, true
				fact.Usage = &wire.Usage{InputTokens: 100, OutputTokens: 50}
				x.facts = append(x.facts, fact)
			}
			dispatch()

			// A retry outlives the original inputs while the runtime refreshes.
			now = now.Add(routinginputs.PerformanceMaxAge + time.Second)
			rt.inputs = &routinginputs.Inputs{RefreshedAt: now, RateCards: []routinginputs.RoutingRateCard{card}}
			dispatch()

			// Replanning sees only the new in-force revision. Earlier facts
			// must retain their original terms even if their first settlement
			// happens after that revision is pruned.
			now = now.Add(routinginputs.PerformanceMaxAge + time.Second)
			card.Revisions = []rates.RoutingCardRevision{*loadedCardRevision(t, rates.RoutingCardRevision{ID: uuid.NewString(), Markup: "3", EffectiveAt: now})}
			rt.inputs = &routinginputs.Inputs{RefreshedAt: now, RateCards: []routinginputs.RoutingRateCard{card}}
			s.selectionOptions(context.Background(), x)
			if got := s.settledCharge(x).String(); got != "0.0024" {
				t.Fatalf("charge after replan = %s, want 0.0024", got)
			}
			dispatch()
			want := "0.0042"
			if owner == "authority" {
				want = "0.0036" // The authority's admission pin covers every attempt.
			}
			if got := s.settledCharge(x).String(); got != want {
				t.Fatalf("charge with new revision = %s, want %s", got, want)
			}
			for index, fact := range x.facts {
				wantID := originalCardID
				if index == 2 && owner != "authority" {
					wantID = card.Revisions[0].ID
				}
				assertAccountingCardPin(t, fact, true, wantID)
			}
		})
	}
}

func TestRetainedPageOnlyAdmitsCostsForEntriesBeingRead(t *testing.T) {
	now := time.Now()
	provider := routing.Provider{ID: uuid.NewString(), Kind: "openai"}
	x := &Call{
		callIdentity: callIdentity{actor: "api_key_resource"},
		retained:     retainedOperation{use: RetainedHousekeeping, usage: retainedTokenlessUsage},
		request:      request{startedAt: now},
		callWork: callWork{
			operationOverride:  "fine_tuning",
			historicalSnapshot: (&routing.Snapshot{Providers: map[string]routing.Provider{provider.ID: provider}}).ReadOnly(),
			callPricing: callPricing{
				routingInputs: &routinginputs.Inputs{RefreshedAt: now, Prices: []rates.RoutingPrice{
					*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: string(provider.Kind), Model: "free", Operation: "fine_tuning", PerRequest: new("0")}}),
					*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: string(provider.Kind), Model: "paid", Operation: "fine_tuning", PerRequest: new("1")}}),
				}},
			},
		},
	}
	s := &Server{Now: func() time.Time { return now }, deps: Dependencies{Admission: &quota.Admission{
		CostAccountingReady: func(context.Context) error { return errors.New("accounting unavailable") },
	}}}
	route := &routing.Route{Slug: "tuning"}
	prepare := func(model string) RetainedListEntry {
		t.Helper()
		pin := &Pin{Provider: provider, Model: model, attempt: routing.Attempt{ProviderID: provider.ID, UpstreamModel: model}}
		admission, err := s.PrepareRetainedAdmission(x, pin, false)
		if err != nil {
			t.Fatal(err)
		}
		return RetainedListEntry{Pin: pin, Route: route, Admission: admission}
	}
	free, paid := prepare("free"), prepare("paid")
	for _, tc := range []struct {
		name    string
		entries []RetainedListEntry
		limit   int
		blocked bool
	}{
		{"free page with paid continuation", []RetainedListEntry{free, paid}, 1, false},
		{"mixed page", []RetainedListEntry{free, paid}, 2, true},
		{"paid page with free continuation", []RetainedListEntry{paid, free}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, failure := s.ReserveRetainedPage(context.Background(), x, budgeted(), tc.entries, tc.limit, time.Second)
			if tc.blocked && (failure == nil || failure.Code != "cost_accounting_incomplete") {
				t.Fatalf("paid page admission = %v", failure)
			}
			if tc.blocked {
				return
			}
			if failure != nil {
				t.Fatalf("free page admission = %v", failure)
			}
			if _, failure := ledger.Admit(context.Background(), paid, time.Second); failure == nil || failure.Code != "cost_accounting_incomplete" {
				t.Fatalf("paid refill admission = %v", failure)
			}
		})
	}
}

func TestPreparationFollowsSourceChanges(t *testing.T) {
	for _, transformed := range []bool{false, true} {
		name := "automatic"
		if transformed {
			name = "transformed"
		}
		t.Run(name, func(t *testing.T) {
			x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"first"}],"max_tokens":8}`, wire.Chat, 1, routing.Attempt{})
			attempt := x.attempts[0]
			provider := x.Snapshot().Provider(attempt.ProviderID)
			provider.Kind = "openai_compatible"
			if transformed {
				engine, err := guardrails.Compile(
					[]guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: guardrailpolicy.Input, Action: guardrailpolicy.Redact}},
					map[string]guardrails.Revision{"revision": {ID: "revision", GuardrailID: "guard", Type: "builtin.regex", Configuration: json.RawMessage(`{"rules":[{"id":"redact","pattern":"first|second","replacement":"filtered"}]}`), TimeoutMS: 1000, OnError: guardrailpolicy.FailClosed}},
				)
				if err != nil {
					t.Fatal(err)
				}
				x.guard.engine, x.guard.ctx = engine, t.Context()
			}
			assertRequest := func(want string, reply int64) {
				t.Helper()
				if _, err := x.prepareCandidate(&provider, attempt.TargetID, attempt.UpstreamModel); err != nil {
					t.Fatal(err)
				}
				prepared, err := x.generationRequest(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil {
					t.Fatal(err)
				}
				value, _ := prepared.document.Lookup("/messages/0/content")
				text, _ := value.Text()
				if text != want {
					t.Fatalf("prepared input = %q, want %q", text, want)
				}
				admitted, err := x.attemptEstimate(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil || admitted.reply != reply {
					t.Fatalf("admitted reply = %d, error = %v, want %d", admitted.reply, err, reply)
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
			x.generation.parsed = next
			assertRequest(second, 16)
		})
	}
}

func assertAccountingCardPin(t *testing.T, fact events.AttemptFact, pinned bool, revision string) usage.Attempt {
	t.Helper()
	attempt, err := events.UsageAttempt(events.Envelope{Operation: "generation", Attempts: []events.AttemptFact{fact}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Routing.Policy == nil {
		t.Fatal("card resolution missing from accounting policy")
	}
	var policy events.AttemptPolicy
	if err := json.Unmarshal(*attempt.Routing.Policy, &policy); err != nil {
		t.Fatal(err)
	}
	got := ""
	if policy.RateCardRevisionID != nil {
		got = *policy.RateCardRevisionID
	}
	if policy.RateCardPinned != pinned || got != revision || revision == "" && policy.RateCardRevisionID != nil {
		t.Fatalf("accounting card pin = %s, want pinned=%v revision=%q", *attempt.Routing.Policy, pinned, revision)
	}
	return attempt
}

func TestAttemptCardAbsenceDistinguishesFreshAndStaleInputs(t *testing.T) {
	for _, fresh := range []bool{true, false} {
		t.Run(map[bool]string{true: "fresh", false: "stale"}[fresh], func(t *testing.T) {
			now := time.Now().UTC()
			x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1, routing.Attempt{Price: costPrice()})
			refreshed := now
			if !fresh {
				refreshed = now.Add(-routinginputs.PerformanceMaxAge - time.Second)
			}
			rt := &fakeRuntime{inputs: &routinginputs.Inputs{RefreshedAt: refreshed}}
			s := &Server{Now: func() time.Time { return now }, fleet: &health.Fleet{}, deps: Dependencies{Runtime: rt}}
			s.BindAuthority(x, keyauthority.Authority{})
			provider := x.Snapshot().Provider(x.attempts[0].ProviderID)
			fact := s.newFact(x, x.attempts[0], provider.Slots[0], 1)
			assertAccountingCardPin(t, fact, fresh, "")
		})
	}
}

func TestAccountingCardPinDoesNotPinProviderPricing(t *testing.T) {
	revision := uuid.NewString()
	fact := events.AttemptFact{CardPinned: true, CardRev: &rates.RoutingCardRevision{ID: revision}, Price: costPrice()}
	attempt := assertAccountingCardPin(t, fact, true, revision)
	if attempt.Routing.PricingRevisionID != nil {
		t.Fatal("card-only pin unexpectedly pinned provider pricing")
	}
}

func TestCommittedRespectsRequestStartTime(t *testing.T) {
	t.Parallel()
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	x := costExecution(t, `{"model":"team-chat","messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1, routing.Attempt{Price: costPrice()})
	attempt := x.attempts[0]
	snapshot := x.Snapshot().Clone()
	provider := snapshot.Providers[attempt.ProviderID]
	provider.Commitment = &routing.Commitment{ID: "commit-1", EffectiveAt: &start, EndsAt: &end}
	snapshot.Providers[provider.ID] = provider
	x.historicalSnapshot = snapshot.ReadOnly()

	x.request.startedAt = start.Add(time.Hour)
	if bound := x.attemptCostBound(attempt); !bound.IsZero() {
		t.Fatalf("attemptCostBound during historical commitment = %s, want 0", bound)
	}
	x.request.startedAt = end.Add(time.Hour)
	if bound := x.attemptCostBound(attempt); bound.IsZero() {
		t.Fatal("attemptCostBound after commitment window = 0, want positive cost bound")
	}

	x.request.startedAt = start.Add(time.Hour)
	now := end.Add(time.Hour)
	s := &Server{Now: func() time.Time { return now }}
	if hold := s.costReservation(x, budgeted()); hold.Amount == "" {
		t.Fatal("costReservation after commitment window expired = empty, want positive reservation")
	}
	now = start.Add(2 * time.Hour)
	if hold := s.costReservation(x, budgeted()); hold.Amount != "" {
		t.Fatalf("costReservation during active commitment = %+v, want empty", hold)
	}
}

func TestWorkflowPauseEventsUseInjectedClock(t *testing.T) {
	t.Parallel()
	fixed := time.Unix(1700000000, 0).UTC()
	pause := &workflowPause{Type: "tool_approval_required", ContinuationToken: "tok"}

	chatEvents, err := workflowPauseEvents(wire.Chat, "route", "id1", pause, fixed)
	if err != nil || len(chatEvents) == 0 {
		t.Fatalf("chat workflowPauseEvents = %+v, %v", chatEvents, err)
	}
	var chat pauseChatEvent
	if err := json.Unmarshal(chatEvents[0].data, &chat); err != nil {
		t.Fatal(err)
	}
	if chat.Created != fixed.Unix() {
		t.Fatalf("chat Created = %d, want %d", chat.Created, fixed.Unix())
	}

	respEvents, err := workflowPauseEvents(wire.Responses, "route", "id2", pause, fixed)
	if err != nil || len(respEvents) == 0 {
		t.Fatalf("responses workflowPauseEvents = %+v, %v", respEvents, err)
	}
	var resp pauseResponseEvent
	if err := json.Unmarshal(respEvents[0].data, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Response.CreatedAt != fixed.Unix() {
		t.Fatalf("responses CreatedAt = %d, want %d", resp.Response.CreatedAt, fixed.Unix())
	}
}
