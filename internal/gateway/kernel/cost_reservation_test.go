package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/connectors/config"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/gateway/health"
	"github.com/tyk-swe/olp/internal/gateway/pinned"
	"github.com/tyk-swe/olp/internal/gateway/quota"
	"github.com/tyk-swe/olp/internal/gateway/workflow"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/mcp"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/internal/usage/rates"
	"github.com/tyk-swe/olp/internal/usage/signals"
)

func TestSelectorFilteringPreservesTargetCostLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.republish(func(s *routing.Snapshot, _, b routing.Provider) {
		b.ProfileID = "compatible-responses"
		s.Providers[b.ID] = b
		route := s.Routes[routeSlug]
		route.Targets[0].Tags = []string{"chat"}
		route.Selectors = []routing.Selector{{ID: "only-chat", Tags: []string{"chat"}}}
		s.Routes[routeSlug] = route
	})
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		ProviderKind: "openai_compatible", Model: modelB, Operation: "generation", Currency: "USD",
		TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("1")},
	}})
	h.rt.inputs = signals.New(signals.Data{RefreshedAt: time.Now(), Prices: []rates.RoutingPrice{*price}})
	body := []byte(`{"model":"team-chat","n":2,"messages":[{"role":"user","content":"hello"}]}`)
	response := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, body, map[string]string{"X-OLP-Routing": `{"max_cost":"0.01"}`})
	defer func() { _ = response.Body.Close() }()
	reply, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusBadRequest || !strings.Contains(string(reply), `"cost_limit_exceeded"`) {
		t.Fatalf("cost refusal = %d %s, %v", response.StatusCode, reply, err)
	}
}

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
		TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("10")},
	}})
}

type costTools struct{ workflow.ToolRunner }

func (costTools) Resolve(context.Context, authority.Authority, *release.Release, []string) ([]workflow.Tool, error) {
	return nil, nil
}

func TestWorkflowCostRejectsPartiallyDecodedModelFacts(t *testing.T) {
	engine := workflow.Engine{Services: workflow.Services{Tools: costTools{}}}
	route := &routing.Route{}
	controls, parsed, controlErr := mcp.PrepareWorkflow(route, &limits.WorkflowBounds{MaxRunCost: new("1")}, &wire.Request{Family: wire.Chat})
	if controlErr != nil {
		t.Fatal(controlErr)
	}
	run, failure := engine.Prepare(t.Context(), workflowHost{call: &Run{}}, workflow.Request{
		Family: wire.Chat, Named: route, Parsed: parsed, Controls: controls,
	})
	if failure != nil {
		t.Fatal(failure)
	}
	attempt := routing.Attempt{ProviderID: uuid.NewString(), UpstreamModel: "model", Price: costPrice()}
	for _, tc := range []struct {
		name, metadata, want string
	}{
		{"bounded", `{"context_length":100,"max_output_tokens":10}`, ""},
		{"invalid deployment", `{"context_length":100,"max_output_tokens":10,"deployment":""}`, "run_cost_unbounded"},
		{"malformed parameter declaration", `{"context_length":100,"max_output_tokens":10,"supported_parameters":42}`, "run_cost_unbounded"},
		{"missing", "", "run_cost_unbounded"},
		{"null", "null", "run_cost_unbounded"},
		{"over budget", `{"context_length":1000000,"max_output_tokens":1000000}`, "run_cost_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := attempt.ProviderID
			snapshot := &routing.Snapshot{Generation: routing.Generation{ID: uuid.NewString()}, Providers: map[string]routing.Provider{
				id: {
					ID: id, Name: "provider", RevisionID: id,
					Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"},
					Options:  config.Options[string]{Models: map[string]json.RawMessage{"model": json.RawMessage(tc.metadata)}},
				},
			}}
			check := func(stage string) {
				t.Helper()
				x := &Run{
					Identity: Identity{}.identify(wire.Chat, "", "", ""),
					Plan:     RoutePlan{historicalSnapshot: snapshot.ReadOnly()},
					model:    modelInput{unary: &unaryCall{}, workflow: run},
				}
				err := x.workflowModelCost(attempt)
				if tc.want == "" {
					if err != nil {
						t.Fatalf("%s workflow error: %v", stage, err)
					}
					return
				}
				if err == nil || err.Code != tc.want {
					t.Fatalf("%s workflow error %v, want %q", stage, err, tc.want)
				}
			}
			check("uncompiled")
			if err := snapshot.Compile(); err != nil {
				t.Fatal(err)
			}
			check("compiled")
		})
	}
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

