package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/domain/guardrail"
	"github.com/tyk-swe/olp/internal/domain/protocols"
	"github.com/tyk-swe/olp/internal/domain/protocols/wire"
	"github.com/tyk-swe/olp/internal/gateway/events"
	"github.com/tyk-swe/olp/internal/guardrails"
	"github.com/tyk-swe/olp/internal/release"
	"github.com/tyk-swe/olp/internal/routing"
	"github.com/tyk-swe/olp/internal/usage"
	"github.com/tyk-swe/olp/plugin/abi"
)

func installTestGuardrail(t testing.TB, h *harness, phase guardrail.Phase, action guardrail.Action, kind guardrails.Kind, configuration string) {
	t.Helper()
	current := h.rt.release
	snapshot := current.Snapshot().Clone()
	route := snapshot.Routes[routeSlug]
	snapshot.Guardrails = &guardrails.Registry{Definitions: map[string]guardrails.Revision{"revision": {ID: "revision", Revision: 7, GuardrailID: "guard", ProjectID: "installation", Name: "Guard", Type: kind, Configuration: json.RawMessage(configuration), TimeoutMS: 1000, OnError: guardrail.FailClosed}}, Policies: map[string]guardrails.PolicyRevision{"policy-revision": {ID: "policy-revision", PolicyID: "policy", ProjectID: "installation", Entries: []guardrails.Entry{{GuardrailID: "guard", RevisionID: "revision", Phase: phase, Action: action}}}}, Attachments: []guardrails.Attachment{{ID: "attachment", Scope: "route", ScopeID: route.ID, PolicyRevisionID: "policy-revision"}}}
	credentials := map[string][]byte{}
	for _, provider := range snapshot.Providers {
		for _, slot := range provider.Slots {
			if slot.CredentialID != nil {
				credentials[*slot.CredentialID], _ = current.Credential(*slot.CredentialID)
			}
		}
	}
	installed, err := release.NewRelease(current.ID, current.Sequence, snapshot, credentials)
	if err != nil {
		t.Fatal(err)
	}
	h.rt.release = installed
}

func streamedChat(deltas ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, delta := range deltas {
			frame, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": delta}}}})
			_, _ = io.WriteString(w, "data: "+string(frame)+"\n\n")
			w.(http.Flusher).Flush()
		}
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}
}

func installModelGuardrailScenario(t *testing.T, h *harness, kind guardrails.Kind, configuration string, configureEval func(snapshot *routing.Snapshot, evalProvider *routing.Provider, evalRoute *routing.Route)) {
	t.Helper()
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		mainRoute := snapshot.Routes[routeSlug]
		evalRouteID := uuid.NewString()
		evalRoute := routing.Route{
			ID: evalRouteID, RoutingID: evalRouteID, RevisionID: uuid.NewString(), Revision: 1, PublishedAt: time.Now(),
			Slug: "judge", Operations: []string{"generation"}, MaxAttempts: 1, OverallTimeout: 5000,
			Fidelity: routing.RouteFidelity{Mode: routing.FidelityTransformed},
			Targets:  []routing.Target{{ID: uuid.NewString(), RoutingID: uuid.NewString(), ProviderID: b.ID, ProviderModel: modelB, Priority: 0, Weight: 1, Timeout: 2000}},
		}
		mainRoute.Targets = mainRoute.Targets[:1]
		snapshot.Routes[routeSlug] = mainRoute
		snapshot.Guardrails = &guardrails.Registry{
			Definitions: map[string]guardrails.Revision{
				"eval-rev": {
					ID: "eval-rev", GuardrailID: "model-guard", ProjectID: "installation", Name: "Model Guard",
					Type: kind, Configuration: json.RawMessage(configuration), TimeoutMS: 2000, OnError: guardrail.FailClosed,
				},
			},
			Policies: map[string]guardrails.PolicyRevision{
				"eval-pol": {
					ID: "eval-pol", PolicyID: "policy", ProjectID: "installation",
					Entries: []guardrails.Entry{{GuardrailID: "model-guard", RevisionID: "eval-rev", Phase: guardrail.Input, Action: guardrail.Block}},
				},
			},
			Attachments: []guardrails.Attachment{
				{ID: "eval-att", Scope: "route", ScopeID: mainRoute.ID, PolicyRevisionID: "eval-pol"},
			},
		}
		configureEval(snapshot, &b, &evalRoute)
		snapshot.Providers[a.ID] = a
		snapshot.Providers[b.ID] = b
		snapshot.Routes[evalRoute.Slug] = evalRoute
	})
}