func TestGeminiReservationUsesEffectiveOutputControls(t *testing.T) {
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
				x.Identity.id = uuid.NewString()
				attempt := x.Plan.Leg.attempts[0]
				snapshot := x.Snapshot().Clone()
				provider := snapshot.Providers[attempt.ProviderID]
				provider.Kind = "gemini"
				provider.ProfileID = "gemini-generation"
				provider.ProfileRevision = connectors.ProfileRevision
				provider.OperationDefaults = map[string]connectors.DefaultSet{
					"generation": {Dialect: "gemini-generate-content", Values: protocols.Object{"generationConfig": json.RawMessage(`{"maxOutputTokens":32768,"candidateCount":4}`)}},
				}
				snapshot.Providers[provider.ID] = provider
				x.Plan.historicalSnapshot = snapshot.ReadOnly()
				if preparation == "body not kept" {
					for range keptEncodings {
						other := provider
						other.ID = uuid.NewString()
						if _, err := x.preparation().prepareCandidate(&other, attempt.TargetID, attempt.UpstreamModel); err != nil {
							t.Fatal(err)
						}
					}
				}
				if preparation != "unplanned" {
					if _, err := x.preparation().prepareCandidate(&provider, attempt.TargetID, attempt.UpstreamModel); err != nil {
						t.Fatal(err)
					}
				}
				if hold := (&Planner{}).costReservation(x, x.admissionLimits(budgeted())); hold.Amount != tc.cost {
					t.Fatalf("cost reservation = %q, want %q", hold.Amount, tc.cost)
				}
				prepared, err := x.preparation().generationRequest(&provider, attempt.TargetID, attempt.UpstreamModel)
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
				admitted, err := x.preparation().attemptEstimate(&provider, attempt.TargetID, attempt.UpstreamModel)
				if err != nil {
					t.Fatal(err)
				}
				if admitted.Reply != tc.reply || admitted.Reserve != 2+tc.reply {
					t.Fatalf("admitted = %+v, want reply %d and reservation %d", admitted, tc.reply, 2+tc.reply)
				}
			})
		}
	}
}

func TestSettledCostPricesWhatEachAttemptReported(t *testing.T) {
	price := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		TokenRates: rates.TokenRates{InputPerMillion: new("2"), OutputPerMillion: new("8"), CachedInputPerMillion: new("0.5")},
	}})
	observed := func(input, output int64) events.AttemptFact {
		return events.AttemptFact{
			Price: price, UsageObserved: true, UsageComplete: true,
			Usage: &wire.Usage{InputTokens: input, OutputTokens: output},
		}
	}
	cached := observed(1_000_000, 0)
	cached.Usage.CachedInputTokens = new(int64(500_000))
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
			x := &Run{Accounting: Accounting{facts: tc.facts}, Identity: Identity{}.identify(wire.Chat, "", "", "")}
			if tc.operation == "embeddings" {
				x.Identity = x.Identity.identify(wire.Embeddings, "", "", "")
			}
			if got := x.evidence().Cost("").String(); got != tc.want {
				t.Fatalf("settledCost = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReservationCoversTheTargetSelectedAfterACooldown(t *testing.T) {
	t.Parallel()
	expensive := rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		TokenRates: rates.TokenRates{InputPerMillion: new("100"), OutputPerMillion: new("100")},
	}})
	x := costExecution(t, `{"model":"team-chat","max_tokens":1000,"messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 1,
		routing.Attempt{Price: costPrice()}, routing.Attempt{Price: expensive})
	x.Plan.Leg.Route.RoutingID = uuid.NewString()
	tracker := health.New(time.Now, nil, nil, nil)
	plan := &Planner{health: tracker}
	executor := &Executor{plan: plan, health: tracker}
	first, second := x.Plan.Leg.attempts[0], x.Plan.Leg.attempts[1]
	firstProvider := x.Snapshot().Provider(first.ProviderID)
	secondProvider := x.Snapshot().Provider(second.ProviderID)
	tracker.Cooldown(first.ProviderID, firstProvider.Slots[0].ID, time.Minute)
	if len(executor.slots(x, first, &firstProvider)) != 0 || len(executor.slots(x, second, &secondProvider)) != 1 {
		t.Fatal("expected only the second target to be available for dispatch")
	}
	hold := plan.costReservation(x, x.admissionLimits(budgeted()))
	want := x.attemptCostReservation(x.admissionLimits(budgeted()), second)
	if hold.Amount != want.Amount || hold.Charge != want.Charge || want.Amount == "" {
		t.Fatalf("reserved cost %q and charge %q, available target requires cost %q and charge %q", hold.Amount, hold.Charge, want.Amount, want.Charge)
	}
}

func TestRouteChargeBoundSortsDearestRetriesAndVideoCard(t *testing.T) {
	cheap := routing.Attempt{UpstreamModel: "cheap", Price: rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		Model: "cheap", Operation: "generation",
		TokenRates: rates.TokenRates{InputPerMillion: new("10"), OutputPerMillion: new("10")},
	}})}
	dear := routing.Attempt{UpstreamModel: "dear", Price: rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		Model: "dear", Operation: "generation",
		TokenRates: rates.TokenRates{InputPerMillion: new("1"), OutputPerMillion: new("1")},
	}})}
	x := costExecution(t, `{"model":"team-chat","max_tokens":1000,"messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 2, cheap, dear)
	x.Plan.Leg.Route.Retry = routing.Retry{classRateLimit: {MaxRetries: 1}}
	x.Pricing.cardPinned = true
	x.Pricing.cardRev = loadedCardRevision(t, rates.RoutingCardRevision{Markup: "1"}.WithPrices([]rates.RoutingPrice{*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{
		ProviderKind: string(x.Snapshot().Provider(x.Plan.Leg.attempts[1].ProviderID).Kind), Model: "dear", Operation: "generation",
		TokenRates: rates.TokenRates{InputPerMillion: new("100"), OutputPerMillion: new("100")},
	}})}))
	s := &Planner{}
	hold := s.costReservation(x, x.admissionLimits(budgeted()))
	first, second := x.attemptBounds(x.Plan.Leg.attempts[0]), x.attemptBounds(x.Plan.Leg.attempts[1])
	if first.Cost.Cmp(second.Cost) <= 0 || first.Charge.Cmp(second.Charge) >= 0 {
		t.Fatalf("expected different cost and charge rankings, got %s/%s and %s/%s (%s)", first.Cost, first.Charge, second.Cost, second.Charge, x.OperationName())
	}
	if want := first.Cost.Add(first.Cost).String(); hold.Amount != want {
		t.Fatalf("reserved cost = %s, want %s for two dispatches", hold.Amount, want)
	}
	if want := second.Charge.Add(second.Charge).String(); hold.Charge != want {
		t.Fatalf("reserved charge = %s, want %s for two dispatches", hold.Charge, want)
	}

	seconds := "4"
	videoAttempt := routing.Attempt{ProviderID: x.Plan.Leg.attempts[0].ProviderID, UpstreamModel: "sora-2",
		Price: rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{Model: "sora-2", Operation: "video_create", UnitPrice: new("0.25")}})}
	videoExec := &Run{
		Identity: Identity{id: "video-charge"}.identify(wire.VideoCreate, "", "", ""),
		Plan:     RoutePlan{historicalSnapshot: x.Plan.historicalSnapshot},
		Pricing: Pricing{
			cardPinned: true,
			cardRev:    loadedCardRevision(t, rates.RoutingCardRevision{Markup: "1.5"}),
			fixedUsage: new(routing.MediaUsage(seconds, true)),
		},
	}
	if hold := videoExec.attemptCostReservation(videoExec.admissionLimits(budgeted()), videoAttempt); hold.Amount != "1" || hold.Charge != "1.5" {
		t.Fatalf("video attemptCostReservation = %+v, want amount=1 charge=1.5", hold)
	}
}