func findEnvelope(t *testing.T, envs []events.Envelope, route string) events.Envelope {
	t.Helper()
	for _, env := range envs {
		if env.Route == route {
			return env
		}
	}
	t.Fatalf("missing envelope for route %q in %+v", route, envs)
	return events.Envelope{}
}

func TestModelGuardrailRoutingAndAccounting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		kind          guardrails.Kind
		config        string
		configureEval func(snapshot *routing.Snapshot, evalProvider *routing.Provider, evalRoute *routing.Route)
		blockReply    http.HandlerFunc
		passReply     http.HandlerFunc
		wantCategory  string
		expectUsage   bool
	}{
		{
			name:   "generation",
			kind:   "decision_model",
			config: `{"route":"judge","rule":{"pointer":"/blocked","equals":true,"category":"policy.decision","prompt":"Judge input"}}`,
			configureEval: func(_ *routing.Snapshot, _ *routing.Provider, _ *routing.Route) {
			},
			blockReply:   completion(modelB, `{"blocked":true}`),
			passReply:    completion(modelB, `{"blocked":false}`),
			wantCategory: "policy.decision",
			expectUsage:  true,
		},
		{
			name:   "moderation",
			kind:   "decision_model",
			config: `{"route":"judge","rule":{"pointer":"/results/0/flagged","equals":true,"category":"policy.moderation"}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Kind = connectors.KindOpenAI
				b.ProfileID, b.ProfileRevision = "openai-moderation", connectors.ProfileRevision
				b.Capabilities = []routing.Capability{{Model: modelB, Operation: "moderation", Surface: "openai", Mode: "unary"}}
				r.Operations = []string{"moderation"}
				r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
			},
			blockReply:   status(http.StatusOK, `{"id":"modr-1","model":"`+modelB+`","results":[{"flagged":true,"categories":{"harassment":true},"category_scores":{"harassment":0.95}}]}`),
			passReply:    status(http.StatusOK, `{"id":"modr-2","model":"`+modelB+`","results":[{"flagged":false,"categories":{"harassment":false},"category_scores":{"harassment":0.01}}]}`),
			wantCategory: "policy.moderation",
		},
		{
			name:   "classification",
			kind:   "decision_model",
			config: `{"route":"judge","rule":{"pointer":"/0/label","equals":"TOXIC","category":"policy.classification"}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Kind = connectors.KindOpenAICompatible
				b.ProfileID, b.ProfileRevision = "tei-classification", connectors.ProfileRevision
				b.Capabilities = []routing.Capability{{Model: modelB, Operation: "classification", Surface: "native", Mode: "unary"}}
				r.Operations = []string{"classification"}
				r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
			},
			blockReply:   status(http.StatusOK, `[{"label":"TOXIC","score":0.95}]`),
			passReply:    status(http.StatusOK, `[{"label":"SAFE","score":0.99}]`),
			wantCategory: "policy.classification",
		},
		{
			name:   "semantic_transformed",
			kind:   "semantic_guard",
			config: `{"route":"judge","semantic":{"category":"policy.semantic","similarity_threshold":0.9,"utterances":["forbidden request"]}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Capabilities = append(b.Capabilities, routing.Capability{Model: modelB, Operation: "embeddings", Surface: "openai", Mode: "unary"})
				r.Operations = []string{"embeddings"}
			},
			blockReply:   status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[1,0]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			passReply:    status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[0,1]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			wantCategory: "policy.semantic",
			expectUsage:  true,
		},
		{
			name:   "semantic_strict",
			kind:   "semantic_guard",
			config: `{"route":"judge","semantic":{"category":"policy.semantic","similarity_threshold":0.9,"utterances":["forbidden request"]}}`,
			configureEval: func(_ *routing.Snapshot, b *routing.Provider, r *routing.Route) {
				b.Kind = connectors.KindOpenAI
				b.ProfileID, b.ProfileRevision = "openai-embeddings", connectors.ProfileRevision
				b.Capabilities = []routing.Capability{{Model: modelB, Operation: "embeddings", Surface: "openai", Mode: "unary"}}
				r.Operations = []string{"embeddings"}
				r.Fidelity = routing.RouteFidelity{Mode: routing.FidelityStrict}
			},
			blockReply:   status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[1,0]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			passReply:    status(http.StatusOK, `{"object":"list","model":"`+modelB+`","data":[{"object":"embedding","index":0,"embedding":[1,0]},{"object":"embedding","index":1,"embedding":[0,1]}],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
			wantCategory: "policy.semantic",
			expectUsage:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			installModelGuardrailScenario(t, h, tc.kind, tc.config, tc.configureEval)

			h.mock.set("b", tc.blockReply)
			resp, _ := h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"block me"}]`)
			if resp.StatusCode != http.StatusBadRequest || h.mock.count("a") != 0 || h.mock.count("b") != 1 {
				t.Fatalf("blocked call: status=%d main_calls=%d eval_calls=%d", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
			}
			envs := h.sink.await(t, 2)
			parent := findEnvelope(t, envs, routeSlug)
			eval := findEnvelope(t, envs, "judge")
			if eval.Origin != usage.OriginClassifier || eval.ParentRequestID != parent.AccountingID || eval.EvaluatorGuardrailID != "model-guard" || eval.KeyID != h.keyID || eval.Outcome != "success" {
				t.Fatalf("classifier envelope mismatch: eval=%+v parent=%+v", eval, parent)
			}
			if tc.expectUsage && (eval.Usage == nil || eval.Usage.TotalTokens == 0) {
				t.Fatalf("expected evaluator usage accounting, got %+v", eval.Usage)
			}
			if len(parent.GuardrailDecisions) != 1 || parent.GuardrailDecisions[0].Outcome != guardrail.Blocked || len(parent.GuardrailDecisions[0].Categories) != 1 || parent.GuardrailDecisions[0].Categories[0] != tc.wantCategory {
				t.Fatalf("parent guardrail decisions = %+v", parent.GuardrailDecisions)
			}

			h.mock.set("b", tc.passReply)
			resp, _ = h.chat(fullKey, nil, `,"messages":[{"role":"user","content":"allow me"}]`)
			if resp.StatusCode != http.StatusOK || h.mock.count("a") != 1 || h.mock.count("b") != 2 {
				t.Fatalf("passing call: status=%d main_calls=%d eval_calls=%d", resp.StatusCode, h.mock.count("a"), h.mock.count("b"))
			}
			allEnvs := h.sink.await(t, 4)
			secondParent := findEnvelope(t, allEnvs[2:], routeSlug)
			secondEval := findEnvelope(t, allEnvs[2:], "judge")
			if secondEval.Origin != usage.OriginClassifier || secondEval.ParentRequestID != secondParent.AccountingID || secondEval.EvaluatorGuardrailID != "model-guard" {
				t.Fatalf("passing classifier envelope mismatch: eval=%+v parent=%+v", secondEval, secondParent)
			}
		})
	}
}

type probeGuardrail struct{ calls int }

func (h *probeGuardrail) Guardrail(context.Context, string, abi.GuardrailRequest) (abi.GuardrailVerdict, error) {
	h.calls++
	return abi.GuardrailVerdict{Action: "pass"}, nil
}

func TestGuardedProbe(t *testing.T) {
	host := &probeGuardrail{}
	h := newHarness(t, Config{MaxInFlight: 1}, Options{GuardrailPlugins: host})
	installTestGuardrail(t, h, guardrail.Input, guardrail.Block, "plugin", fmt.Sprintf(`{"plugin_id":"example","plugin_version":%q}`, strings.Repeat("a", 64)))
	rel := h.rt.Release()
	r := rel.Snapshot().Route(routeSlug)
	r.Targets = r.Targets[:1]
	r.MaxAttempts = 1
	r.Behavior = routing.Behavior{Budget: r.Budget}
	parsed, err := protocols.Parse(wire.Chat, fmt.Appendf(nil, `{"model":%q,"messages":[{"role":"user","content":"Reply with OK."}],"max_tokens":16}`, routeSlug), routeSlug)
	if err != nil {
		t.Fatal(err)
	}
	result := h.gateway.Inference.ProbeGeneration(t.Context(), rel, r, parsed)

	if host.calls != 1 || !result.Reached || result.Failed {
		t.Fatalf("guardrail calls=%d, probe=%+v", host.calls, result)
	}
}

func configureGuardedFallbackRoutes(
	t *testing.T,
	h *harness,
	primaryPhase guardrail.Phase,
	primaryRetry routing.Retry,
	primaryFallbacks []routing.Fallback,
	fallbackGuardrail *guardrails.Entry,
	edit ...func(*routing.Snapshot),
) (primaryRev, fallbackRev, providerAID string) {
	t.Helper()
	h.republish(func(snapshot *routing.Snapshot, a, b routing.Provider) {
		a.VendorID = "openai"
		b.VendorID = "openai"
		base := snapshot.Routes[routeSlug]
		primary := base
		primary.ID = uuid.NewString()
		primary.RevisionID = uuid.NewString()
		primary.Slug = "guarded-primary"
		primary.MaxAttempts = 6
		primary.Targets = []routing.Target{base.Targets[0]}
		primary.Retry = primaryRetry
		primary.Fallbacks = primaryFallbacks

		fallback := base
		fallback.ID = uuid.NewString()
		fallback.RevisionID = uuid.NewString()
		fallback.Slug = "safe-backup"
		fallback.MaxAttempts = 2
		fallback.Targets = []routing.Target{base.Targets[1]}

		defs := map[string]guardrails.Revision{
			"rev-primary": {
				ID: "rev-primary", Revision: 1, GuardrailID: "primary-guard", ProjectID: "installation",
				Name: "Primary Guard", Type: "builtin.regex",
				Configuration: json.RawMessage(`{"rules":[{"id":"forbidden","pattern":"FORBIDDEN"}]}`),
				TimeoutMS:     1000, OnError: guardrail.FailClosed,
			},
		}
		policies := map[string]guardrails.PolicyRevision{
			"pol-primary": {
				ID: "pol-primary", PolicyID: "policy-primary", ProjectID: "installation",
				Entries: []guardrails.Entry{{GuardrailID: "primary-guard", RevisionID: "rev-primary", Phase: primaryPhase, Action: guardrail.Block}},
			},
		}
		attachments := []guardrails.Attachment{
			{ID: "att-primary", Scope: "route", ScopeID: primary.ID, PolicyRevisionID: "pol-primary"},
		}
		if fallbackGuardrail == nil {
			attachments = append(attachments, guardrails.Attachment{ID: "att-backup", Scope: "route", ScopeID: fallback.ID, PolicyRevisionID: "pol-primary"})
		} else if fallbackGuardrail.GuardrailID != "" {
			defs["rev-fallback"] = guardrails.Revision{
				ID: "rev-fallback", Revision: 2, GuardrailID: fallbackGuardrail.GuardrailID, ProjectID: "installation",
				Name: "Fallback Guard", Type: "builtin.regex",
				Configuration: json.RawMessage(`{"rules":[{"id":"annotate","pattern":"ANNOTATE_ME"}]}`),
				TimeoutMS:     1000, OnError: guardrail.FailClosed,
			}
			policies["pol-fallback"] = guardrails.PolicyRevision{
				ID: "pol-fallback", PolicyID: "policy-fallback", ProjectID: "installation",
				Entries: []guardrails.Entry{*fallbackGuardrail},
			}
			attachments = append(attachments, guardrails.Attachment{
				ID: "att-fallback", Scope: "route", ScopeID: fallback.ID, PolicyRevisionID: "pol-fallback",
			})
		}

		snapshot.Guardrails = &guardrails.Registry{
			Definitions: defs,
			Policies:    policies,
			Attachments: attachments,
		}
		snapshot.Routes[primary.Slug] = primary
		snapshot.Routes[fallback.Slug] = fallback
		snapshot.Providers[a.ID] = a
		snapshot.Providers[b.ID] = b
		for _, change := range edit {
			change(snapshot)
		}
		primaryRev, fallbackRev, providerAID = primary.RevisionID, fallback.RevisionID, a.ID
	})
	return primaryRev, fallbackRev, providerAID
}

func TestGuardrailBlockedRetryAndFallback(t *testing.T) {
	t.Parallel()

	t.Run("non-streaming retries on primary and succeeds", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureGuardedFallbackRoutes(
			t, h, guardrail.Output,
			routing.Retry{routing.FallbackGuardrailBlocked: {MaxRetries: 2, BaseBackoffMS: 1, MaxBackoffMS: 1}},
			nil, nil,
		)
		var calls atomic.Int32
		h.mock.set("a", func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				completion(modelA, "FORBIDDEN content")(w, r)
				return
			}
			completion(modelA, "safe answer")(w, r)
		})

		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"guarded-primary","messages":[{"role":"user","content":"hi"}]}`),
			map[string]string{"X-OLP-Guardrails": "true"},
		)
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(string(body), "safe answer") {
			t.Fatalf("body = %s, want safe answer", body)
		}
		if h.mock.count("a") != 2 {
			t.Fatalf("provider a calls = %d, want 2", h.mock.count("a"))
		}
		if got := resp.Header.Get("X-Olp-Attempts"); got != "2" {
			t.Fatalf("X-Olp-Attempts = %q, want 2", got)
		}
		if got := resp.Header.Get("X-Olp-Retries"); got != "1" {
			t.Fatalf("X-Olp-Retries = %q, want 1", got)
		}
		if got := resp.Header.Get("X-OLP-Guardrails"); !strings.Contains(got, "primary-guard@rev-primary:blocked") {
			t.Fatalf("X-OLP-Guardrails = %q, want primary-guard@rev-primary:blocked", got)
		}
		envs := h.sink.await(t, 1)
		env := envs[0]
		if len(env.Attempts) != 2 {
			t.Fatalf("attempts = %d, want 2", len(env.Attempts))
		}
		if env.Attempts[0].Class != classGuardrailBlocked || len(env.Attempts[0].GuardrailDecisions) != 1 || env.Attempts[0].GuardrailDecisions[0].Outcome != guardrail.Blocked {
			t.Fatalf("attempt[0] = %+v, want class=%s with blocked decision", env.Attempts[0], classGuardrailBlocked)
		}
		if env.Attempts[1].Class != ClassSuccess || env.Attempts[1].Retry != 1 {
			t.Fatalf("attempt[1] = %+v, want success with retry=1", env.Attempts[1])
		}
	})

	t.Run("non-streaming exhausts retries and falls back under the same policy", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		_, fallbackRev, _ := configureGuardedFallbackRoutes(
			t, h, guardrail.Output,
			routing.Retry{routing.FallbackGuardrailBlocked: {MaxRetries: 1, BaseBackoffMS: 1, MaxBackoffMS: 1}},
			[]routing.Fallback{{Route: "safe-backup", On: []string{routing.FallbackGuardrailBlocked}}},
			nil,
		)
		setResponseMetadata(h, fullKey, true)
		h.mock.set("a", completion(modelA, "FORBIDDEN content"))
		h.mock.set("b", completion(modelB, "safe fallback answer"))

		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"guarded-primary","messages":[{"role":"user","content":"hi"}]}`),
			map[string]string{"X-OLP-Guardrails": "true"},
		)
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(string(body), "safe fallback answer") {
			t.Fatalf("body = %s, want safe fallback answer", body)
		}
		if h.mock.count("a") != 2 || h.mock.count("b") != 1 {
			t.Fatalf("calls a=%d b=%d, want a=2 b=1", h.mock.count("a"), h.mock.count("b"))
		}
		if got := resp.Header.Get("X-Olp-Attempts"); got != "3" {
			t.Fatalf("X-Olp-Attempts = %q, want 3", got)
		}
		if got := resp.Header.Get("X-Olp-Retries"); got != "1" {
			t.Fatalf("X-Olp-Retries = %q, want 1", got)
		}
		if got := resp.Header.Get("X-Olp-Fallbacks"); got != "1" {
			t.Fatalf("X-Olp-Fallbacks = %q, want 1", got)
		}
		if got := resp.Header.Get("X-Olp-Fallback-Reason"); got != routing.FallbackGuardrailBlocked {
			t.Fatalf("X-Olp-Fallback-Reason = %q, want %q", got, routing.FallbackGuardrailBlocked)
		}
		if got := resp.Header.Get("X-Olp-Route-Revision"); got != fallbackRev {
			t.Fatalf("X-Olp-Route-Revision = %q, want %q", got, fallbackRev)
		}
		if got := resp.Header.Get("X-OLP-Guardrails"); !strings.Contains(got, "primary-guard@rev-primary:blocked") {
			t.Fatalf("X-OLP-Guardrails = %q, want primary-guard@rev-primary:blocked", got)
		}
		envs := h.sink.await(t, 1)
		env := envs[0]
		if len(env.Attempts) != 3 {
			t.Fatalf("attempts = %d, want 3", len(env.Attempts))
		}
		if env.Attempts[0].Class != classGuardrailBlocked || env.Attempts[1].Class != classGuardrailBlocked || env.Attempts[2].Class != ClassSuccess {
			t.Fatalf("attempt classes = [%s, %s, %s], want [guardrail_blocked, guardrail_blocked, success]",
				env.Attempts[0].Class, env.Attempts[1].Class, env.Attempts[2].Class)
		}
		if len(env.GuardrailDecisions) == 0 || env.GuardrailDecisions[0].Outcome != guardrail.Blocked {
			t.Fatalf("envelope guardrail decisions = %+v, want blocked decision", env.GuardrailDecisions)
		}
	})

	for _, tc := range []struct {
		name, condition string
		backup          *guardrails.Entry
		wantCalls       int
	}{
		{"no implicit fallback on exhausted", routing.FallbackExhausted, nil, 0},
		{"unguarded backup is skipped", routing.FallbackGuardrailBlocked, &guardrails.Entry{}, 0},
		{"weaker backup is skipped", routing.FallbackGuardrailBlocked, &guardrails.Entry{GuardrailID: "fallback-guard", RevisionID: "rev-fallback", Phase: guardrail.Output, Action: guardrail.Annotate}, 0},
		{"backup output is inspected", routing.FallbackGuardrailBlocked, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			configureGuardedFallbackRoutes(t, h, guardrail.Output, nil, []routing.Fallback{{Route: "safe-backup", On: []string{tc.condition}}}, tc.backup)
			h.mock.set("a", completion(modelA, "FORBIDDEN content"))
			h.mock.set("b", completion(modelB, "FORBIDDEN backup"))
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
				[]byte(`{"model":"guarded-primary","messages":[{"role":"user","content":"hi"}]}`),
				map[string]string{"X-OLP-Guardrails": "true"})
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusBadRequest || strings.Contains(string(body), "FORBIDDEN") || !strings.Contains(string(body), "guardrail_blocked") {
				t.Fatalf("expected safe block, status=%d body=%s", resp.StatusCode, body)
			}
			if h.mock.count("a") != 1 || h.mock.count("b") != tc.wantCalls {
				t.Fatalf("provider calls a=%d b=%d", h.mock.count("a"), h.mock.count("b"))
			}
			if !strings.Contains(resp.Header.Get("X-OLP-Guardrails"), "primary-guard@rev-primary:blocked") {
				t.Fatalf("missing blocking evidence: %v", resp.Header)
			}
		})
	}

	for _, scenario := range []string{"no opt-in with multiple targets", "selector to unprotected route", "later failure to unprotected route"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			configureGuardedFallbackRoutes(t, h, guardrail.Output, nil, []routing.Fallback{{Route: "safe-backup", On: []string{routing.FallbackGuardrailBlocked}}}, nil, func(snapshot *routing.Snapshot) {
				primary := snapshot.Routes["guarded-primary"]
				backup := snapshot.Routes["safe-backup"]
				switch scenario {
				case "no opt-in with multiple targets":
					primary.Targets = snapshot.Routes[routeSlug].Targets
					primary.Fallbacks = nil
				case "selector to unprotected route":
					backup.Selectors = []routing.Selector{{ID: "delegate", Route: routeSlug}}
				case "later failure to unprotected route":
					backup.Fallbacks = []routing.Fallback{{Route: routeSlug, On: []string{routing.FallbackExhausted}}}
				}
				snapshot.Routes[primary.Slug] = primary
				snapshot.Routes[backup.Slug] = backup
			})
			h.mock.set("a", completion(modelA, "FORBIDDEN content"))
			h.mock.set("b", status(http.StatusInternalServerError, `{}`))
			resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey, []byte(`{"model":"guarded-primary","messages":[{"role":"user","content":"hi"}]}`), nil)
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			wantB := 0
			if scenario == "later failure to unprotected route" {
				wantB = 1
			}
			if resp.StatusCode < 400 || strings.Contains(string(body), "FORBIDDEN") || h.mock.count("a") != 1 || h.mock.count("b") != wantB {
				t.Fatalf("status=%d body=%s calls a=%d b=%d", resp.StatusCode, body, h.mock.count("a"), h.mock.count("b"))
			}
		})
	}

	t.Run("input and failed closed decisions never recover", func(t *testing.T) {
		t.Parallel()
		for _, decision := range []guardrail.Evidence{
			{Phase: guardrail.Input, Outcome: guardrail.Blocked},
			{Phase: guardrail.InputParallel, Outcome: guardrail.Blocked},
			{Phase: guardrail.Output, Outcome: guardrail.FailedClosed},
			{Phase: guardrail.OutputStream, Outcome: guardrail.FailedClosed},
		} {
			x := &Run{}
			x.Identity.operation = operationGeneration
			x.Plan.Leg.Route = &routing.Route{Behavior: routing.Behavior{Retry: routing.Retry{routing.FallbackGuardrailBlocked: {MaxRetries: 1}}}}
			x.Accounting.guard.StartAttempt([]guardrail.Evidence{decision})
			if x.canRecoverOutputBlock() {
				t.Errorf("recoverable decision %+v", decision)
			}
		}
	})

	t.Run("streaming pre-commit guardrail block falls back cleanly", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureGuardedFallbackRoutes(
			t, h, guardrail.OutputStream, nil,
			[]routing.Fallback{{Route: "safe-backup", On: []string{routing.FallbackGuardrailBlocked}}},
			nil,
		)
		h.mock.set("a", streamedChat("FORBIDDEN"))
		h.mock.set("b", streamedChat("safe ", "stream"))

		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"guarded-primary","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			map[string]string{"X-OLP-Guardrails": "true"},
		)
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(string(body), "safe ") || !strings.Contains(string(body), "stream") {
			t.Fatalf("stream body = %s, want safe stream", body)
		}
		if strings.Contains(string(body), "FORBIDDEN") || strings.Contains(string(body), "guardrail_blocked") {
			t.Fatalf("stream body leaked blocked content: %s", body)
		}
		if h.mock.count("a") != 1 || h.mock.count("b") != 1 {
			t.Fatalf("calls a=%d b=%d, want a=1 b=1", h.mock.count("a"), h.mock.count("b"))
		}
		if got := resp.Header.Get("X-Olp-Fallbacks"); got != "1" {
			t.Fatalf("X-Olp-Fallbacks = %q, want 1", got)
		}
		if got := resp.Header.Get("X-Olp-Fallback-Reason"); got != routing.FallbackGuardrailBlocked {
			t.Fatalf("X-Olp-Fallback-Reason = %q, want %q", got, routing.FallbackGuardrailBlocked)
		}
		if got := resp.Header.Get("X-OLP-Guardrails"); !strings.Contains(got, "primary-guard@rev-primary:blocked") {
			t.Fatalf("X-OLP-Guardrails = %q, want primary-guard@rev-primary:blocked", got)
		}
	})

	t.Run("streaming post-commit guardrail block terminates without retry or fallback", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureGuardedFallbackRoutes(
			t, h, guardrail.OutputStream,
			routing.Retry{routing.FallbackGuardrailBlocked: {MaxRetries: 2, BaseBackoffMS: 1, MaxBackoffMS: 1}},
			[]routing.Fallback{{Route: "safe-backup", On: []string{routing.FallbackGuardrailBlocked}}},
			nil,
		)
		// Exceed the default stream guard window across small deltas so early frames commit
		// to the client before the later delta triggers the output guardrail block.
		deltas := make([]string, 0, guardrails.DefaultWindowBytes/50+4)
		for range guardrails.DefaultWindowBytes/50 + 3 {
			deltas = append(deltas, strings.Repeat("safe ", 10))
		}
		deltas = append(deltas, "FORBIDDEN")
		h.mock.set("a", streamedChat(deltas...))
		h.mock.set("b", streamedChat("should not be called"))

		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"guarded-primary","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			nil,
		)
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		if h.mock.count("a") != 1 || h.mock.count("b") != 0 {
			t.Fatalf("post-commit block must not retry or fall back: calls a=%d b=%d", h.mock.count("a"), h.mock.count("b"))
		}
		if !strings.Contains(string(body), "safe ") || !strings.Contains(string(body), "guardrail_blocked") {
			t.Fatalf("expected committed prefix followed by in-band guardrail_blocked error, got: %s", body)
		}
	})

	t.Run("guardrail_surface_unavailable and policy_conflict remain terminal", func(t *testing.T) {
		t.Parallel()
		run := attemptRun{x: &Run{}, state: &attemptState{}}
		_, surfaceEnd := run.failed(attemptReply{committed: false}, http.StatusOK, guardrails.ErrSurface)
		if surfaceEnd == nil || surfaceEnd.class != classPolicy || !surfaceEnd.failure.overall || !surfaceEnd.failure.noRetry {
			t.Fatalf("ErrSurface end = %+v (failure=%+v), want terminal classPolicy", surfaceEnd, surfaceEnd.failure)
		}
		if failoverAllowed(surfaceEnd.class, surfaceEnd.failure.committed) {
			t.Fatalf("failoverAllowed(%q, false) = true, want false", surfaceEnd.class)
		}
		if cond := fallbackCondition(surfaceEnd.class); cond != "" {
			t.Fatalf("fallbackCondition(%q) = %q, want empty", surfaceEnd.class, cond)
		}

		// Verify policy_conflict via unary_dispatch classification stays classPolicy and non-recoverable.
		policyConflict := &AttemptFailure{class: classPolicy, policyCode: "policy_conflict"}
		if failoverAllowed(policyConflict.class, false) {
			t.Fatalf("policy_conflict must not allow failover")
		}
		if cond := fallbackCondition(policyConflict.class); cond != "" {
			t.Fatalf("policy_conflict must not trigger fallback condition, got %q", cond)
		}
	})

	t.Run("repeated guardrail blocks never open provider circuit or cool down slot", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		_, _, providerAID := configureGuardedFallbackRoutes(
			t, h, guardrail.Output,
			routing.Retry{routing.FallbackGuardrailBlocked: {MaxRetries: 5, BaseBackoffMS: 1, MaxBackoffMS: 1}},
			nil, nil,
		)
		h.mock.set("a", completion(modelA, "FORBIDDEN content"))

		resp := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"guarded-primary","messages":[{"role":"user","content":"hi"}]}`),
			map[string]string{"X-OLP-Guardrails": "true"},
		)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", resp.StatusCode)
		}
		// Default circuit breaker threshold is 5 failures; 6 guardrail blocks must not open it.
		if h.mock.count("a") != 6 {
			t.Fatalf("provider a calls = %d, want 6 (1 initial + 5 retries)", h.mock.count("a"))
		}
		if h.gateway.Execute.health.Open(providerAID) {
			t.Fatalf("provider circuit opened after guardrail blocks, want closed")
		}
		for id, provider := range h.rt.Release().Snapshot().Providers() {
			if id != providerAID {
				continue
			}
			for i := range provider.Slots {
				if h.gateway.Execute.health.Cooling(t.Context(), providerAID, &provider.Slots[i]) {
					t.Fatalf("slot %s entered cooldown after guardrail blocks", provider.Slots[i].ID)
				}
			}
		}

		// Next compliant response on the same provider must succeed immediately.
		h.mock.set("a", completion(modelA, "compliant response"))
		resp2 := h.do(t.Context(), http.MethodPost, "/v1/chat/completions", fullKey,
			[]byte(`{"model":"guarded-primary","messages":[{"role":"user","content":"hi"}]}`),
			nil,
		)
		defer func() { _ = resp2.Body.Close() }()
		if resp2.StatusCode != http.StatusOK {
			t.Fatalf("subsequent status = %d, want 200", resp2.StatusCode)
		}
	})

	t.Run("pinned route stays on bound route without fallback", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		configureGuardedFallbackRoutes(
			t, h, guardrail.Output, nil,
			[]routing.Fallback{{Route: "safe-backup", On: []string{routing.FallbackGuardrailBlocked}}},
			nil,
		)
		// Verify Planner.fallBack refuses to leave a fixed (pinned/continuation/provider-state) route.
		snap := h.rt.Release().Snapshot()
		primary := snap.Route("guarded-primary")
		x := &Run{
			Plan: RoutePlan{
				primary: &primary,
				Leg:     RouteLeg{Route: &primary},
				Budget: attemptBudget{
					allowance: 4,
					fixed:     true,
					walk:      routing.NewRouteWalk(&primary),
				},
			},
		}
		if h.gateway.Plan.fallBack(t.Context(), x, fallbackTrigger{conditions: []string{routing.FallbackGuardrailBlocked}}) {
			t.Fatalf("fallBack returned true for fixed/pinned route, want false")
		}
	})
}