func TestSettledChargeRetainsEachAttemptCardRevision(t *testing.T) {
	for _, owner := range []string{"provider", "route", "installation", "authority"} {
		t.Run(owner, func(t *testing.T) {
			now := time.Now().UTC()
			x := costExecution(t, `{"model":"team-chat","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`, wire.Chat, 3,
				routing.Attempt{Price: costPrice()})
			x.Identity.startedAt = now
			project := uuid.NewString()
			authority := authority.Authority{}
			card := signals.RoutingRateCard{ProjectID: &project, Revisions: []rates.RoutingCardRevision{*loadedCardRevision(t, rates.RoutingCardRevision{
				ID: uuid.NewString(), Markup: "2", EffectiveAt: now.Add(-time.Hour),
			})}}
			originalCardID := card.Revisions[0].ID
			snapshot := x.Snapshot().Clone()
			provider := snapshot.Providers[x.Plan.Leg.attempts[0].ProviderID]
			switch owner {
			case "provider":
				provider.ProjectID = &project
				snapshot.Providers[provider.ID] = provider
				x.Plan.historicalSnapshot = snapshot.ReadOnly()
			case "route":
				x.Plan.Leg.Route.ProjectID = &project
			case "installation":
				card.ProjectID = nil
			case "authority":
				authority.ProjectID = &project
			}
			rt := &fakeRuntime{inputs: signals.New(signals.Data{RefreshedAt: now, RateCards: []signals.RoutingRateCard{card}})}
			clock := func() time.Time { return now }
			entry := &Admission{Now: clock, Runtime: rt}
			settle := &Settlement{Now: clock, Runtime: rt}
			entry.BindAuthority(x, authority)
			dispatch := func() {
				fact := settle.newFact(x, x.Plan.Leg.attempts[0], provider.Slots[0], len(x.Accounting.facts)+1)
				fact.Class, fact.UsageObserved, fact.UsageComplete = ClassSuccess, true, true
				fact.Usage = &wire.Usage{InputTokens: 100, OutputTokens: 50}
				x.Accounting.facts = append(x.Accounting.facts, fact)
			}
			dispatch()

			// A retry outlives the original inputs while the runtime refreshes.
			now = now.Add(signals.PerformanceMaxAge + time.Second)
			rt.inputs = signals.New(signals.Data{RefreshedAt: now, RateCards: []signals.RoutingRateCard{card}})
			dispatch()

			// Replanning sees only the new in-force revision. Earlier facts
			// must retain their original terms even if their first settlement
			// happens after that revision is pruned.
			now = now.Add(signals.PerformanceMaxAge + time.Second)
			card.Revisions = []rates.RoutingCardRevision{*loadedCardRevision(t, rates.RoutingCardRevision{ID: uuid.NewString(), Markup: "3", EffectiveAt: now})}
			rt.inputs = signals.New(signals.Data{RefreshedAt: now, RateCards: []signals.RoutingRateCard{card}})
			(&Planner{Now: clock, Runtime: rt}).selectionOptions(context.Background(), x)
			if got := x.evidence().Charge().String(); got != "0.0024" {
				t.Fatalf("charge after replan = %s, want 0.0024", got)
			}
			dispatch()
			want := "0.0042"
			if owner == "authority" {
				want = "0.0036" // The authority's admission pin covers every attempt.
			}
			if got := x.evidence().Charge().String(); got != want {
				t.Fatalf("charge with new revision = %s, want %s", got, want)
			}
			for index, fact := range x.Accounting.facts {
				wantID := originalCardID
				if index == 2 && owner != "authority" {
					wantID = card.Revisions[0].ID
				}
				assertAccountingCardPin(t, fact, true, wantID)
			}
		})
	}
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
				refreshed = now.Add(-signals.PerformanceMaxAge - time.Second)
			}
			rt := &fakeRuntime{inputs: signals.New(signals.Data{RefreshedAt: refreshed})}
			clock := func() time.Time { return now }
			entry := &Admission{Now: clock, Runtime: rt}
			settle := &Settlement{Now: clock, Runtime: rt}
			entry.BindAuthority(x, authority.Authority{})
			provider := x.Snapshot().Provider(x.Plan.Leg.attempts[0].ProviderID)
			fact := settle.newFact(x, x.Plan.Leg.attempts[0], provider.Slots[0], 1)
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

func RetainedPageFixture(t *testing.T) (*Retained, *Run, authority.Authority, *routing.Route, func(string) (*Pin, pinned.AdmissionPlan)) {
	t.Helper()
	now := time.Now()
	provider := routing.Provider{ID: uuid.NewString(), Identity: config.Identity[string]{Kind: "openai", ProfileID: "openai-chat", ProfileRevision: "1"}}
	x := &Run{
		Caller:   Principal{actor: "api_key_resource"},
		Identity: Identity{startedAt: now}.identify(wire.File, "fine_tuning", "", ""),
		Bindings: Bindings{retained: pinned.Operation{Use: pinned.RetainedHousekeeping, Tokenless: true}},
		Plan:     RoutePlan{historicalSnapshot: (&routing.Snapshot{Providers: map[string]routing.Provider{provider.ID: provider}}).ReadOnly()},
		Pricing: Pricing{
			routingInputs: signals.New(signals.Data{RefreshedAt: now, Prices: []rates.RoutingPrice{
				*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: string(provider.Kind), Model: "free", Operation: "fine_tuning", PerRequest: new("0")}}),
				*rates.NewRoutingPrice(rates.RoutingPrice{Price: rates.Price{ProviderKind: string(provider.Kind), Model: "paid", Operation: "fine_tuning", PerRequest: new("1")}}),
			}}),
		},
	}
	s := &Retained{Now: func() time.Time { return now }, Admission: &quota.Admission{
		CostAccountingReady: func(context.Context) error { return errors.New("accounting unavailable") },
	}}
	route := &routing.Route{Slug: "tuning"}
	prepare := func(model string) (*Pin, pinned.AdmissionPlan) {
		t.Helper()
		pin := &Pin{Binding: pinned.Binding{Provider: provider, Model: model, Attempt: routing.Attempt{ProviderID: provider.ID, UpstreamModel: model}}}
		admission, err := s.PrepareRetainedAdmission(x, pin, false)
		if err != nil {
			t.Fatal(err)
		}
		return pin, admission
	}
	return s, x, budgeted(), route, prepare
}

func TestWorkflowRecoveryUsesCurrentLimitsOnNamedRoute(t *testing.T) {
	t.Parallel()
	call := &Run{Caller: Principal{attribution: map[string]string{"team": "core"}}, Plan: RoutePlan{
		primary: &routing.Route{Slug: "named"}, Leg: RouteLeg{Route: &routing.Route{Slug: "fallback"}},
	}}
	host := workflowHost{call: call}
	caller := authority.Authority{ID: "caller", ProjectID: new("project"), Policy: authority.KeyPolicy{
		RouteLimits: authority.RouteLimits{"named": {DailyCostLimit: new("2")}, "fallback": {DailyCostLimit: new("3")}},
	}, ProjectAttributionBudgets: authority.AttributionBudgets{"team": {"core": {WeeklyCostLimit: new("5")}}}}
	costs := host.CostBoundaries(caller)
	if !costs.Resolved || len(costs.Boundaries) != 3 || costs.Boundaries[1].Owner.ID != limits.KeyRouteBudgetID(caller.ID, "named") || costs.Boundaries[2].Owner.ID != limits.AttributionBudgetID(*caller.ProjectID, "team", "core") {
		t.Fatalf("recovery charged the wrong owners: %+v", costs)
	}
	call.Plan.primary.CallerCostExempt = true
	exempt := host.CostBoundaries(caller)
	if !exempt.Resolved || exempt.CostBudgeted() || len(exempt.Boundaries) != 1 || exempt.Boundaries[0].Owner.ID != caller.ID {
		t.Fatalf("caller-paid recovery lost its accounting owner or reserved spend: %+v", exempt)
	}
}
